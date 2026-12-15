package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/internal/actions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/internal/identity"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/verify"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The rollout proof: every Flux object Ready is not yet the merged change. A
// HelmRelease stays Ready on the release before the merge until Flux
// reconciles it, and a values change through its valuesFrom ConfigMap leaves
// its generation as it was, so nothing on it reads "not yet". Before the
// watch decides a stage whose pull requests are merged, it reads that the
// installation runs the merged revision: the Konfiguration has applied a
// commit of the configs repository that contains the merge, and the
// HelmRelease that reads the rendered values file has run a Helm release
// with new values since the merge. While either is missing, the stage stays
// rolling out and its message names what it waits for.

// rolloutBound is how long after a stage's last merge the watch waits for
// the proof: Flux reconciles a HelmRelease's valuesFrom on its interval (ten
// minutes on the platform's releases), a Konfiguration every minute, and a
// Helm upgrade with its waits takes minutes more. Past it, the stage fails
// on the proof as on a release Flux gave up on; the watch re-reads it, and
// the proof arriving later carries it on.
const rolloutBound = 30 * time.Minute

// helmDeployed is the status of a Helm release that runs; helmSuperseded
// of one that ran and a later release replaced.
const (
	helmDeployed   = "deployed"
	helmSuperseded = "superseded"
)

// rolloutWait is one thing the proof still waits for: what, in one clause,
// and whether it rests on a read this call made — a revision behind, a
// release not run yet — or on one it could not make, which the bound does
// not count: what the person may not read is not checked, never a failure.
type rolloutWait struct {
	what   string
	unread bool
}

// rolloutWaits reads what stage installation's rollout still waits for in
// res, with GitHub as the person for what the cluster does not say: whether
// a commit a Konfiguration applied contains a merge, and whether a merge
// changed the rendered values file. Nothing when the merged revision runs.
// The release that ran at a merge is the one recordBaselines put on the
// stage (st.Baselines).
func (t *Tools) rolloutWaits(ctx context.Context, def installations.Capability, a *actions.Action, status *actions.Status, st *actions.InstallationRollout, res verify.Result) ([]rolloutWait, error) {
	current := *a
	current.Status = *status
	merged := mergedPRs(&current, st.Name)
	if len(merged) == 0 {
		return nil, nil
	}
	c, err := t.gitHubAs(ctx, ToolWatchAction)
	if err != nil {
		return nil, err
	}
	checks := liveChecks(res)
	sources := map[int][]rolloutWait{}
	followed := false
	for i, ch := range checks {
		if ch.Kind != string(render.SourceFollowed) {
			continue
		}
		w, err := sourceWaits(ctx, c, status.PullRequests, merged, ch)
		if err != nil {
			return nil, err
		}
		sources[i], followed = w, true
	}
	applied := followed
	for _, w := range sources {
		if len(w) > 0 {
			applied = false
		}
	}
	var waits []rolloutWait
	for i, ch := range checks {
		switch {
		case ch.Kind == string(render.SourceFollowed):
			waits = append(waits, sources[i]...)
		case ch.Releases != nil:
			inSync := noteFluxCheck(st, objectName(ch.Namespace, ch.Name), ch.FluxCheck)
			w, err := releaseWaits(ctx, c, def, status.PullRequests, merged, ch, plannedOf(res, ch), st, applied, inSync)
			if err != nil {
				return nil, err
			}
			waits = append(waits, w...)
		}
	}
	return waits, nil
}

// plannedOf are the planned differences (verify.Planned) the live
// dimensions of res name on ch's object: the leaves of the values a
// HelmRelease reads that a newer definition plans to change.
func plannedOf(res verify.Result, ch verify.Check) []verify.Difference {
	object := ch.Resource + " " + objectName(ch.Namespace, ch.Name)
	var out []verify.Difference
	for _, f := range res.Features {
		for _, d := range f.Dimensions {
			for _, diff := range d.Differences {
				if d.Live != nil && diff.Object == object && diff.Planned != "" {
					out = append(out, diff)
				}
			}
		}
	}
	return out
}

// liveChecks are every check of the live dimensions of res but those not
// checked by design (verify.NotCheckedByDesign): no read is missing there,
// so the proof waits for none.
func liveChecks(res verify.Result) []verify.Check {
	var out []verify.Check
	for _, f := range res.Features {
		for _, d := range f.Dimensions {
			if d.Live == nil {
				continue
			}
			for _, c := range d.Live.Checks {
				if !verify.NotCheckedByDesign(c) {
					out = append(out, c)
				}
			}
		}
	}
	return out
}

