package tools

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/internal/actions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/verify"
)

// TestStagesWithoutBaselines reads again the stages rolling out whose pull
// requests are all merged and lack the release that ran at a merge: a later
// stage of a wave merged outside the manager, queued, and a started one whose
// earlier read failed. A stage with every baseline on record, one with a pull
// request still open, one failed and the stage the resync just read are left
// as they are.
func TestStagesWithoutBaselines(t *testing.T) {
	const alder, aspen, elm = "alder", "aspen", "elm"
	merged := func(installation string, number int) actions.PullRequest {
		return actions.PullRequest{Installation: installation, Repository: commitRepository, Number: number, State: actions.PullRequestMerged}
	}
	a := &actions.Action{Spec: actions.Spec{Installations: []string{birch, rowan, alder, aspen, elm}}, Status: actions.Status{
		PullRequests: []actions.PullRequest{
			merged(birch, 1), merged(rowan, 2), merged(alder, 3),
			{Installation: aspen, Repository: commitRepository, Number: 4, State: actions.PullRequestOpen},
			merged(elm, 5),
		},
		Rollout: &actions.Rollout{Installations: []actions.InstallationRollout{
			{Name: birch, State: actions.StateRollingOut},
			{Name: rowan, State: actions.StateRollingOut, Message: stageQueued},
			{Name: alder, State: actions.StateRollingOut, Baselines: []actions.ReleaseBaseline{{Release: "flux-giantswarm/agent-platform", PullRequest: commitRepository + "#3", Version: 10}}},
			{Name: aspen, State: actions.StateRollingOut, Message: stageQueued},
			{Name: elm, State: actions.StateFailed},
		}},
	}}
	require.Equal(t, []int{0, 1}, stagesWithoutBaselines(a, -1))
	require.Equal(t, []int{1}, stagesWithoutBaselines(a, 0))
}

// TestNoteValuesSeen records when a watch first read the merged values,
// answers that time on every later read of them, keeps it through a read
// that could not read the values, and drops it when the values read are
// other ones.
func TestNoteValuesSeen(t *testing.T) {
	const release, merge = "flux-giantswarm/agent-platform", commitRepository + "#2"
	st := &actions.InstallationRollout{Name: rowan}
	read := verify.Check{Mark: verify.AsDefined}

	first := noteValuesSeen(st, release, merge, read, true)
	require.NotNil(t, first)
	at := *first
	require.Equal(t, at, *noteValuesSeen(st, release, merge, read, true))

	require.Nil(t, noteValuesSeen(st, release, merge, verify.Check{Mark: verify.NotChecked}, false))
	require.Len(t, st.ValuesSeen, 1)

	require.Nil(t, noteValuesSeen(st, release, merge, verify.Check{Mark: verify.Drifted}, false))
	require.Empty(t, st.ValuesSeen)
}
