package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const testMusterValkeyUserChart = "4.209.0"

// TestMusterValkeyUser renders muster's own Valkey user: the user with the
// placeholder permissions the meta chart replaces, its password read into the
// Valkey release and its revision onto muster's pods, and its Secret in the
// platform and Flux namespaces, apart from the default user's password. An
// unset MusterValkeyUserChart, a versions.chart hold below it or a muster
// hold below musterValkeyUserFloor renders none of it. Not parallel: it sets
// MusterValkeyUserChart.
func TestMusterValkeyUser(t *testing.T) {
	const (
		secret         = "muster-valkey-user" // #nosec G101 -- a Secret name, not a value
		permissionsKey = "permissions"
		passwordKey    = "password"
	)
	for _, c := range []struct {
		name   string
		gate   string
		hold   string
		muster string
		want   bool
	}{
		{name: "gate unset", want: false},
		{name: "unheld", gate: testMusterValkeyUserChart, want: true},
		{name: "hold on the release", gate: testMusterValkeyUserChart, hold: testMusterValkeyUserChart, want: true},
		{name: "hold below it", gate: testMusterValkeyUserChart, hold: "4.208.0", want: false},
		{name: "muster on the floor", gate: testMusterValkeyUserChart, muster: ">=" + musterValkeyUserFloor + " <6.0.0", want: true},
		{name: "muster below the floor", gate: testMusterValkeyUserChart, muster: ">=5.78.0 <6.0.0", want: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			gate := MusterValkeyUserChart
			MusterValkeyUserChart = c.gate
			t.Cleanup(func() { MusterValkeyUserChart = gate })

			input, supplied := loadInput(t, shapeGiantswarmSlackApp)
			versions := map[string]any{}
			if c.hold != "" {
				versions[keyChart] = c.hold
			}
			if c.muster != "" {
				versions["components"] = map[string]any{componentMuster: c.muster}
			}
			if len(versions) > 0 {
				input["versions"] = versions
			}
			result, err := Render(input, supplied, render.ModeCommit)
			require.NoError(t, err)

			var values map[string]any
			require.NoError(t, yaml.Unmarshal([]byte(treeFile(t, result, "/apps/agent-platform/configmap-values.yaml.patch")), &values))
			users := values[componentValkey].(map[string]any)[componentValkey].(map[string]any)["auth"].(map[string]any)["aclUsers"].(map[string]any)
			components := values[keyComponents].(map[string]any)
			passwordRef := map[string]any{fieldKind: kindSecret, fieldName: secret, keyValuesKey: passwordKey, keyTargetPath: "valkey.auth.aclUsers.muster.password"}
			revisionRef := map[string]any{fieldKind: kindSecret, fieldName: secret, keyValuesKey: revisionKey, keyTargetPath: "podAnnotations.muster-valkey-user-revision"}
			if !c.want {
				require.NotContains(t, users, componentMuster)
				require.NotContains(t, components[componentValkey].(map[string]any)[keyValuesFromRefs], passwordRef)
				require.NotContains(t, components[componentMuster].(map[string]any)[keyValuesFromRefs], revisionRef)
				require.NotContains(t, treeFile(t, result, "/secrets/kustomization.yaml"), secret)
				return
			}
			require.Equal(t, map[string]any{permissionsKey: managerValkeyPermissions}, users[componentMuster])
			require.Contains(t, components[componentValkey].(map[string]any)[keyValuesFromRefs], passwordRef)
			require.Contains(t, components[componentMuster].(map[string]any)[keyValuesFromRefs], revisionRef)
			for _, file := range []string{"/secrets/" + secret + ".yaml", "/secrets/" + secret + "-flux.yaml"} {
				body := treeFile(t, result, file)
				require.Contains(t, body, "GENERATED(glean-muster-valkey-user-password)", file)
				require.NotContains(t, body, "glean-muster-valkey-password", file)
			}
		})
	}
}