// sourceWaits holds a Konfiguration's applied revision (ch) against the
// merge commit of each merged pull request of the repository its
// GitRepository follows: the revision is the merge or one after it, read
// from GitHub when it is not the merge itself. A Konfiguration not read
// waits as unread; one on a commit GitHub cannot compare with the merge
// waits, counted.
func sourceWaits(ctx context.Context, c *gh.Client, prs []actions.PullRequest, merged []int, ch verify.Check) ([]rolloutWait, error) {
	object := objectLine(ch)
	if ch.Mark == verify.NotChecked && ch.Source == "" {
		return []rolloutWait{{what: object + " not read: " + orNotRead(ch.Message), unread: true}}, nil
	}
	repository := repositoryOf(ch.Source)
	applied := commitOfRevision(ch.Revision)
	var waits []rolloutWait
	for _, k := range merged {
		pr := prs[k]
		if !strings.EqualFold(pr.Repository, repository) {
			continue
		}
		if applied == "" {
			waits = append(waits, rolloutWait{what: fmt.Sprintf("%s has applied no revision of %s yet, %s#%d's merge %s", object, pr.Repository, pr.Repository, pr.Number, shortSHA(pr.MergeCommit))})
			continue
		}
		owner, repo, err := gh.SplitRepo(pr.Repository)
		if err != nil {
			return nil, err
		}
		in, err := gh.Contains(ctx, c, owner, repo, pr.MergeCommit, applied)
		if errors.Is(err, gh.ErrNotFound) {
			// The merge commit is read first, as the person, by the revert
			// check of this watch (watchReverts): a person who may not read
			// the repository is answered there, nothing decided, nothing
			// counted. Past it, GitHub knows the merge, and a 404 of the
			// comparison is the applied commit's — one GitHub does not know,
			// or one with no history in common with the merge: deterministic,
			// and counted against the bound, so such a Konfiguration does not
			// keep the stage rolling out for good.
			waits = append(waits, rolloutWait{what: fmt.Sprintf("%s applied %s, a commit GitHub cannot compare on %s with %s#%d's merge %s", object, shortSHA(applied), pr.Repository, pr.Repository, pr.Number, shortSHA(pr.MergeCommit))})
			continue
		}
		if err != nil {
			return nil, err
		}
		if !in {
			waits = append(waits, rolloutWait{what: fmt.Sprintf("%s applied %s, not yet %s#%d's merge %s", object, shortSHA(applied), pr.Repository, pr.Number, shortSHA(pr.MergeCommit))})
		}
	}
	return waits, nil
}

// releaseWaits holds the release history of the HelmRelease that reads the
// rendered values file (ch, a drift check of its whole values) against each
// merged pull request that changed that file: the newest release runs, was
// deployed at or after the merge, and with values other than those of the
// release that ran at the merge (configDigest) — the baseline, from the
// history or from the stage's record. A values change reaches the
// HelmRelease through a ConfigMap of its valuesFrom: its generation stays as
// it was and Flux upgrades it on its interval, so the digest of the newest
// release is what tells the new values from the old. A pull request that
// changed no values file asks nothing of the release, and neither does one
// whose values the running release already carries: a merge that changes the
// file but not the values the HelmRelease composes from it (an override the
// configs' defaults now set the same way) runs no Helm release. That holds
// once the Konfiguration applied every merge (applied), the values the
// HelmRelease reads are the merged ones (readsMerged) and the newest release
// was deployed with them: by their digest where the values can be composed
// (verify.Check.CarriesValues), or by helm-controller's own check of them
// (fluxInSync, noteFluxCheck). planned are ch's planned differences
// (plannedOf).
func releaseWaits(ctx context.Context, c *gh.Client, def installations.Capability, prs []actions.PullRequest, merged []int, ch verify.Check, planned []verify.Difference, st *actions.InstallationRollout, applied, fluxInSync bool) ([]rolloutWait, error) {
	object := objectLine(ch)
	var waits []rolloutWait
	for _, k := range merged {
		pr := prs[k]
		changed, after, err := changesValues(ctx, c, def, st.Name, pr)
		if err != nil {
			return nil, err
		}
		if !changed {
			continue
		}
		if len(ch.Releases) == 0 {
			if ch.Mark == verify.NotChecked {
				waits = append(waits, rolloutWait{what: fmt.Sprintf("the releases of %s not read: %s", object, orNotRead(ch.Message)), unread: true})
				continue
			}
			waits = append(waits, rolloutWait{what: fmt.Sprintf("%s keeps no release history to tell %s#%d's values by", object, pr.Repository, pr.Number)})
			continue
		}
		release, merge := objectName(ch.Namespace, ch.Name), fmt.Sprintf("%s#%d", pr.Repository, pr.Number)
		base := baselineOf(st, release, merge)
		if base != nil && base.Version == 0 && ch.Mark == verify.NotChecked {
			// The values the first install reads were not read: what the
			// person may not read is not checked, and the bound does not
			// count it.
			waits = append(waits, rolloutWait{what: fmt.Sprintf("the values %s reads not read: %s", object, orNotRead(ch.Message)), unread: true})
			continue
		}
		merged := readsMerged(def, ch, planned, after)
		if applied && merged && (ch.CarriesValues || fluxInSync) {
			continue
		}
		var seen *time.Time
		if base == nil {
			seen = noteValuesSeen(st, release, merge, ch, merged)
		}
		if w := releaseWait(object, pr, ch, base, seen, merged); w.what != "" {
			waits = append(waits, w)
		}
	}
	return waits, nil
}

