package e2e

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/plan"
	"github.com/giantswarm/giantswarm-platform-manager/internal/tools"
)

func TestReconcileReplacesTypedManagerMap(t *testing.T) {
	st := newStack(t)
	fixtures(st.ghs)
	rowanOnLineFour(st.ghs)
	catalog, found := st.ghs.file(registryRepo, registryPath)
	require.True(t, found)
	st.ghs.addFile(registryRepo, registryPath, strings.Replace(catalog, "name: "+rowan+"\n    labels:\n        giantswarm.io/customer: acme\n", "name: "+rowan+"\n    labels:\n        giantswarm.io/customer: giantswarm\n", 1))
	st.ghs.addFile(acmeMCs, installations.CollectionsKustomizationPath(rowan), strings.Replace(collectionsKustomization(platformDexApp), "/stages/stable", "/stages/testing", 1))
	manifest, found := st.ghs.file(acmeMCs, installations.ClusterAppManifestPath(rowan))
	require.True(t, found)
	st.ghs.addFile(acmeMCs, installations.ClusterAppManifestPath(rowan), strings.Replace(manifest, "    global:\n",
		"    global:\n      controlPlane:\n        oidc:\n          issuerUrl: https://dex.rowan.acme.test\n          usernameClaim: email\n          groupsClaim: groups\n", 1))
	connection := st.mcpClient(t, aliceToken)
	const (
		modelManager = "system:serviceaccount:model-manager:model-manager"
		skillManager = "system:serviceaccount:skill-manager:skill-manager"
		modelPrefix  = "tenant-credential-model-"
		managersKey  = "managers"
	)
	onRecord := map[string]any{
		modelManager: []any{modelPrefix},
		skillManager: []any{"tenant-credential-skill-"},
	}
	putOnRecord(t, st, connection, rowan, map[string]any{
		"credentialApi": map[string]any{"enabled": true, managersKey: onRecord},
	})
	definition, found := installations.FindCapability(installations.AgentPlatform)
	require.True(t, found)
	recorded, found := st.ghs.file(acmeConfigs, definition.EnabledMarker(rowan))
	require.True(t, found)
	require.Contains(t, recorded, "credential-api:")
	require.Contains(t, recorded, modelManager)
	for _, scenario := range []struct {
		name    string
		typed   map[string]any
		want    map[string]any
		changed bool
	}{
		{name: "omitted", want: onRecord},
		{name: "clear", typed: map[string]any{managersKey: map[string]any{}}, changed: true},
		{name: "remove one", typed: map[string]any{managersKey: map[string]any{modelManager: []any{modelPrefix}}}, want: map[string]any{modelManager: []any{modelPrefix}}, changed: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			inputs := map[string]any{}
			if scenario.typed != nil {
				inputs["credentialApi"] = scenario.typed
			}
			arguments := map[string]any{tools.ArgInstallation: rowan, tools.ArgInputs: inputs}
			out, message, isError := dryRun(t, connection, tools.ToolReconcileCapability, arguments)
			require.False(t, isError, message)
			planned := findPlan(t, out, rowan)
			require.Empty(t, planned.Refused)
			var patch *plan.File
			for index := range planned.Files {
				if planned.Files[index].Path == definition.EnabledMarker(rowan) {
					patch = &planned.Files[index]
					break
				}
			}
			require.NotNil(t, patch)
			var values struct {
				Components map[string]struct{ Enabled bool } `yaml:"components"`
				API        struct {
					Managers map[string]any `yaml:"managers"`
				} `yaml:"credential-api"`
			}
			require.NoError(t, yaml.Unmarshal([]byte(patch.Content), &values))
			require.True(t, values.Components["credential-api"].Enabled)
			require.Equal(t, scenario.want, values.API.Managers)
			if scenario.changed {
				require.Equal(t, plan.ChangeUpdate, patch.Change)
			} else {
				require.Equal(t, plan.ChangeUnchanged, patch.Change)
			}
		})
	}
}
