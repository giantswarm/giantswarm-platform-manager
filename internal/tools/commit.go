package tools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"k8s.io/client-go/util/retry"

	"github.com/giantswarm/gitops-commit/forge"
	forgegithub "github.com/giantswarm/gitops-commit/forge/github"
	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/sopsenc"

	"github.com/giantswarm/giantswarm-platform-manager/internal/actions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/internal/identity"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/plan"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// ArgSecrets is the commit's own argument: the supplied secret values by
// field, or by <installation>/<field> for one installation of a wave
// (suppliedByTarget). They exist inside the encrypted files and nowhere else.
const ArgSecrets = "secrets"

// SopsConfig is the file of a repository that names the recipients its secret
// files are encrypted for.
const SopsConfig = ".sops.yaml"

// RemoteFactory opens the git remote a commit lands on, with the caller's
// token — never one of the manager's.
type RemoteFactory func(token string) (forge.Remote, error)

// GitHubRemote is the production remote: GitHub at apiURL (empty:
// api.github.com), as the person whose token the call carries.
func GitHubRemote(apiURL string) RemoteFactory {
	return func(token string) (forge.Remote, error) {
		if apiURL == "" {
			return forgegithub.New(token)
		}
		return forgegithub.New(token, forgegithub.WithBaseURL(apiURL))
	}
}

// CommitResult is the answer of mode commit: the Action in pending approval
// with its pull requests, and the plan they carry (markers, never values).
type CommitResult struct {
	Caller       string            `json:"caller"`
	Tool         string            `json:"tool"`
	Capability   string            `json:"capability"`
	Hub          string            `json:"hub"`
	DryRun       bool              `json:"dryRun"`
	Installation string            `json:"installation"`
	Action       *actions.Action   `json:"action,omitempty"`
	Plan         plan.Installation `json:"plan"`
	// PullRequests are the ones opened, in dependency order.
	PullRequests []actions.PullRequest `json:"pullRequests"`
	// UnchangedRepositories had nothing to commit: every file of theirs is on
	// record as the render has it, the secret files kept with their values.
	UnchangedRepositories []string `json:"unchangedRepositories,omitempty"`
	// Next says what follows.
	Next string `json:"next"`
}

// The branch of every pull request an action opens: platform/<action>/<installation>.
const branchPrefix = "platform/"