// noteFluxCheck holds helm-controller's last check of HelmRelease release
// as this read saw it (fc) against the one stage st holds, and answers
// whether it proves that the newest release runs the values the HelmRelease
// reads now: a finished check, not the one on record, with the same
// generation and source versions, whose composed values have the newest
// release's digest. helm-controller checks one HelmRelease at a time and
// marks a check under way (Reconciling) from before it composes the values
// to after it records them; the check on record was finished and none was
// under way when it was read, so a later finished check started after that
// read, from the sources at the versions found then and found again now.
// The status but the composed digest is as it was on record: a status write
// of anything but a check that composed the values and found the release in
// sync (lastHandledReconcileAt after a failed HelmChart step, a condition
// moving) changes it. No time is compared: only the end of a check changing,
// and versions and status staying.
// A finished check, read whole, becomes the one on record.
func noteFluxCheck(st *actions.InstallationRollout, release string, fc *verify.FluxCheck) bool {
	if fc == nil || fc.Written == "" || fc.Status == "" || fc.Checking || !fc.Settled {
		return false
	}
	at := slices.IndexFunc(st.FluxChecks, func(s actions.FluxCheckSeen) bool { return s.Release == release })
	seen := actions.FluxCheckSeen{Release: release, Sources: fc.Sources, Generation: fc.Generation, Status: fc.Status, Written: fc.Written}
	if at < 0 {
		st.FluxChecks = append(st.FluxChecks, seen)
		return false
	}
	prev := st.FluxChecks[at]
	st.FluxChecks[at] = seen
	return fc.InSync && prev.Sources == fc.Sources && prev.Generation == fc.Generation && prev.Status == fc.Status && prev.Written != fc.Written
}

// valuesSeenMargin is how long after a watch first read the merged values a
// release has to be deployed to have been made from them: helm-controller
// composes the values seconds before Helm deploys the release, and Flux's
// times are whole seconds.
const valuesSeenMargin = time.Minute

// noteValuesSeen keeps on stage st when a watch first read the values
// release reads as the ones merge merged, for a merge whose release that ran
// at it is on record nowhere, and answers it: recorded now on the first such
// read, nil while they are not the merged ones. A read that finds other
// values drops the record, so a release made from them proves nothing; a
// read that could not read them keeps it.
func noteValuesSeen(st *actions.InstallationRollout, release, merge string, ch verify.Check, merged bool) *time.Time {
	at := slices.IndexFunc(st.ValuesSeen, func(v actions.ValuesSeen) bool { return v.Release == release && v.PullRequest == merge })
	switch {
	case merged && at >= 0:
		return &st.ValuesSeen[at].At
	case merged:
		st.ValuesSeen = append(st.ValuesSeen, actions.ValuesSeen{Release: release, PullRequest: merge, At: now().Truncate(time.Second)})
		return &st.ValuesSeen[len(st.ValuesSeen)-1].At
	case at >= 0 && ch.Mark != verify.NotChecked:
		st.ValuesSeen = slices.Delete(st.ValuesSeen, at, at+1)
	}
	return nil
}

