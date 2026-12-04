package e2e

// A render change between an action's merge and its watch
// (giantswarm-platform-manager#1102): a later manager renders a leaf of the
// values file otherwise — giantswarm-platform-manager#1097 renamed a governed
// server's key — and no migration names it. The installation runs what the
// merge wrote, so the difference is the render's, not the action's: the
// watch does not fail the action, and the live verify reads the installation
// out of date — planned, a reconcile applies the current render — and leaves
// the action as it is.

import (
	"slices"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/client"

	"github.com/giantswarm/giantswarm-platform-manager/internal/actions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/verify"
)

// The leaf the tests render otherwise: the Valkey users Secret of rowan's
// values file, which no input drives and no migration names, written by an
// earlier render under another key.
const (
	usersSecretKey      = "usersExistingSecret: "
	olderUsersSecretKey = "existingUsersSecret: "
	usersSecretLeaf     = "valkey.valkey.auth.usersExistingSecret" // #nosec G101 -- a values path, not a value
)

// withOlderUsersSecretKey has rowan's values file carry the Valkey users
// Secret under the earlier key: in the meta chart's values ConfigMap and —
// where record is true — on record and in the commit the merge wrote, as an
// action committed on an earlier manager wrote it.
func withOlderUsersSecretKey(t *testing.T, st *stack, a actions.Action, record bool) {
	t.Helper()
	asOlderDefinition(t, st, a, record, func(content string) string {
		return strings.Replace(content, usersSecretKey, olderUsersSecretKey, 1)
	})
}

// requireOutOfDate fails unless res reads rowan's values out of date against
// action: the live drift check planned on the one leaf the render changed,
// its reason saying the installation runs what action committed and a
// reconcile applies the render, nothing drifted.
func requireOutOfDate(t *testing.T, what string, res verify.Result, action string) {
	t.Helper()
	d := anyDimension(t, res, liveDrift)
	if d.Mark != verify.Planned || len(d.Differences) != 1 || d.Differences[0].Path != usersSecretLeaf || res.Summary[verify.Drifted] != 0 || res.State == installations.StateDrifted {
		t.Fatalf("%s: %s %+v, summary %v, state %q", what, d.Mark, d.Differences, res.Summary, res.State)
	}
	for _, want := range []string{"Out of date", "action " + action + " committed", "reconcile again"} {
		if !strings.Contains(d.Differences[0].Planned, want) {
			t.Errorf("%s: the reason lacks %q: %q", what, want, d.Differences[0].Planned)
		}
	}
}

// mergedLongAgo has action name's record follow GitHub once (get_action as
// the client c), so its merges carry their commits and the next read takes
// them from the record, then puts them an hour back: the watch that follows
// runs past the rollout's bound.
func mergedLongAgo(t *testing.T, st *stack, c *client.Client, name string) {
	t.Helper()
	a := getAction(t, c, name)
	if len(a.Status.PullRequests) == 0 || slices.ContainsFunc(a.Status.PullRequests, func(pr actions.PullRequest) bool {
		return pr.State != actions.PullRequestMerged || pr.MergeCommit == ""
	}) {
		t.Fatalf("action %s after get_action: not every pull request merged with its commit: %+v", name, a.Status.PullRequests)
	}
	pastTheBound(t, st, storedAction(t, st, name))
}

// The watch runs past the rollout's bound, as on graveler, where a stage
// whose values are not proven the merged ones fails. The merge wrote the
// values file, or left it as the record had it before: the file is read at
// the merge commit then.
func TestWatchActionReadsARenderChangeAfterTheMergeAsOutOfDate(t *testing.T) {
	for _, tc := range []struct {
		name string
		kept bool
	}{
		{name: "the merge wrote the values file"},
		{name: "the merge kept the values file", kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newStack(t)
			a, aliceC := rolledOut(t, st)
			admin := adminLive(t, st)
			withOlderUsersSecretKey(t, st, a, true)
			if tc.kept {
				pr, merge := configsMerge(t, &a, rowan)
				path := "installations/" + rowan + "/apps/" + installations.AgentPlatform + "/" + valuesFileKey + ".patch"
				st.ghs.rewriteBefore(pr.Repository, merge, path, st.ghs.fileAt(pr.Repository, merge, path))
			}
			mergedLongAgo(t, st, aliceC, a.Name)

			w, text, isErr := watchCall(t, admin, a.Name)
			if isErr || !w.Ready || w.State != actions.StateEnabled || len(w.Red) != 0 ||
				w.Action.Status.State != actions.StateEnabled || w.Action.Status.Result == nil || w.Action.Status.Result.State != actions.StateEnabled {
				t.Fatalf("the watch after the render change: %v %s", isErr, text)
			}
			requireOutOfDate(t, "the watch", *w.Verify, a.Name)
			if !slices.ContainsFunc(w.Planned, func(p string) bool {
				return strings.HasPrefix(p, liveDrift+" (runtime): newer definition, not this action's: Out of date")
			}) {
				t.Errorf("the planned dimensions: %q", w.Planned)
			}
			if p, ok := probeOnRecord(w.Action, rowan, liveDrift); !ok || p.Result != string(verify.Planned) || !strings.Contains(p.Message, "Out of date") {
				t.Errorf("the probe on record: %+v", p)
			}

			// verify_installation reads the installation out of date, from the
			// action's inputs and handed verify_capability's alike, and the
			// action stays as the watch left it.
			requireOutOfDate(t, "verify_installation", verifyLive(t, admin, rowan), a.Name)
			requireOutOfDate(t, "verify_installation handed the inputs", verifyLiveWith(t, admin, rowan, verifyWith(t, aliceC, rowan, nil).Inputs), a.Name)
			if stored := storedAction(t, st, a.Name); stored.Status.State != actions.StateEnabled || stageOf(stored, rowan).State != actions.StateEnabled {
				t.Fatalf("the action after verify_installation: %s, stage %+v", stored.Status.State, stageOf(stored, rowan))
			}
		})
	}
}

// The boundary: the merge wrote the leaf as this manager renders it, and the
// installation runs the earlier key — values off what the action committed,
// no render change after the merge. The live drift check reads it drifted,
// and past the bound the stage fails on it.
func TestWatchActionFailsValuesOffWhatTheMergeWrote(t *testing.T) {
	st := newStack(t)
	a, aliceC := rolledOut(t, st)
	admin := adminLive(t, st)
	withOlderUsersSecretKey(t, st, a, false)
	mergedLongAgo(t, st, aliceC, a.Name)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateFailed || w.Action.Status.State != actions.StateFailed ||
		!slices.ContainsFunc(w.Red, func(r string) bool { return strings.HasPrefix(r, liveDrift+" ") }) {
		t.Fatalf("values off the merge's: %v %s", isErr, text)
	}
	d := anyDimension(t, *w.Verify, liveDrift)
	if d.Mark != verify.Drifted || len(d.Differences) != 1 || d.Differences[0].Path != usersSecretLeaf || d.Differences[0].Planned != "" {
		t.Errorf("the live drift check: %s %+v", d.Mark, d.Differences)
	}
}