// capabilityCommit is mode commit of both tools for one installation: the
// gate, the Action in pending approval, the files encrypted for the
// repository's recipients, the pull requests as the caller in dependency order.
func (t *Tools) capabilityCommit(ctx context.Context, tool string, args map[string]any) (any, error) {
	id, _ := identity.FromContext(ctx)
	token, _ := identity.TokenFromContext(ctx)
	if t.d.Actions == nil {
		return nil, fmt.Errorf("%s: mode commit records an Action on the hub and the manager runs without access to the hub's API server (chart actions.enabled, ACTIONS_NAMESPACE); dryRun: true answers the plan", tool)
	}
	if t.d.Remote == nil {
		return nil, fmt.Errorf("%s: mode commit has no git remote to open the pull requests on", tool)
	}
	if t.approvals == nil {
		return nil, fmt.Errorf("%s: mode commit asks the team's approval through klaus-gateway's Team review and no gateway is configured (chart approvals.gatewayURL; get_info reports approvals.configured): nothing is committed that no one can approve", tool)
	}
	one, _ := args[ArgInstallation].(string)
	set := stringSlice(args[ArgInstallations])
	switch {
	case one != "" && len(set) > 0:
		return nil, fmt.Errorf("%s: mode commit takes %s (one installation) or %s (a set), not both", tool, ArgInstallation, ArgInstallations)
	case one == "" && tool == ToolEnableCapability:
		return nil, fmt.Errorf("%s: mode commit takes one installation (%s) — an enablement supplies its secret values; a set is %s's wave", tool, ArgInstallation, ToolReconcileCapability)
	case one == "":
		return t.capabilityWave(ctx, tool, args)
	}
	reason, err := reasonArg(tool, args)
	if err != nil {
		return nil, err
	}
	secrets, err := secretValues(args[ArgSecrets])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tool, err)
	}
	delete(args, ArgSecrets)
	args[ArgContent] = true
	out, env, err := t.capabilityPlan(ctx, tool, args)
	if err != nil {
		return nil, err
	}
	kind := actions.KindEnable
	if tool == ToolReconcileCapability {
		kind = actions.KindReconcile
	}
	def, ok := installations.FindCapability(out.Capability)
	if !ok {
		return nil, fmt.Errorf("%s: %q is not a capability definition", tool, out.Capability)
	}
	typed, _ := args[ArgInputs].(map[string]any)
	inputs := env.inputs[one]
	if inputs == nil {
		inputs = typed
	}
	spec := actions.Spec{Actor: actions.Actor{Login: id.Login, ID: id.ID, Email: id.Email}, Capability: out.Capability, Installations: []string{one}, Inputs: inputs, Kind: kind,
		InputsByInstallation: map[string]map[string]any{one: inputs}, Customer: env.byName[one].Customer != env.hub.Customer, AccountEngineers: accountEngineers(env, one), AccountEngineerOf: accountEngineerOf(env, one), Reason: reason, Markers: markersOf(def, env, one), Rotate: rotateArg(args)}
	spec.DeferredPairs = deferredPairNames(out.Installations)
	spec.GeneratedByInstallation = generatedNames(out.Installations)
	test := installations.TestInstallation(one, env.byName[one].Customer, env.hub)
	if err := t.standupRefusal(tool, test); err != nil {
		return nil, err
	}

	// The gate: the installation is on record readably, read now.
	if refusal := gateRefusal(*out, env.reports[one]); refusal != "" {
		a, err := t.record(ctx, spec, actions.Status{State: actions.StateRefused, Result: &actions.Result{State: actions.StateRefused, Message: refusal, At: now()}})
		if err != nil {
			return nil, fmt.Errorf("%s: commit refused: %s; and the refusal could not be recorded: %w", tool, refusal, err)
		}
		t.d.Log.Info(tool, identity.LogAttr(ctx), "action", a.Name, "installation", one, "state", actions.StateRefused)
		return nil, fmt.Errorf("%s: commit refused: %s — recorded on action %s", tool, refusal, a.Name)
	}

	p, ok := findPlan(*out, one)
	if !ok {
		return nil, fmt.Errorf("%s: %s was not rendered", tool, one)
	}
	if p.Refused != "" {
		return nil, fmt.Errorf("%s: the definition refuses these inputs for %s: %s", tool, one, p.Refused)
	}
	if len(p.MissingInputs) > 0 {
		return nil, fmt.Errorf("%s: %s: %s; nothing is committed", tool, one, missingInputs(p.MissingInputs))
	}
	// The plan carries the governance it changes (capabilityPlan, against
	// what the last reviewed action left).
	g, after := p.Governance, governanceAfter(p)
	if after != "" {
		spec.GovernanceAfter = map[string]string{one: after}
	}
	if p.GovernanceRecord != "" {
		spec.GovernanceBase = map[string]string{one: p.GovernanceRecord}
	}
	if g != nil {
		// One person never changes the governance alone: the Team review,
		// on a test installation too.
		spec.Governance = map[string]plan.GovernanceChange{one: *g}
		test = false
		if err := governanceTooLarge(tool, &actions.Action{Spec: spec}); err != nil {
			return nil, err
		}
	}
	spec.Change = changeSummary(p)
	spec.Changes = map[string][]string{one: plan.Summary(p)}
	spec.KeptByInstallation = keptByInstallation(nil, p)
	if n := p.Diff[plan.ChangeUnknown]; n > 0 {
		return nil, fmt.Errorf("%s: %d file(s) of %s could not be compared against the repository as you (%s); nothing is committed blind", tool, n, one, unknownFiles(p))
	}
	if refusal := commitRefusal(p, env.reports[one].Record); refusal != "" {
		return nil, fmt.Errorf("%s: %s: %s; nothing is committed", tool, one, refusal)
	}
	supplied, err := suppliedByTarget(secrets, []plan.Installation{p})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tool, err)
	}
	secrets = supplied[one]
	values := suppliedGenerated(p, secrets)
	rendered, err := def.Render(inputs, withMarkers(secrets, p.SuppliedOnRecord), render.ModeCommit)
	if err == nil {
		rendered, err = p.ApplyDeferrals(rendered)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: render with the supplied values: %w", tool, err)
	}
	if _, err := targetsOf(ctx, env.c, p, rendered.Files, env.byName[one], env.hub, values); err != nil {
		return nil, fmt.Errorf("%s: %w", tool, err)
	}
	res := CommitResult{Caller: identity.Caller(ctx), Tool: tool, Capability: out.Capability, Hub: out.Hub, Installation: one, Plan: p, PullRequests: []actions.PullRequest{}}
	if len(p.Files)-p.Diff[plan.ChangeUnchanged] == 0 {
		res.Next = "every file is on record as the definition renders it: nothing to commit, no action recorded"
		if g != nil {
			res.Next += "; the governance on record is not what the team reviewed (" + strings.Join(g.Lines, "; ") + "): a reviewed change that types the governance confirms or reverts it"
		}
		return res, nil
	}

	a, err := t.record(ctx, spec, actions.Status{State: actions.StatePendingApproval, Rotated: p.Rotating(), Orphans: orphansFrom(one, p.Checklist), Commit: &actions.CommitStatus{}})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tool, err)
	}
	if err := governanceStored(tool, spec.Governance, a); err != nil {
		return nil, t.fail(ctx, tool, a, nil, nil, err)
	}
	remote, err := t.d.Remote(token)
	if err != nil {
		return nil, t.fail(ctx, tool, a, nil, nil, err)
	}
	title := prTitle(kind, one, out.Capability, a.Name, "")
	prs, unchanged, err := t.openPullRequests(ctx, env, a, p, out.PullRequests, rendered.Files, remote, title, prBody(a, p, out.PullRequests), values)
	res.UnchangedRepositories = unchanged
	if err != nil {
		return nil, t.fail(ctx, tool, a, remote, prs, err)
	}
	if err := t.finishCommit(ctx, a); err != nil {
		return nil, t.fail(ctx, tool, a, remote, prs, err)
	}
	t.d.Log.Info(tool, identity.LogAttr(ctx), "action", a.Name, "installation", one, "state", a.Status.State, "pullRequests", len(prs))
	// The plan read the record moments ago and the branch was cut from the
	// default branch since: a governance merged in between would be written
	// over without anyone seeing it, so it is recorded as a governance change
	// of the action (status.governance): the review, its governance block and
	// the reviewers' team check follow.
	if moved, what := t.governanceRecordMoved(ctx, p); moved {
		if a, err = t.recordMoved(ctx, a, one, what); err != nil {
			return nil, t.fail(ctx, tool, a, remote, prs, err)
		}
		test = false
	}
	t.auditGovernance(ctx, "governance_change_committed", a)
	a, err = t.requestApproval(ctx, a, tool, test)
	if err != nil {
		return nil, fmt.Errorf("%w — the pull requests are open (%s) and the action pends approval; %s posts the review", err, prList(prs), ToolMergeAction)
	}
	res.Action = a
	res.PullRequests = prs
	if test {
		res.Next = fmt.Sprintf("%s is a test installation: no Team review; the pull requests are open as you, and once green you merge them with %s, which tells the team's standup channel", one, ToolMergeAction)
		return res, nil
	}
	res.Next = fmt.Sprintf("the action waits for the team's approval (review %s in %s); the pull requests are open as you, and once approved and green you merge them with %s", a.Status.Approval.ReviewID, a.Status.Approval.Channel, ToolMergeAction)
	return res, nil
}