// recordBaselines records on stage st, for each of its merged pull requests
// and each HelmRelease whose release history a read found (checks), the
// release that ran at the merge, where the history still keeps it and the
// stage has none on record: the first read after the merge sees it, and Flux
// drops it from the history once a later release succeeds after the next
// one. The resync that starts a stage merged outside merge_action calls it
// with the histories it read (releaseHistories), and the watch on every read
// of a stage that has not reached a state, Ready or not, with its live checks.
func recordBaselines(a *actions.Action, status actions.Status, st *actions.InstallationRollout, checks []verify.Check) {
	current := *a
	current.Status = status
	merged := mergedPRs(&current, st.Name)
	for _, ch := range checks {
		if len(ch.Releases) == 0 {
			continue
		}
		release := objectName(ch.Namespace, ch.Name)
		for _, k := range merged {
			pr := status.PullRequests[k]
			merge := fmt.Sprintf("%s#%d", pr.Repository, pr.Number)
			if baselineOf(st, release, merge) != nil {
				continue
			}
			if base := ranAtMerge(release, merge, pr, ch); base != nil {
				st.Baselines = append(st.Baselines, *base)
			}
		}
	}
}

// baselineOf is the stage's record of the release that ran at merge; nil
// when none is on record.
func baselineOf(st *actions.InstallationRollout, release, merge string) *actions.ReleaseBaseline {
	for i := range st.Baselines {
		if b := st.Baselines[i]; b.Release == release && b.PullRequest == merge {
			return &b
		}
	}
	return nil
}

// ranAtMerge is the release of the history of ch that ran when pr was
// merged: the newest that was deployed — deployed or superseded since —
// before the merge; nil when the history keeps none (helm-controller's
// Snapshots.Truncate keeps the newest release and those after the previous
// successful one) or the merge time is not on record. Flux's times are whole
// seconds: a release in the merge's second ran before the merge, since Flux
// applies a merge seconds after it at the earliest. Where no release ran at
// the merge (installedAfter), the baseline is version 0 with no digest:
// releaseWait then proves the newest release by the values it reads.
func ranAtMerge(release, merge string, pr actions.PullRequest, ch verify.Check) *actions.ReleaseBaseline {
	if pr.MergedAt == nil {
		return nil
	}
	mergedAt := pr.MergedAt.Truncate(time.Second)
	for _, r := range ch.Releases {
		if r.Deployed == nil || r.Deployed.After(mergedAt) || (r.Status != helmDeployed && r.Status != helmSuperseded) {
			continue
		}
		return &actions.ReleaseBaseline{Release: release, PullRequest: merge, Version: r.Version, ConfigDigest: r.ConfigDigest, Deployed: r.Deployed}
	}
	if installedAfter(ch, mergedAt) {
		return &actions.ReleaseBaseline{Release: release, PullRequest: merge}
	}
	return nil
}

// installedAfter says that no release of ch's HelmRelease ran at the merge
// (mergedAt, its whole second): the HelmRelease was created after the merge,
// so none of its releases ran at it, and its history keeps its install,
// release v1, deployed after the merge. helm-controller clears the history
// when it installs (internal/reconcile/install.go) and Helm numbers a
// release name's first release 1, so a v1 in the history is the install the
// HelmRelease's history starts with; a HelmRelease that took over a release
// Helm ran before it is upgraded to a later version, and a truncated history
// has lost its v1. A release uninstalled and installed again starts at v1
// too: the creation time tells it, the HelmRelease being older than the
// merge. The v1 deploy time after the merge is a defensive check: a
// HelmRelease created after the merge deploys its v1 after it. v1's status
// is not asked: a failed install that a later upgrade fixed is a first
// install too, and releaseWait asks the newest release to run. The creation
// time is the apiserver's clock against GitHub's merge time: an apiserver
// clock behind by more than the Konfiguration's apply latency reads a new
// HelmRelease as older than the merge, and the stage is not proven.
func installedAfter(ch verify.Check, mergedAt time.Time) bool {
	if ch.Created == nil || !ch.Created.After(mergedAt) {
		return false
	}
	for _, r := range ch.Releases {
		if r.Version == 1 {
			return r.Deployed != nil && r.Deployed.After(mergedAt)
		}
	}
	return false
}

