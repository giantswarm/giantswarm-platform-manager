package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHoldAdmits(t *testing.T) {
	const floor = "4.175.0-rc.21"
	for _, c := range []struct {
		hold string
		want bool
	}{
		{"", true},
		{"4.178.0", true},
		{"4.174.3", false},
		{"4.175.0-rc.21", true},
		{">=4.0.0 <5.0.0", true},
		{">=4.0.0-0 <5.0.0-0", true},
		{">=4.170.0 <4.176.0", true},
		{"<4.174.0", false},
		{">=4.170.0 <4.174.0", false},
		{">=4.178.0 <4.179.0", true},
		{">=4.178.0-0 <4.179.0-0", true},
		{">4.178.0 <4.179.0", true},
		{"~4.178.0", true},
		{"4.178.x", true},
		{"~4.174.0", false},
		{"^4.170.0", true},
		{">=4.170.0", true},
		{">=4.170.0 <4.174.0 || >=5.0.0", false},
		{">=4.178.0 <4.179.0 || >=5.0.0", true},
		{">=5.0.0", false},
		{"not a constraint", false},
	} {
		t.Run(c.hold, func(t *testing.T) {
			require.Equal(t, c.want, holdAdmits(c.hold, floor))
		})
	}
}

func TestUnreadableChartHoldIsRefused(t *testing.T) {
	input, _ := loadInput(t, shapeGiantswarmSlackAppPub)
	input[keyVersions] = map[string]any{keyChart: "not-a-version"}
	_, err := Parse(input)
	require.ErrorContains(t, err, "versions.chart")
	require.ErrorContains(t, err, "neither a version nor a semver range")
}

func TestBoundedHoldAboveTheModelFreeChartDeclaresNoModels(t *testing.T) {
	input, _ := loadInput(t, shapeGiantswarmSlackAppPub)
	input[keyVersions] = map[string]any{keyChart: ">=4.178.0 <4.179.0"}
	in, err := Parse(input)
	require.NoError(t, err)
	require.False(t, in.declaresModels())
}

func TestComponentFloorAtLeast(t *testing.T) {
	for _, c := range []struct {
		hold string
		want bool
	}{
		{"", false},
		{">=2.22.0 <3.0.0", false},
		{"~2.22.0", false},
		{"<3.0.0", false},
		{"2.24.0", true},
		{holdAgentManagerViaSkillManager, true},
		{"^2.25.1", true},
		{">=2.24.0-rc.6 <3.0.0", true},
		{"<3.0.0, >=2.24.0", true},
		{"v2.24.0", true},
		{"2.x", false},
		// As the meta chart reads a range (agent-platform.semverRangeFloor):
		// the lowest floor of its alternatives, none where one has no floor;
		// a version with build metadata is no floor.
		{">=2.23.0 <2.24.0 || >=2.24.0 <3.0.0", false},
		{">=2.24.0 <2.25.0 || >=2.25.0 <3.0.0", true},
		{">=2.23.0+build.1 <2.24.0 || >=2.24.0 <3.0.0", false},
		{">=2.24.0+build.1 >=2.23.0 <3.0.0", false},
	} {
		t.Run(c.hold, func(t *testing.T) {
			require.Equal(t, c.want, componentFloorAtLeast(c.hold, agentManagerViaSkillManager))
		})
	}
}