// openPullRequests opens one installation's pull requests as the caller, one
// per repository in planned's order on platform/<action>/<installation>: the
// secret files encrypted for the repository's recipients, the values the
// commit holds (values, by generated name) written in place of their
// placeholders, a plain file byte-equal to the plan. It answers the pull
// requests opened (also on error, for the record) and the repositories left
// with nothing to commit.
func (t *Tools) openPullRequests(ctx context.Context, env *planned, a *actions.Action, p plan.Installation, planned []plan.PullRequest, rendered render.Fileset, remote forge.Remote, title, body string, values map[string]string) ([]actions.PullRequest, []string, error) {
	targets, err := targetsOf(ctx, env.c, p, rendered, env.byName[p.Name], env.hub, values)
	if err != nil {
		return nil, nil, err
	}
	req := forge.Request{Branch: branchPrefix + a.Name + "/" + p.Name, Title: title, Body: body}
	var prs []actions.PullRequest
	var unchanged []string
	for _, pl := range planned {
		if err := ctx.Err(); err != nil {
			return prs, unchanged, err
		}
		tg := targets[pl.Repository]
		if tg == nil {
			continue
		}
		files, err := encrypt(pl.Repository, tg)
		if err != nil {
			return prs, unchanged, err
		}
		if len(files) == 0 {
			unchanged = append(unchanged, pl.Repository)
			continue
		}
		if leak := placeholderLeak(files); leak != "" {
			return prs, unchanged, fmt.Errorf("%s: %s still carries a placeholder after encryption; nothing is committed", pl.Repository, leak)
		}
		owner, repo, err := gh.SplitRepo(pl.Repository)
		if err != nil {
			return prs, unchanged, err
		}
		base, err := gh.DefaultBranch(ctx, env.c, owner, repo)
		if err != nil {
			return prs, unchanged, err
		}
		loc, err := provenance.Explicit(pl.Repository, base, "")
		if err != nil {
			return prs, unchanged, err
		}
		opened, err := t.openCommitPullRequest(ctx, a, remote, req, forge.Change{Location: loc, Files: files}, p.Name)
		prs = append(prs, opened...)
		if err != nil {
			return prs, unchanged, remoteError(pl.Repository, err)
		}
	}
	return prs, unchanged, ctx.Err()
}

// A remote write can finish after the caller cancels. Its receipt and any
// cleanup must still reach the Action, within a separate, bounded deadline.
const commitRecoveryTimeout = 30 * time.Second

func (t *Tools) recordCommitStatus(ctx context.Context, a *actions.Action, mutate func(*actions.Status) error) error {
	recordContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitRecoveryTimeout)
	defer cancel()
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		latest, err := t.d.Actions.Get(recordContext, a.Name)
		if err != nil {
			return err
		}
		status := latest.Status
		if err := mutate(&status); err != nil {
			return err
		}
		updated, err := t.d.Actions.UpdateStatus(recordContext, latest, status)
		if err == nil {
			*a = *updated
		}
		return err
	})
}

func (t *Tools) recordPullRequest(ctx context.Context, a *actions.Action, pr actions.PullRequest) error {
	return t.recordCommitStatus(ctx, a, func(status *actions.Status) error {
		if !slices.ContainsFunc(status.PullRequests, func(existing actions.PullRequest) bool {
			return existing.Repository == pr.Repository && existing.Number == pr.Number
		}) {
			status.PullRequests = append(status.PullRequests, pr)
		}
		if status.Commit != nil {
			status.Commit.Pending = slices.DeleteFunc(status.Commit.Pending, func(intent actions.PullRequestIntent) bool {
				return intent.Repository == pr.Repository && intent.Head == pr.Head
			})
		}
		return nil
	})
}

func commitActive(a *actions.Action) error {
	if a.Status.State != actions.StatePendingApproval || (a.Status.Approval != nil && a.Status.Approval.Decision != "") {
		return fmt.Errorf("action %s is %s; pull request creation stopped", a.Name, a.Status.State)
	}
	return nil
}

type openingRemote struct {
	forge.Remote
	attempted bool
}

func (r *openingRemote) OpenPullRequest(ctx context.Context, repository forge.Repository, head, base, title, body string) (forge.PullRequest, error) {
	r.attempted = true
	return r.Remote.OpenPullRequest(ctx, repository, head, base, title, body)
}

func (t *Tools) openCommitPullRequest(ctx context.Context, a *actions.Action, remote forge.Remote, request forge.Request, change forge.Change, installation string) ([]actions.PullRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	intent := actions.PullRequestIntent{Installation: installation, Repository: change.Location.Repository.String(), Head: request.Branch}
	if err := t.recordCommitStatus(ctx, a, func(status *actions.Status) error {
		if err := commitActive(&actions.Action{Name: a.Name, Status: *status}); err != nil {
			return err
		}
		if status.Commit == nil {
			status.Commit = &actions.CommitStatus{}
		}
		status.Commit.Pending = append(status.Commit.Pending, intent)
		return nil
	}); err != nil {
		return nil, err
	}
	trackedRemote := &openingRemote{Remote: remote}
	opened, openErr := forge.Open(ctx, trackedRemote, request, []forge.Change{change})
	if openErr != nil && !trackedRemote.attempted {
		recordErr := t.recordCommitStatus(ctx, a, func(status *actions.Status) error {
			status.Commit.Pending = slices.DeleteFunc(status.Commit.Pending, func(pending actions.PullRequestIntent) bool { return pending == intent })
			return nil
		})
		return nil, errors.Join(openErr, recordErr)
	}
	if openErr != nil {
		recoveryContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitRecoveryTimeout)
		found, exists, lookupErr := remote.FindPullRequest(recoveryContext, change.Location.Repository, request.Branch)
		cancel()
		if exists && lookupErr == nil {
			opened = append(opened, found)
		}
		openErr = errors.Join(openErr, lookupErr)
	}
	var prs []actions.PullRequest
	for _, openedPR := range opened {
		pr := actions.PullRequest{Installation: installation, Repository: openedPR.Repository.String(), Number: openedPR.Number, URL: openedPR.URL, State: actions.PullRequestOpen, Head: openedPR.Head, HeadSHA: openedPR.HeadSHA}
		prs = append(prs, pr)
		if err := t.recordPullRequest(ctx, a, pr); err != nil {
			return prs, errors.Join(openErr, err)
		}
	}
	return prs, errors.Join(openErr, commitActive(a), ctx.Err())
}