// releaseWait is what the release history says of pr's merge against base,
// the release that ran at the merge: none only when the newest release runs,
// was deployed after the merge's second, carries values of another digest
// than base, and the values the HelmRelease reads are the merged ones
// (readsMerged). Without a base the values that ran at the merge are not
// known: only a release deployed past seen, when a watch first read the
// merged values as the ones the HelmRelease reads (noteValuesSeen), plus
// valuesSeenMargin, proves them, since Flux made it from values that were
// already the merged ones; seen is nil while they are not. A base of version
// 0 says no release ran at the merge, so there is no digest to tell old
// values by: the values the HelmRelease reads alone prove it. Another digest
// alone is no proof either: a release Flux ran after the merge and before
// the Konfiguration applied it, on values of an earlier change, has one.
// Values that are what the HelmRelease reads only since that release — the
// apply came after it and Flux has not upgraded since — read as proven: Flux
// upgrades on its next interval, a race accepted as rare and
// self-correcting, as for a first release Helm installed from values read
// before the merged ones were written. Whether the values are the merged
// ones is merged (readsMerged); values the person may not read wait as
// unread: the bound does not count them.
func releaseWait(object string, pr actions.PullRequest, ch verify.Check, base *actions.ReleaseBaseline, seen *time.Time, merged bool) rolloutWait {
	newest := ch.Releases[0]
	var mergedAt time.Time
	if pr.MergedAt != nil {
		mergedAt = pr.MergedAt.Truncate(time.Second)
	}
	merge := fmt.Sprintf("%s#%d's merge", pr.Repository, pr.Number)
	if pr.MergedAt != nil {
		merge += " at " + mergedAt.UTC().Format(time.RFC3339)
	}
	if newest.Status != helmDeployed || newest.Deployed == nil {
		return rolloutWait{what: fmt.Sprintf("%s: release v%d is %s, no release runs since %s", object, newest.Version, orNotRead(newest.Status), merge)}
	}
	if !newest.Deployed.After(mergedAt) {
		return rolloutWait{what: fmt.Sprintf("%s runs release v%d, deployed at %s, before %s", object, newest.Version, newest.Deployed.UTC().Format(time.RFC3339), merge)}
	}
	if base == nil {
		if seen != nil {
			proof := seen.Add(valuesSeenMargin)
			if newest.Deployed.After(proof) {
				return rolloutWait{}
			}
			return rolloutWait{what: fmt.Sprintf("%s runs release v%d since %s, and the release that ran at the merge is neither in its history nor on record; it reads the merged values since %s, so a release deployed after %s proves them", object, newest.Version, merge, seen.UTC().Format(time.RFC3339), proof.UTC().Format(time.RFC3339))}
		}
		return rolloutWait{what: fmt.Sprintf("%s runs release v%d since %s, and the release that ran at the merge is neither in its history nor on record: whether its values are new is not known", object, newest.Version, merge)}
	}
	if base.Version != 0 && newest.ConfigDigest == base.ConfigDigest {
		return rolloutWait{what: fmt.Sprintf("%s runs release v%d with the values of release v%d from before %s", object, newest.Version, base.Version, merge)}
	}
	switch {
	case merged:
		return rolloutWait{}
	case ch.Mark == verify.NotChecked:
		return rolloutWait{what: fmt.Sprintf("the values %s reads not read: %s", object, orNotRead(ch.Message)), unread: true}
	case base.Version == 0:
		return rolloutWait{what: fmt.Sprintf("%s runs release v%d, its first since the merge, and the values it reads are not the merged ones yet", object, newest.Version)}
	}
	return rolloutWait{what: fmt.Sprintf("%s runs release v%d since %s, and the values it reads are not the merged ones yet", object, newest.Version, merge)}
}

// readsMerged says whether the drift check of the values a HelmRelease reads
// (ch) finds the merged ones: as defined — the entries the commit kept laid
// over the render (verify's withKept) — or planned where, at each planned
// leaf (planned), the live value is what the values file the merge wrote
// (after) holds there (verify.WrittenAs): a leaf or an entry a newer definition
// renders and the action, committed on an older one, never wrote. A planned
// leaf whose live value is not the merge's is a merged value the HelmRelease
// does not read. Differs by input and drifted are values off the merged
// render; not checked is a read not made.
func readsMerged(def installations.Capability, ch verify.Check, planned []verify.Difference, after string) bool {
	switch ch.Mark {
	case verify.AsDefined:
		return true
	case verify.Planned:
		written := verify.ValuesLeaves(after)
		for _, d := range planned {
			if !verify.WrittenAs(def.Name, written, d) {
				return false
			}
		}
		return len(planned) > 0
	}
	return false
}

