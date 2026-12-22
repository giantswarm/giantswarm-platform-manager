package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// TestValkeyUsers renders klaus-gateway's and muster's own Valkey users: each
// denied everything until the meta chart replaces its permissions, its
// password read into the Valkey release and its revision onto the client's
// pods, and its Secret in the platform and Flux namespaces, apart from the
// default user's password. A versions hold on the meta chart or on muster
// changes none of it.
func TestValkeyUsers(t *testing.T) {
	const passwordKey, permissionsKey = "password", "permissions"
	for _, c := range []struct {
		name     string
		versions map[string]any
	}{
		{name: "unheld"},
		{name: "old meta chart", versions: map[string]any{keyChart: "4.207.1"}},
		{name: "old muster", versions: map[string]any{keyComponents: map[string]any{componentMuster: ">=5.78.0 <6.0.0"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			input, supplied := loadInput(t, shapeGiantswarmSlackApp)
			if c.versions != nil {
				input["versions"] = c.versions
			}
			result, err := Render(input, supplied, render.ModeCommit)
			require.NoError(t, err)

			var values map[string]any
			require.NoError(t, yaml.Unmarshal([]byte(treeFile(t, result, "/apps/agent-platform/configmap-values.yaml.patch")), &values))
			users := values[componentValkey].(map[string]any)[componentValkey].(map[string]any)["auth"].(map[string]any)["aclUsers"].(map[string]any)
			components := values[keyComponents].(map[string]any)
			for client, secret := range map[string]string{
				componentKlausGateway: "klaus-gateway-valkey",
				componentMuster:       "muster-valkey-user",
			} {
				require.Equal(t, map[string]any{permissionsKey: managerValkeyPermissions}, users[client])
				require.Contains(t, components[componentValkey].(map[string]any)[keyValuesFromRefs],
					map[string]any{fieldKind: kindSecret, fieldName: secret, keyValuesKey: passwordKey, keyTargetPath: "valkey.auth.aclUsers." + client + ".password"})
				require.Contains(t, components[client].(map[string]any)[keyValuesFromRefs],
					map[string]any{fieldKind: kindSecret, fieldName: secret, keyValuesKey: revisionKey, keyTargetPath: "podAnnotations." + secret + "-revision"})
				for _, file := range []string{"/secrets/" + secret + ".yaml", "/secrets/" + secret + "-flux.yaml"} {
					body := treeFile(t, result, file)
					require.Contains(t, body, "GENERATED(glean-"+secret+"-password)", file)
					require.NotContains(t, body, "glean-muster-valkey-password", file)
				}
			}
		})
	}
}