func (t *Tools) finishCommit(ctx context.Context, a *actions.Action) error {
	return t.recordCommitStatus(ctx, a, func(status *actions.Status) error {
		if err := commitActive(&actions.Action{Name: a.Name, Status: *status}); err != nil {
			return err
		}
		if status.Commit != nil {
			if len(status.Commit.Pending) > 0 {
				return fmt.Errorf("action %s has unresolved pull request writes", a.Name)
			}
			status.Commit.Complete = true
		}
		return ctx.Err()
	})
}

// markersOf are the definition's enabled markers of the installations,
// resolved to their repositories as "owner/repo:path": what the resync reads
// to see a fileset gone from the default branch again. An installation whose
// repositories are not on record has none.
// accountEngineers names the account engineer the catalog records for each
// customer installation among names (an installation of another customer than
// the hub's), in that order and without repeats; a customer installation the
// catalog names none for reads "none on record for <installation>", so the
// Account Engineers' channel sees the gap instead of nothing.
func accountEngineers(env *planned, names ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		inst := env.byName[n]
		if inst.Customer == env.hub.Customer {
			continue
		}
		ae := inst.AccountEngineer
		if ae == "" {
			ae = "none on record for " + n
		}
		if !seen[ae] {
			seen[ae] = true
			out = append(out, ae)
		}
	}
	return out
}