// changesValues says whether pr's merge changed the values of the
// capability's rendered values file, read as the person (gh.ChangeOf and
// the blobs, cached), and what the file holds after the merge ("" when the
// merge removed it): a file added or removed does, and a changed one does
// when its YAML before and after differs. A file rewritten with the same
// values — a comment or the layout — composes the same values, and Flux
// runs no release for it.
func changesValues(ctx context.Context, c *gh.Client, def installations.Capability, installation string, pr actions.PullRequest) (bool, string, error) {
	if pr.MergeCommit == "" {
		return false, "", fmt.Errorf("%s#%d: GitHub names no merge commit", pr.Repository, pr.Number)
	}
	owner, repo, err := gh.SplitRepo(pr.Repository)
	if err != nil {
		return false, "", err
	}
	change, err := gh.ChangeOf(ctx, c, owner, repo, pr.MergeCommit)
	if err != nil {
		return false, "", err
	}
	for _, f := range change.Files {
		if f.Path != "installations/"+installation+verify.ValuesSuffix(def.Name) {
			continue
		}
		if f.Blob == "" {
			return true, "", nil
		}
		after, err := gh.Blob(ctx, c, owner, repo, f.Blob)
		if err != nil {
			return false, "", err
		}
		if f.Before == "" {
			return true, after, nil
		}
		before, err := gh.Blob(ctx, c, owner, repo, f.Before)
		if err != nil {
			return false, "", err
		}
		return !sameDocuments(before, after), after, nil
	}
	return false, "", nil
}

// sameDocuments says whether two YAML files carry the same values: every
// document of each, in order, the same — a comment or the layout aside. An
// empty document (a trailing separator, a comment alone) carries no values,
// as kustomize and Helm read it, and is left out. A file that is no YAML
// differs.
func sameDocuments(before, after string) bool {
	var docs [2][]any
	for i, content := range []string{before, after} {
		dec := yaml.NewDecoder(strings.NewReader(content))
		for {
			var doc any
			err := dec.Decode(&doc)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return false
			}
			if doc != nil {
				docs[i] = append(docs[i], doc)
			}
		}
	}
	return reflect.DeepEqual(docs[0], docs[1])
}

// objectLine names a check's object as the stage's message does: kind and
// namespace/name.
func objectLine(ch verify.Check) string {
	kind, _, _ := strings.Cut(ch.Resource, ".")
	return kind + " " + objectName(ch.Namespace, ch.Name)
}

