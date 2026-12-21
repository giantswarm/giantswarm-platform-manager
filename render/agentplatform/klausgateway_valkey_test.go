package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// TestKlausGatewayValkeyUser renders klaus-gateway's own Valkey user where
// the gateway runs: the user with the placeholder permissions the meta chart
// replaces, its password read into the Valkey release and its revision onto
// the gateway's pods, and its Secret in the platform and Flux namespaces. A
// versions.chart hold below legacyKlausGatewayValkeyUserChart renders none of it.
func TestKlausGatewayValkeyUser(t *testing.T) {
	withValkeyACLUserChart(t, "")
	const (
		secret         = "klaus-gateway-valkey"
		permissionsKey = "permissions"
		passwordKey    = "password"
	)
	for _, c := range []struct {
		name string
		hold string
		want bool
	}{
		{name: "unheld", want: true},
		{name: "hold on the release", hold: legacyKlausGatewayValkeyUserChart, want: true},
		{name: "hold below it", hold: "4.208.0-rc.13", want: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			input, supplied := loadInput(t, shapeGiantswarmSlackApp)
			if c.hold != "" {
				input["versions"] = map[string]any{keyChart: c.hold}
			}
			result, err := Render(input, supplied, render.ModeCommit)
			require.NoError(t, err)

			var values map[string]any
			require.NoError(t, yaml.Unmarshal([]byte(treeFile(t, result, "/apps/agent-platform/configmap-values.yaml.patch")), &values))
			users := values[componentValkey].(map[string]any)[componentValkey].(map[string]any)["auth"].(map[string]any)["aclUsers"].(map[string]any)
			components := values[keyComponents].(map[string]any)
			passwordRef := map[string]any{fieldKind: kindSecret, fieldName: secret, keyValuesKey: passwordKey, keyTargetPath: "valkey.auth.aclUsers.klaus-gateway.password"}
			revisionRef := map[string]any{fieldKind: kindSecret, fieldName: secret, keyValuesKey: revisionKey, keyTargetPath: "podAnnotations.klaus-gateway-valkey-revision"}
			if !c.want {
				require.NotContains(t, users, componentKlausGateway)
				require.NotContains(t, components[componentValkey].(map[string]any)[keyValuesFromRefs], passwordRef)
				require.NotContains(t, components[componentKlausGateway].(map[string]any)[keyValuesFromRefs], revisionRef)
				require.NotContains(t, treeFile(t, result, "/secrets/kustomization.yaml"), secret)
				return
			}
			require.Equal(t, map[string]any{permissionsKey: legacyValkeyACLUserPermissions}, users[componentKlausGateway])
			require.Contains(t, components[componentValkey].(map[string]any)[keyValuesFromRefs], passwordRef)
			require.Contains(t, components[componentKlausGateway].(map[string]any)[keyValuesFromRefs], revisionRef)
			for _, file := range []string{"/secrets/" + secret + ".yaml", "/secrets/" + secret + "-flux.yaml"} {
				require.NotEmpty(t, treeFile(t, result, file), file)
			}
		})
	}
}