// accountEngineerOf maps each customer installation among names to its
// account engineer, worded as accountEngineers words it.
func accountEngineerOf(env *planned, names ...string) map[string]string {
	out := map[string]string{}
	for _, n := range names {
		if ae := accountEngineers(env, n); len(ae) > 0 {
			out[n] = ae[0]
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// reasonArg is the commit's reason: why the actor makes the change, required.
func reasonArg(tool string, args map[string]any) (string, error) {
	reason, _ := args[ArgReason].(string)
	if reason = strings.TrimSpace(reason); reason == "" {
		return "", fmt.Errorf("%s: mode commit needs %s — why you make the change, in a sentence the team's review shows (platformctl --reason): nothing is committed", tool, ArgReason)
	}
	return reason, nil
}

func markersOf(def installations.Capability, env *planned, names ...string) map[string]string {
	out := map[string]string{}
	for _, n := range names {
		if repo := def.Repository(env.byName[n].Repositories); repo != "" {
			out[n] = repo + ":" + def.EnabledMarker(n)
		}
	}
	return out
}

// record creates the Action with its initial status.
func (t *Tools) record(ctx context.Context, spec actions.Spec, status actions.Status) (*actions.Action, error) {
	name, err := actions.NewName(spec.Kind, spec.Installations[0])
	if err != nil {
		return nil, err
	}
	return t.d.Actions.Create(ctx, actions.Action{Name: name, Spec: spec, Status: status})
}

// fail moves the Action to failed and answers the error naming the action.
// With a remote, the pull requests opened so far are closed as the caller
// with their branches — a failed commit leaves nothing open for someone to
// find — and recorded closed; one the remote refused to close stays open on
// the record and in the answer, for deny_action. Without a remote (a merge
// whose head moved: the pull request carries someone's commit) they stay
// open, and the answer says so.
func (t *Tools) fail(ctx context.Context, tool string, a *actions.Action, remote forge.Remote, prs []actions.PullRequest, cause error) error {
	var left []string
	open := len(openPRs(prs))
	if remote != nil && open > 0 {
		cleanupContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitRecoveryTimeout)
		left = closeOpen(cleanupContext, remote, prs)
		cancel()
	}
	var outcome string
	switch {
	case open == 0:
		outcome = "no confirmed pull request open"
	case remote == nil:
		outcome = fmt.Sprintf("%d pull request(s) open (%s)", open, prList(prs))
	case len(left) > 0:
		outcome = fmt.Sprintf("%d pull request(s) closed, %d could not be closed and stay open (%s) — %s closes them", open-len(left), len(left), strings.Join(left, "; "), ToolDenyAction)
	default:
		outcome = fmt.Sprintf("its %d pull request(s) closed (%s)", open, prList(prs))
	}
	if err := t.recordCommitStatus(ctx, a, func(status *actions.Status) error {
		for _, pr := range prs {
			index := slices.IndexFunc(status.PullRequests, func(existing actions.PullRequest) bool {
				return existing.Repository == pr.Repository && existing.Number == pr.Number
			})
			if index < 0 {
				status.PullRequests = append(status.PullRequests, pr)
			} else if status.PullRequests[index].State == actions.PullRequestOpen {
				status.PullRequests[index] = pr
			}
			if status.Commit != nil {
				status.Commit.Pending = slices.DeleteFunc(status.Commit.Pending, func(intent actions.PullRequestIntent) bool {
					return intent.Repository == pr.Repository && intent.Head == pr.Head
				})
			}
		}
		message := cause.Error() + "; " + outcome
		if status.Commit != nil && len(status.Commit.Pending) > 0 {
			message += fmt.Sprintf("; %d pull request write(s) unresolved; read or deny the Action again to recover them", len(status.Commit.Pending))
		}
		if status.State != actions.StateDenied && (status.Approval == nil || status.Approval.Decision != actions.DecisionDenied) {
			status.State = actions.StateFailed
			status.Result = &actions.Result{State: actions.StateFailed, Message: message, At: now()}
		} else if status.Result != nil {
			status.Result.Message += "; " + message
		}
		return nil
	}); err != nil {
		return fmt.Errorf("%s: %w; and action %s could not record the failure: %v", tool, cause, a.Name, err)
	}
	if a.Status.Commit != nil && len(a.Status.Commit.Pending) > 0 {
		outcome += fmt.Sprintf("; %d pull request write(s) unresolved", len(a.Status.Commit.Pending))
	}
	t.d.Log.Info(tool, "action", a.Name, "state", a.Status.State, "pullRequests", len(prs), "stillOpen", len(openPRs(prs)))
	return fmt.Errorf("%s: %w — action %s is %s, %s", tool, cause, a.Name, a.Status.State, outcome)
}

// closeOpen closes every open pull request of prs as the remote's person,
// deleting the branch, and marks it closed in place. It answers what could
// not be closed, each with its error.
func closeOpen(ctx context.Context, remote forge.Remote, prs []actions.PullRequest) []string {
	var left []string
	for i, pr := range prs {
		if pr.State != actions.PullRequestOpen {
			continue
		}
		cpr, err := commitPR(pr)
		if err == nil {
			err = remote.Close(ctx, cpr, true)
		}
		if err != nil {
			left = append(left, fmt.Sprintf("%s#%d: %v", pr.Repository, pr.Number, remoteError(pr.Repository, err)))
			continue
		}
		prs[i].State = actions.PullRequestClosed
	}
	return left
}

// gateRefusal is why the commit for r is refused, or "": the installation is
// not on record readably as the person — its repositories unknown to the
// registry, or unreadable as you. It names the installation and the reason.
func gateRefusal(out CapabilityResult, r installations.Report) string {
	for _, s := range out.Skipped {
		if s.Name == r.Name {
			return fmt.Sprintf("%s is %s (%s); the record is read before any write and nothing is written blind", r.Name, s.Reason, strings.Join(s.Errors, "; "))
		}
	}
	return ""
}

// target is one repository's share of the commit: the files that change,
// with the supplied values in, which of them exist on record, and the
// encrypter built from the repository's .sops.yaml — whose rules decide,
// by path, which files are secret files.
type target struct {
	// enc is nil for a repository without a .sops.yaml: every file of it is
	// plain, and a generated value has nowhere to land (noSops says so).
	enc    *sopsenc.Encryptor
	noSops error
	files  []sopsenc.File
	exists map[string]bool
	// deletes are the files the plan deletes (a removal of kind
	// deleted-file): taken out of the tree.
	deletes []string
}

// targetAt is repository's target, made on first use with its encrypter,
// read as the caller. A repository without a .sops.yaml (teleport-fleet's
// tunnelport values are plain) gets a target without one: its plain files
// pass through, and a file carrying a generated value refuses the commit
// when it is added (plain writes the plan makes there need no recipients).
func targetAt(ctx context.Context, c *gh.Client, targets map[string]*target, repository string) (*target, error) {
	if tg := targets[repository]; tg != nil {
		return tg, nil
	}
	tg := &target{exists: map[string]bool{}}
	enc, err := encrypter(ctx, c, repository)
	switch {
	case err == nil:
		tg.enc = enc
	case errors.Is(err, gh.ErrNotFound):
		tg.noSops = err
	default:
		return nil, err
	}
	targets[repository] = tg
	return tg, nil
}

// isSecretFile says whether path is a secret file by the repository's
// rules; without a .sops.yaml nothing is.
func (tg *target) isSecretFile(path string) bool {
	return tg.enc != nil && tg.enc.IsSecretFile(path)
}

// encrypter reads repository's .sops.yaml as the caller and builds the
// encrypter for its recipients and its rules.
func encrypter(ctx context.Context, c *gh.Client, repository string) (*sopsenc.Encryptor, error) {
	owner, repo, err := gh.SplitRepo(repository)
	if err != nil {
		return nil, err
	}
	sopsYAML, err := gh.ReadFile(ctx, c, owner, repo, SopsConfig)
	if err != nil {
		return nil, fmt.Errorf("%s has no %s readable as you (%w): the generated secrets are encrypted for the repository's recipients and nothing is written without them", repository, SopsConfig, err)
	}
	enc, err := sopsenc.New([]byte(sopsYAML))
	if err != nil {
		return nil, fmt.Errorf("%s/%s: %w", repository, SopsConfig, err)
	}
	return enc, nil
}

// targetsOf pairs the render with the supplied values against the plan (the
// render with markers): only files that change are committed — a secret file
// on record that the render leaves as it is outside the values is unchanged
// and never generated again; one the plan writes (its plaintext skeleton
// changed, or a rotation rewrites it: a file to write needs a value frozen in
// it) is written anew with every value it holds, the plan saying which and
// the dry run having shown it — and a plain file must be byte-identical to
// the plan — a supplied value never lands outside a secret file. A file with
// several owners
// is committed as the plan wrote it: a kustomization with the includes landed
// in it or the entries of other owners kept, the dex patch with their keys
// kept, the platform patch with the installation's own audiences kept, the
// tunnelport values with the hub's entries edited in, read as the caller now.
// values are the generated values the commit holds already, by name — a
// wave's shared draws, the person's supplied ones — written in place of
// their placeholders in the secret files, and drawn by nothing else.
func targetsOf(ctx context.Context, c *gh.Client, p plan.Installation, rendered render.Fileset, inst, hub installations.Installation, values map[string]string) (map[string]*target, error) {
	planned := map[string]plan.File{}
	for _, f := range p.Files {
		planned[f.Repository+":"+f.Path] = f
	}
	rotated := p.Rotated()
	out := map[string]*target{}
	for _, repo := range plan.SortedRepositories(rendered) {
		resolved := plan.ResolveRepository(string(repo), inst, hub)
		for path, f := range rendered[repo] {
			pf, ok := planned[resolved+":"+path]
			if !ok {
				return nil, fmt.Errorf("%s:%s is rendered but not in the plan", resolved, path)
			}
			if pf.Change == plan.ChangeUnchanged {
				continue
			}
			tg, err := targetAt(ctx, c, out, resolved)
			if err != nil {
				return nil, err
			}
			content := f.Content
			if tg.enc == nil && len(f.Generated) > 0 {
				return nil, fmt.Errorf("%s:%s carries a generated value: %w", resolved, path, tg.noSops)
			}
			if !tg.isSecretFile(path) {
				// A shared file and a file the definition edits on record
				// are written as the plan has them, not as rendered.
				if !plan.Shared(path) && f.Edit == nil && string(f.Content) != pf.Content {
					return nil, fmt.Errorf("%s:%s is a plain file and a supplied value would land in it; nothing is committed", resolved, path)
				}
				content = []byte(pf.Content)
			}
			// A secret file the plan updates is written anew when the plan
			// rewrites it: its skeleton changed, or a rotation rewrites it.
			// The guard stays for a generated value on record the plan does
			// not rotate: never generated again.
			tg.exists[path] = pf.Change == plan.ChangeUpdate && len(f.Generated) > 0 && !pf.Rewritten && !rotated[resolved+":"+path]
			content, generated := withValues(content, f.Generated, values)
			if len(generated) < len(f.Generated) && !tg.isSecretFile(path) {
				return nil, fmt.Errorf("%s:%s is a plain file and a value the commit holds would land in it; nothing is committed", resolved, path)
			}
			tg.files = append(tg.files, sopsenc.File{Path: path, Content: content, Generated: generated})
		}
	}
	for _, inc := range p.Includes {
		pf, ok := planned[inc.Repository+":"+inc.Path]
		if !ok {
			return nil, fmt.Errorf("%s:%s lists %s but the kustomization is not in the plan", inc.Repository, inc.Path, inc.Resource)
		}
		if pf.Change != plan.ChangeUpdate {
			continue
		}
		tg, err := targetAt(ctx, c, out, inc.Repository)
		if err != nil {
			return nil, err
		}
		// One file per kustomization, however many includes land in it; a
		// plain file, never one the record keeps (exists).
		if !slices.ContainsFunc(tg.files, func(f sopsenc.File) bool { return f.Path == inc.Path }) {
			tg.files = append(tg.files, sopsenc.File{Path: inc.Path, Content: []byte(pf.Content)})
		}
	}
	// The files the plan deletes, and a kustomization on record it unlists
	// one from that is neither rendered nor an include's: written as the plan
	// has it, never an encrypted one.
	for _, pf := range unrendered(p, rendered, inst, hub) {
		tg, err := targetAt(ctx, c, out, pf.Repository)
		if err != nil {
			return nil, err
		}
		if pf.Change == plan.ChangeDelete {
			tg.deletes = append(tg.deletes, pf.Path)
			continue
		}
		if tg.isSecretFile(pf.Path) {
			return nil, fmt.Errorf("%s:%s is encrypted by the repository's rules and the plan would edit it: the manager decrypts nothing; nothing is committed", pf.Repository, pf.Path)
		}
		tg.files = append(tg.files, sopsenc.File{Path: pf.Path, Content: []byte(pf.Content)})
	}
	for _, tg := range out {
		sort.Slice(tg.files, func(i, j int) bool { return tg.files[i].Path < tg.files[j].Path })
	}
	return out, nil
}

// unrendered are the files of the plan to write that neither the render
// nor an include names: a file it deletes (a removal of kind deleted-file),
// and a kustomization on record it unlists one from.
func unrendered(p plan.Installation, rendered render.Fileset, inst, hub installations.Installation) []plan.File {
	var out []plan.File
	for _, pf := range p.Files {
		if pf.Change != plan.ChangeDelete && pf.Change != plan.ChangeUpdate {
			continue
		}
		if pf.Change == plan.ChangeUpdate && slices.ContainsFunc(p.Includes, func(inc plan.Include) bool { return inc.Repository == pf.Repository && inc.Path == pf.Path }) {
			continue
		}
		if !renderedAt(rendered, pf.Repository, pf.Path, inst, hub) {
			out = append(out, pf)
		}
	}
	return out
}

// renderedAt says whether the render names repository:path, its repository
// resolved for the installation.
func renderedAt(rendered render.Fileset, repository, path string, inst, hub installations.Installation) bool {
	for repo, files := range rendered {
		if _, ok := files[path]; ok && plan.ResolveRepository(string(repo), inst, hub) == repository {
			return true
		}
	}
	return false
}

// encrypt fills the generated values in and encrypts every secret file of
// repository for the recipients its .sops.yaml names; plain files pass
// through. A secret file on record is left out, unless the plan rotates it.
// A repository without a .sops.yaml has plain files only (a generated value
// refused the target already): they pass through as they are.
func encrypt(repository string, tg *target) (map[string][]byte, error) {
	if tg.enc == nil {
		out := make(map[string][]byte, len(tg.files)+len(tg.deletes))
		for _, f := range tg.files {
			if len(f.Generated) > 0 {
				return nil, fmt.Errorf("%s: %s carries a generated value: %w", repository, f.Path, tg.noSops)
			}
			if !tg.exists[f.Path] {
				out[f.Path] = f.Content
			}
		}
		return withDeletes(out, tg.deletes), nil
	}
	files, err := tg.enc.Encrypt(tg.files, func(path string) bool { return tg.exists[path] })
	if err != nil {
		return nil, fmt.Errorf("%s: encrypt: %w", repository, err)
	}
	return withDeletes(files, tg.deletes), nil
}

// withDeletes is files with each of deletes taken out of the tree: a nil
// content is a deletion to the commit.
func withDeletes(files map[string][]byte, deletes []string) map[string][]byte {
	if files == nil && len(deletes) > 0 {
		files = map[string][]byte{}
	}
	for _, p := range deletes {
		files[p] = nil
	}
	return files
}

// The prefixes a generated and a supplied placeholder open with.
var placeholderPrefixes = []string{strings.TrimSuffix(render.Placeholder(""), ")"), strings.TrimSuffix(render.Supplied(""), ")")}

// placeholderLeak names a file whose outgoing content still carries a
// generated or supplied placeholder, or "".
func placeholderLeak(files map[string][]byte) string {
	for path, content := range files {
		for _, prefix := range placeholderPrefixes {
			if strings.Contains(string(content), prefix) {
				return path
			}
		}
	}
	return ""
}

// secretValues reads the secrets argument: an object of field → value.
func secretValues(v any) (map[string]string, error) {
	if v == nil {
		return map[string]string{}, nil
	}
	raw, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an object of field: value", ArgSecrets)
	}
	out := make(map[string]string, len(raw))
	for field, value := range raw {
		s, ok := value.(string)
		if !ok || s == "" {
			return nil, fmt.Errorf("%s.%s must be a non-empty string", ArgSecrets, field)
		}
		out[field] = s
	}
	return out, nil
}

// withMarkers is the commit's secrets: the values the person supplied, and
// the dry run's marker for every supplied field whose files stand on record
// — a secret file on record is never generated again, targetsOf writes no
// file the plan leaves unchanged, so no marker leaves; placeholderLeak
// guards the rest.
func withMarkers(secrets map[string]string, onRecord []string) map[string]string {
	out := make(map[string]string, len(secrets)+len(onRecord))
	maps.Copy(out, secrets)
	for _, field := range onRecord {
		out[field] = render.Supplied(field)
	}
	return out
}

// ScopeSeparator joins an installation and a field in a secrets key that
// supplies the value to that installation alone: <installation>/<field>.
const ScopeSeparator = "/"

// suppliedByTarget hands each target the values its plan's suppliedSecrets
// name: the key <installation>/<field> for that installation alone, else
// the key <field> for every target that asks for it — the two sides of a
// pairing hold one value. It refuses a field a target misses and a key no
// target asks for — a field whose files stand on record is not asked for.
// Nothing here names a value.
func suppliedByTarget(secrets map[string]string, targets []plan.Installation) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string, len(targets))
	used := map[string]bool{}
	var missing []string
	for _, p := range targets {
		own := make(map[string]string, len(p.SuppliedSecrets))
		var lacks []string
		for _, f := range p.SuppliedSecrets {
			key := p.Name + ScopeSeparator + f
			if _, ok := secrets[key]; !ok {
				key = f
			}
			if v := secrets[key]; v != "" {
				own[f] = v
				used[key] = true
				continue
			}
			lacks = append(lacks, f)
		}
		if len(lacks) > 0 {
			missing = append(missing, p.Name+": "+strings.Join(lacks, ", "))
		}
		out[p.Name] = own
	}
	var unknown []string
	for key := range secrets {
		if !used[key] {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	switch {
	case len(missing) > 0:
		return nil, fmt.Errorf("%s misses the value(s) of %s: the plan's suppliedSecrets name every field, as <field> or <installation>%s<field>", ArgSecrets, strings.Join(missing, "; "), ScopeSeparator)
	case len(unknown) > 0:
		return nil, fmt.Errorf("%s names %s, which the plan does not ask for", ArgSecrets, strings.Join(unknown, ", "))
	}
	return out, nil
}

// remoteError says what GitHub refused and what the person can do about it.
func remoteError(repository string, err error) error {
	if auth, ok := errors.AsType[*forge.AuthError](err); ok {
		return fmt.Errorf("GitHub refused your token on %s (%s, HTTP %d): the App %s must be installed on the repository with contents: write and pull requests: write, and you must be able to write there — %w", repository, auth.Op, auth.Status, ToolPrefix, err)
	}
	return fmt.Errorf("%s: %w", repository, err)
}

// prType is the conventional-commit type of an action's pull requests: an
// enablement adds the capability to the installation (feat), a reconcile
// brings the record back to the definition (fix).
func prType(kind string) string {
	if kind == actions.KindReconcile {
		return "fix"
	}
	return "feat"
}

// prTitle is the title of every pull request of an action, in the
// conventional-commit form the repositories' semantic-pull-request check
// accepts as opened: `<type>(<installation>): <kind> <capability> (<action>)`,
// a detail (a wave's stage) after the action id. The action id stays in the
// title; TestPRTitleIsSemantic holds the shape to the check's default pattern.
func prTitle(kind, installation, capability, action, detail string) string {
	if detail != "" {
		action += ", " + detail
	}
	return fmt.Sprintf("%s(%s): %s %s (%s)", prType(kind), installation, kind, capability, action)
}

// prBody is the text of every pull request of the action: the action id, the
// installation, the files, the generated secrets by name, what the commit
// loses of the encrypted files on record it writes over — never a value — and
// the objects it takes off the record that stay on the cluster (checklist).
func prBody(a *actions.Action, p plan.Installation, prs []plan.PullRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Action `%s`: %s %s on %s, opened by %s as the person.\n\n", a.Name, a.Spec.Kind, a.CapabilityOf(p.Name), p.Name, ToolPrefix)
	if a.Spec.Reason != "" {
		fmt.Fprintf(&b, "Why: %s\n\n", a.Spec.Reason)
	}
	fmt.Fprintf(&b, "Pull requests of this action, in dependency order (a pull request whose files create an object another one's files reference merges first):\n")
	for _, pr := range prs {
		fmt.Fprintf(&b, "%d. %s — %d file(s)", pr.Order, pr.Repository, pr.Changes)
		if after := pr.AfterClause(); after != "" {
			fmt.Fprintf(&b, ", %s", after)
		}
		b.WriteString("\n")
	}
	if len(p.GeneratedSecrets) > 0 {
		b.WriteString("\nGenerated secrets, by name; the values exist only inside the encrypted files:\n")
		for _, g := range p.GeneratedSecrets {
			fmt.Fprintf(&b, "- %s (%s, %d)", g.Name, g.Kind, g.Length)
			switch {
			case g.Rotates && g.ForcedBy == plan.ForcedByRequest:
				fmt.Fprintf(&b, " — rotated on request: a new value replaces the one on record in %s", strings.Join(g.FrozenIn, ", "))
			case g.Rotates:
				fmt.Fprintf(&b, " — rotated: a new value replaces the one on record in %s (forced by %s)", strings.Join(g.FrozenIn, ", "), g.ForcedBy)
			case g.Kept:
				fmt.Fprintf(&b, " — kept: the value on record in %s stands, nothing written", strings.Join(g.FrozenIn, ", "))
			case g.DrawnWith != "":
				fmt.Fprintf(&b, " — drawn once for the wave with %s: %s takes the same value", g.DrawnWith, g.Peer)
			case g.Supplied:
				fmt.Fprintf(&b, " — supplied by the actor: the value on record in %s", g.Peer)
			}
			b.WriteString("\n")
		}
	}
	if len(p.SuppliedSecrets) > 0 {
		fmt.Fprintf(&b, "\nSupplied secrets, by field: %s.\n", strings.Join(p.SuppliedSecrets, ", "))
	}
	if len(p.SuppliedOnRecord) > 0 {
		fmt.Fprintf(&b, "\nSupplied values on record, kept: %s — their files stand, nothing of them is written.\n", strings.Join(p.SuppliedOnRecord, ", "))
	}
	writeLost(&b, p.Files)
	writeKept(&b, p.Files)
	for _, on := range plan.ChecklistByInstallation(p.Name, p.Checklist) {
		fmt.Fprintf(&b, "\nThe fleet's Kustomization over the tree does not prune: once merged, these objects the change takes off the record stay on %s until a person deletes them, in this order:\n", on.Installation)
		for _, o := range on.Objects {
			fmt.Fprintf(&b, "- [ ] %s\n", o.Line())
		}
	}
	b.WriteString("\nThe action waits for the team's approval; merge follows it in this order.\n")
	return b.String()
}

// writeLost names, for every encrypted file on record the commit writes over
// unread, the values it drops and the encrypted texts it replaces whole
// (plan.File's Dropped and Replaced); nothing where it loses none.
func writeLost(b *strings.Builder, files []plan.File) {
	header := false
	for _, f := range files {
		if len(f.Dropped) == 0 && len(f.Replaced) == 0 {
			continue
		}
		if !header {
			b.WriteString("\nEncrypted values on record this commit writes over unread (the manager decrypts nothing):\n")
			header = true
		}
		fmt.Fprintf(b, "- %s:", f.Path)
		if len(f.Dropped) > 0 {
			fmt.Fprintf(b, " drops %s, rendered by no input;", strings.Join(f.Dropped, ", "))
		}
		if len(f.Replaced) > 0 {
			fmt.Fprintf(b, " replaces %s whole, so a key it holds that the definition does not render is lost;", strings.Join(f.Replaced, ", "))
		}
		b.WriteString("\n")
	}
}

// writeKept names, for every shared file the commit writes, the entries other
// owners added that it keeps beside the render (plan.File's Kept): an entry
// added by hand stays; nothing where a written file keeps none.
func writeKept(b *strings.Builder, files []plan.File) {
	header := false
	for _, f := range files {
		if f.Change == plan.ChangeUnchanged || len(f.Kept) == 0 {
			continue
		}
		entries := make([]string, 0, len(f.Kept))
		for _, k := range f.Kept {
			if k.Digest == "" {
				entries = append(entries, k.String())
			}
		}
		if len(entries) == 0 {
			continue
		}
		if !header {
			b.WriteString("\nEntries on record the definition does not render, kept beside it:\n")
			header = true
		}
		fmt.Fprintf(b, "- %s: %s\n", f.Path, strings.Join(entries, ", "))
	}
}

// keptByInstallation adds to byName, created when nil, the entries of p's
// audience lists its files keep beside the render (plan.LiveKept), under
// p's name; an installation that keeps none adds nothing. The live probes
// read them back from the Action.
func keptByInstallation(byName map[string][]plan.Kept, p plan.Installation) map[string][]plan.Kept {
	kept := p.LiveKept()
	if len(kept) == 0 {
		return byName
	}
	if byName == nil {
		byName = map[string][]plan.Kept{}
	}
	byName[p.Name] = kept
	return byName
}

func findPlan(out CapabilityResult, name string) (plan.Installation, bool) {
	for _, p := range out.Installations {
		if p.Name == name {
			return p.Installation, true
		}
	}
	return plan.Installation{}, false
}

func unknownFiles(p plan.Installation) string {
	var names []string
	for _, f := range p.Files {
		if f.Change == plan.ChangeUnknown {
			names = append(names, f.Repository+":"+f.Path+": "+f.Error)
		}
	}
	return strings.Join(names, "; ")
}

func prList(prs []actions.PullRequest) string {
	names := make([]string, 0, len(prs))
	for _, pr := range prs {
		names = append(names, fmt.Sprintf("%s#%d", pr.Repository, pr.Number))
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func now() *time.Time {
	t := time.Now().UTC()
	return &t
}
