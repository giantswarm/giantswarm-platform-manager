package installations

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestConfigPatchReadsManagementClusterPrivate(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		patch string
		want  bool
	}{
		{name: "unset", patch: "codename: birch\n", want: false},
		{name: "boolean", patch: "managementCluster:\n  private: true\n", want: true},
		{name: "quoted", patch: "managementCluster:\n  private: \"true\"\n", want: true},
		{name: "false", patch: "managementCluster:\n  private: \"false\"\n", want: false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var p configPatch
			require.NoError(t, yaml.Unmarshal([]byte(testCase.patch), &p))
			require.Equal(t, testCase.want, bool(p.ManagementCluster.Private))
		})
	}
}

func TestConfigPatchRefusesANonBooleanPrivate(t *testing.T) {
	var p configPatch
	require.ErrorContains(t, yaml.Unmarshal([]byte("managementCluster:\n  private: maybe\n"), &p), `"maybe" is not a boolean`)
}

func TestPublicButTunnelled(t *testing.T) {
	portals := []Portal{{Host: fixtureHub, Tunnelled: []string{fixtureSibling}}}
	for _, testCase := range []struct {
		name    string
		record  Record
		refused bool
	}{
		{name: "private and tunnelled", record: Record{Name: fixtureSibling, Private: true}},
		{name: "private, no tunnel yet", record: Record{Name: fixtureAggregator, Private: true}},
		{name: "public, no tunnel", record: Record{Name: fixtureAggregator}},
		{name: "public but tunnelled", record: Record{Name: fixtureSibling}, refused: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			err := publicButTunnelled(portals, &testCase.record)
			if !testCase.refused {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, ConfigPatchPath(fixtureSibling)+" does not set managementCluster.private: true")
		})
	}
}
