package agentplatform

import (
	"testing"

	"filippo.io/age"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

func TestConnectorManagerCommit(t *testing.T) {
	const commitKey = "commit"
	input, secrets := managerGrantInput(t, 0, true)
	input["organizations"] = map[string]any{keyEnabled: true, commitKey: map[string]any{keyEnabled: true}}
	identity, err := age.GenerateX25519Identity() //nolint:staticcheck // credential-api uses X25519 recipients.
	require.NoError(t, err)
	input[keyCredentialAPI] = map[string]any{
		keyEnabled: true,
		commitKey:  map[string]any{"recipients": []string{identity.Recipient().String()}},
	}
	input["connectorManager"] = map[string]any{
		keyEnabled: true,
		commitKey:  map[string]any{grantAudienceField: managerProviderAppName},
	}
	input["versions"].(map[string]any)[keyComponents].(map[string]any)[componentConnectorManager] = "0.6.0"

	resolved, err := Parse(input)
	require.NoError(t, err)
	require.Contains(t, resolved.helmReleases(), componentConnectorManager)
	broker := credentialValues(t, resolved.brokerValues())
	require.Equal(t, []any{managerProviderAppName}, broker["clientAudiences"].(map[string]any)[componentConnectorManager])
	require.Equal(t, map[string]any{"clientCredentialsSecretRef": map[string]any{fieldName: connectorManagerBrokerSecret}},
		broker["brokerClients"].(map[string]any)[componentConnectorManager])
	require.NotContains(t, broker["targets"], componentConnectorManager)
	values := credentialValues(t, resolved.configmapPatch())
	require.Equal(t, "flux-giantswarm", values[componentConnectorManager].(map[string]any)["namespaces"].(map[string]any)["flux"])
	require.Equal(t, "http://credential-api.agent-platform-credential-api.svc:8080",
		values[componentConnectorManager].(map[string]any)["credentials"].(map[string]any)["apiURL"])
	result, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)
	require.Contains(t, result.Files[render.Repository(resolved.managementClusters())],
		"management-clusters/"+resolved.Installation.Name+"/extras/agent-platform/secrets/connector-manager-github-broker.yaml")

	input["agentManager"] = map[string]any{}
	_, err = Parse(input)
	require.ErrorContains(t, err, "requires the agent-manager GitHub grant")
}
