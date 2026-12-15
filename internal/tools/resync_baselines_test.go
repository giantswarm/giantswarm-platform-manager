package tools

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/internal/actions"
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
