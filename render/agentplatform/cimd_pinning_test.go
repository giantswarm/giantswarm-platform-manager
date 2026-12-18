package agentplatform

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const privateRedirectPermission = "allowPrivateIPRedirectURIs: true"

func TestPrivateClientPinsRequireCompatibleMuster(t *testing.T) {
	for _, testCase := range []struct {
		version    string
		compatible bool
	}{{"5.63.24", false}, {"5.64.0", true}} {
		t.Run(testCase.version, func(t *testing.T) {
			input, _ := loadInput(t, shapeGiantswarmSlackApp)
			input["versions"] = map[string]any{"components": map[string]any{"muster": testCase.version}}
			_, err := Parse(input)
			if testCase.compatible {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "versions.components.muster")
			}
		})
	}
}

func TestPrivateClientPinsPreserveAddressPermissions(t *testing.T) {
	input, secrets := loadInput(t, shapeGiantswarmSlackApp)
	result, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)
	var platform, kubernetes string
	for path, content := range result.Tree() {
		if strings.HasSuffix(path, "apps/agent-platform/configmap-values.yaml.patch") {
			platform = string(content)
		}
		if strings.HasSuffix(path, "extras/mcp-kubernetes/user-values.yaml") {
			kubernetes = string(content)
		}
	}
	for _, setting := range []string{"preRegisteredClientMetadata:", privateRedirectPermission, "allowPrivateIPClientMetadataHosts:"} {
		require.Contains(t, platform, setting)
	}
	require.NotContains(t, platform, "allowPrivateIPOIDC")
	for _, setting := range []string{"preRegisteredClientMetadata:", "allowPrivateIPs: true", privateRedirectPermission} {
		require.Contains(t, kubernetes, setting)
	}
	require.NotContains(t, platform+kubernetes, "restrictClientMetadata: true")
	require.NotContains(t, platform+kubernetes, "allowPrivateIPRedirectURIHosts:")
	require.NotContains(t, kubernetes, "privateIPHosts:")
}

func TestSkillManagerPrivateClientMetadataRespectsChartHolds(t *testing.T) {
	tests := []struct {
		name         string
		chart        string
		skillManager string
		public       bool
		wantMetadata bool
	}{
		{name: "current", wantMetadata: true},
		{name: "first supported platform release", chart: "4.205.0", wantMetadata: true},
		{name: "held platform chart", chart: "4.188.0-rc.2"},
		{name: "held skill-manager chart", chart: "4.206.0", skillManager: "~0.5.0"},
		{name: "held skill-manager prerelease", chart: "4.206.0", skillManager: "0.6.0-rc.1"},
		{name: "public", public: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input, _ := loadInput(t, shapeGiantswarmSlackApp)
			platform, err := Parse(input)
			require.NoError(t, err)
			platform.Versions.Chart = test.chart
			platform.Versions.Components = map[string]string{componentSkillManager: test.skillManager}
			platform.Installation.Private = !test.public
			values := platform.skillManagerOAuthValues()
			if !test.wantMetadata {
				require.Empty(t, values)
				return
			}
			body := string(render.MustYAML(values))
			require.Contains(t, body, "client_id: https://muster.glean.example.io/.well-known/oauth-client.json")
			require.Contains(t, body, "- https://muster.glean.example.io/oauth/proxy/callback")
			require.Contains(t, body, "name: OAUTH_ALLOW_PRIVATE_IP_REDIRECT_URI_HOSTS\n    value: muster.glean.example.io")
			require.NotContains(t, body, "allowPrivateIPs:")
		})
	}
}