// repositoryOf is the owner/repo of a Git URL as Flux's GitRepository names
// it: https://github.com/owner/repo, ssh://git@host:443/owner/repo.git or
// git@github.com:owner/repo.git.
func repositoryOf(url string) string {
	path := strings.TrimSuffix(strings.TrimSuffix(url, "/"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return ""
	}
	owner := parts[len(parts)-2]
	if _, after, found := strings.CutLast(owner, ":"); found {
		owner = after
	}
	return owner + "/" + parts[len(parts)-1]
}

// commitOfRevision is the commit of a Flux revision: a Konfiguration's bare
// commit, or a Kustomization's "main@sha1:<commit>".
func commitOfRevision(revision string) string {
	if i := strings.LastIndex(revision, ":"); i >= 0 {
		return revision[i+1:]
	}
	return revision
}

// lastMerge is when the last of stage installation's pull requests was
// merged; zero when none carries the time.
func lastMerge(a *actions.Action, status actions.Status, installation string) time.Time {
	current := *a
	current.Status = status
	var last time.Time
	for _, k := range mergedPRs(&current, installation) {
		if at := status.PullRequests[k].MergedAt; at != nil && at.After(last) {
			last = *at
		}
	}
	return last
}

// overdue says whether the proof is past rolloutBound: a wait this call
// read, and the stage's last merge longer ago than the bound.
func overdue(waits []rolloutWait, merged time.Time) bool {
	return !merged.IsZero() && time.Since(merged) > rolloutBound && readWait(waits)
}

// readWait says whether one of the waits rests on a read this call made.
func readWait(waits []rolloutWait) bool {
	for _, w := range waits {
		if !w.unread {
			return true
		}
	}
	return false
}

// waitLines are the waits, each in one clause.
func waitLines(waits []rolloutWait) []string {
	out := make([]string, 0, len(waits))
	for _, w := range waits {
		out = append(out, w.what)
	}
	return out
}

// runningReleases reads, as the person, the release each HelmRelease of
// installation runs now: what recordRunning records for a merge made right
// after. A HelmRelease the definition renders and the installation does not
// have runs none: version 0, no digest — a first install's history may have
// lost its v1 by the first watch (installedAfter). Only the apiserver's
// NotFound says so; a read that fails or is not possible answers none, and
// the first watch's recordBaselines then reads the history after the merge.
func (t *Tools) runningReleases(ctx context.Context, a *actions.Action, installation string) []actions.ReleaseBaseline {
	read, absent, err := t.releaseHistories(ctx, a, installation, ToolMergeAction)
	if err != nil {
		t.d.Log.Info("action_merge_baseline_skipped", identity.LogAttr(ctx), "action", a.Name, "installation", installation, "error", err)
		return nil
	}
	var out []actions.ReleaseBaseline
	for _, ch := range read {
		if r := runningRelease(ch); r != nil {
			out = append(out, actions.ReleaseBaseline{Release: objectName(ch.Namespace, ch.Name), Version: r.Version, ConfigDigest: r.ConfigDigest, Deployed: r.Deployed})
		}
	}
	for _, ch := range absent {
		out = append(out, actions.ReleaseBaseline{Release: objectName(ch.Namespace, ch.Name)})
	}
	return out
}

// releaseHistories reads, as the person the call's forwarded identity names,
// the release history of each HelmRelease the inputs on record of a render
// on installation (verify.ReleaseHistories): the HelmReleases read, and those
// the installation does not have. merge_action reads the releases running
// right before its merge from it, the resync the releases that ran at a
// merge made outside the manager. tool names the caller in a refusal. A read
// that is not possible — no definition or no inputs on record, no live tools,
// no forwarded identity — or that fails is the error.
func (t *Tools) releaseHistories(ctx context.Context, a *actions.Action, installation, tool string) (read, absent []verify.Check, err error) {
	def, ok := installations.FindCapability(a.CapabilityOf(installation))
	if !ok {
		return nil, nil, fmt.Errorf("capability %q is not a definition of this version", a.CapabilityOf(installation))
	}
	inputs := a.InputsOnRecord(installation)
	if inputs == nil {
		return nil, nil, fmt.Errorf("action %s holds no inputs on record for %s", a.Name, installation)
	}
	token, id, err := t.forwarded(ctx, tool)
	if err != nil {
		return nil, nil, err
	}
	cluster, err := t.d.Live.Cluster(ctx, token, id, installation)
	if err != nil {
		return nil, nil, err
	}
	return verify.ReleaseHistories(ctx, verify.LiveOptions{Definition: def, Installation: installation,
		Inputs: verify.Inputs{Source: "action " + a.Name, Values: inputs, Typed: a.Spec.Inputs}, Kept: a.KeptOnRecord(installation), Cluster: cluster, Person: id.String(), Rollout: true, Log: t.d.Log})
}

// recordRunning records on stage st the releases running (runningReleases)
// as the ones that ran at pr's merge, made right after they were read.
func recordRunning(st *actions.InstallationRollout, pr actions.PullRequest, running []actions.ReleaseBaseline) {
	merge := fmt.Sprintf("%s#%d", pr.Repository, pr.Number)
	for _, b := range running {
		if baselineOf(st, b.Release, merge) != nil {
			continue
		}
		b.PullRequest = merge
		st.Baselines = append(st.Baselines, b)
	}
}

// runningRelease is the release ch's HelmRelease runs: the newest of its
// history that was deployed, deployed or superseded since; nil when the
// history keeps none.
func runningRelease(ch verify.Check) *verify.Release {
	for i, r := range ch.Releases {
		if r.Deployed != nil && (r.Status == helmDeployed || r.Status == helmSuperseded) {
			return &ch.Releases[i]
		}
	}
	return nil
}
