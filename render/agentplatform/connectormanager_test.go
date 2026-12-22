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
	require.NotContains(t, values[componentConnectorManager], "credentials")
	result, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)
	require.Contains(t, result.Files[render.Repository(resolved.managementClusters())],
		"management-clusters/"+resolved.Installation.Name+"/extras/agent-platform/secrets/connector-manager-github-broker.yaml")

	input["connectorManager"] = map[string]any{keyEnabled: true}
	resolved, err = Parse(input)
	require.NoError(t, err)
	require.NotContains(t, credentialValues(t, resolved.configmapPatch()), componentConnectorManager)

	input["connectorManager"] = map[string]any{
		keyEnabled: true,
		commitKey:  map[string]any{grantAudienceField: managerProviderAppName},
	}
	input["agentManager"] = map[string]any{}
	_, err = Parse(input)
	require.ErrorContains(t, err, "requires the agent-manager GitHub grant")
}

func TestConnectorManagerChart(t *testing.T) {
	for _, tc := range []struct {
		hold       string
		candidates bool
		refused    string
	}{
		{"", true, ""},
		{"4.208.0-rc.29", true, connectorManagerChartCandidate},
		{"4.208.0-rc.34", true, ""},
		{"4.208.0-rc.35", true, ""},
		{"4.208.0", true, ""},
		{"~4.207.0", true, connectorManagerChartCandidate},
		{"", false, ""},
		{"4.208.0-rc.34", false, connectorManagerChart},
		{"4.208.0", false, ""},
		{"~4.207.0", false, connectorManagerChart},
	} {
		in := &Input{ReleaseCandidates: tc.candidates}
		in.ConnectorManager.Enabled = true
		in.Installation.ChartLine = lineFour
		in.Organizations.Enabled = true
		in.CredentialAPI.Enabled = true
		in.Versions.Chart = tc.hold
		in.Versions.Components = map[string]string{componentConnectorManager: "0.6.0"}
		err := in.checkConnectorManager()
		if tc.refused == "" {
			require.NoError(t, err, "hold %q, candidates %t", tc.hold, tc.candidates)
			continue
		}
		require.ErrorContains(t, err, "requires the meta chart "+tc.refused+" or later", "hold %q, candidates %t", tc.hold, tc.candidates)
	}
}
