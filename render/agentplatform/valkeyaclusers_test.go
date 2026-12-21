package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const testValkeyACLUserChart = "4.209.0"

// TestValkeyACLUsers renders the clients' own Valkey users from
// ValkeyACLUserChart on: each user declared with its passwordKey and no
// permissions, credential-api's without a passwordKey, each password under
// its key in valkeySecret with the value the client's own Secret carried, and
// none of the legacy Secrets or valuesFromRefs. A versions.chart hold below
// ValkeyACLUserChart renders the legacy wiring. Not parallel: it sets
// ValkeyACLUserChart.
func TestValkeyACLUsers(t *testing.T) {
	for _, c := range []struct {
		name  string
		shape string
		hold  string
		want  bool
	}{
		{name: "gate unset", shape: shapeGiantswarmSlackApp, want: false},
		{name: "unheld", shape: shapeGiantswarmSlackApp, want: true},
		{name: "credential-api", shape: shapeCredentialAPI, want: true},
		{name: "hold on the release", shape: shapeGiantswarmSlackApp, hold: testValkeyACLUserChart, want: true},
		{name: "hold below it", shape: shapeGiantswarmSlackApp, hold: "4.208.0", want: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			chart := testValkeyACLUserChart
			if c.name == "gate unset" {
				chart = ""
			}
			withValkeyACLUserChart(t, chart)

			input, supplied := loadInput(t, c.shape)
			if c.hold != "" {
				input["versions"] = map[string]any{keyChart: c.hold}
			}
			result, err := Render(input, supplied, render.ModeCommit)
			require.NoError(t, err)
			platform, err := Parse(input)
			require.NoError(t, err)

			var values map[string]any
			require.NoError(t, yaml.Unmarshal([]byte(treeFile(t, result, "/apps/agent-platform/configmap-values.yaml.patch")), &values))
			users := values[componentValkey].(map[string]any)[componentValkey].(map[string]any)["auth"].(map[string]any)["aclUsers"].(map[string]any)
			valkeyRefs := values[keyComponents].(map[string]any)[componentValkey].(map[string]any)[keyValuesFromRefs]
			credentials := treeFile(t, result, "/secrets/"+valkeySecret+".yaml")
			kustomization := treeFile(t, result, "/secrets/kustomization.yaml")

			clients := platform.valkeyACLUsers()
			require.Contains(t, clients, componentMuster)
			if !c.want {
				require.NotContains(t, users, componentMuster)
				require.NotContains(t, credentials, valkeyACLUserPasswordKey(componentMuster))
				return
			}
			for _, client := range clients {
				require.Equal(t, map[string]any{"passwordKey": valkeyACLUserPasswordKey(client)}, users[client], client)
				require.Contains(t, credentials, valkeyACLUserPasswordKey(client)+": GENERATED(", client)
				require.NotContains(t, kustomization, legacyValkeyACLUserSecret(client)+".yaml", client)
			}
			require.Contains(t, credentials, "GENERATED("+platform.generatedName("muster-valkey-user-password")+")")
			require.Contains(t, credentials, "GENERATED("+platform.generatedName("muster-valkey-password")+")")
			var passwordRefs []map[string]any
			for _, ref := range toRefs(valkeyRefs) {
				if ref[fieldName] != musterRevisionSecret {
					passwordRefs = append(passwordRefs, ref)
				}
			}
			for _, ref := range passwordRefs {
				require.Equal(t, credentialAPIValkeySecret, ref[fieldName], "only credential-api's password is read into the Valkey release")
			}
			if platform.credentialAPI() {
				require.Equal(t, map[string]any{}, users[credentialAPIValkeyUser])
				require.NotEmpty(t, passwordRefs)
			} else {
				require.NotContains(t, users, credentialAPIValkeyUser)
			}
		})
	}
}

func toRefs(v any) []map[string]any {
	list, _ := v.([]any)
	refs := make([]map[string]any, 0, len(list))
	for _, item := range list {
		refs = append(refs, item.(map[string]any))
	}
	return refs
}

// withValkeyACLUserChart sets ValkeyACLUserChart for the test; "" renders the
// legacy wiring (legacyvalkey.go). A test that calls it is not parallel.
func withValkeyACLUserChart(t *testing.T, chart string) {
	t.Helper()
	gate := ValkeyACLUserChart
	ValkeyACLUserChart = chart
	t.Cleanup(func() { ValkeyACLUserChart = gate })
}
