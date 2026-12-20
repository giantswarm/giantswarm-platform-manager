package agentplatform

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The portal reads GitHub through this installation's muster only where the
// muster holds the person's GitHub grant and the installation is neither the
// hub nor a broker for targets, and the portal is its own: then the broker,
// the installation's Dex among muster's trusted issuers, the Component's gs
// block and its broker Secret render; in every other case none of them does. The
// broker client's secret is one generated name in muster's Secret and the
// Component's, so the commit draws it once for both.
func TestPortalGitHubThroughOwnMuster(t *testing.T) {
	const (
		patchPath = "giantswarm/riverbend-configs/installations/otter/apps/agent-platform/configmap-values.yaml.patch"
		component = "giantswarm/riverbend-management-clusters/management-clusters/otter/extras/backstage/agent-platform/"
		muster    = "giantswarm/riverbend-management-clusters/management-clusters/otter/extras/agent-platform/secrets/muster-broker-clients.yaml"
		// server is the shape's GitHub server's name.
		server = "github"
	)
	for _, tc := range []struct {
		name   string
		change func(inst map[string]any)
		want   bool
	}{
		{"the grant on a portal's installation", func(map[string]any) {}, true},
		{"no grant server", func(inst map[string]any) {
			inst["mcpServers"] = []any{map[string]any{"name": server, "url": "https://api.githubcopilot.com/mcp/", "auth": keyOAuth}}
		}, false},
		{"no hosted portal", func(inst map[string]any) { inst["portals"] = inst["portals"].([]any)[1:] }, false},
		{"a sibling's portal", func(inst map[string]any) {
			inst["portals"].([]any)[0].(map[string]any)["installation"] = "badger"
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, secrets := loadInput(t, shapePortalGitHubGrant)
			tc.change(input["installation"].(map[string]any))
			result, err := Render(input, secrets, render.ModeCommit)
			if err != nil {
				t.Fatal(err)
			}
			tree := result.Tree()
			patch := string(tree[patchPath])
			got := map[string]bool{
				"broker":           strings.Contains(patch, "tokenExchangeBroker"),
				"trusted issuer":   strings.Contains(patch, "trustedIssuers:\n          - issuer: https://dex.otter.riverbend.example\n"),
				"grant target":     strings.Contains(patch, "grantIssuer: "+githubGrantIssuer),
				"gs block":         strings.Contains(string(tree[component+"app-config.yaml"]), "brokerAudience: github"),
				"component secret": tree[component+portalBrokerFile] != nil,
				"muster secret":    tree[muster] != nil,
			}
			for what, rendered := range got {
				if rendered != tc.want {
					t.Errorf("%s rendered %v, want %v", what, rendered, tc.want)
				}
			}
			if tc.want {
				name := "GENERATED(otter-" + brokerClientSecret
				if !strings.Contains(string(tree[muster]), name+")") || !strings.Contains(string(tree[component+portalBrokerFile]), name+".base64)") {
					t.Errorf("the broker client's secret is not one value in both Secrets:\n%s\n%s", tree[muster], tree[component+portalBrokerFile])
				}
			}
		})
	}
}

func TestPortalGitHubProviderApp(t *testing.T) {
	for _, name := range []string{"github", "personal-github"} {
		input, secrets := loadInput(t, shapePortalGitHubGrant)
		input["installation"].(map[string]any)["githubProvider"] = map[string]any{fieldName: name, "appId": "123"}
		result, err := Render(input, secrets, render.ModeCommit)
		if err != nil {
			t.Fatal(err)
		}
		require.Contains(t, treeFile(t, result, "/apps/agent-platform/configmap-values.yaml.patch"), "github:\n              grantIssuer: https://github.com/apps/123\n")
		var config, fragment map[string]any
		require.NoError(t, yaml.Unmarshal([]byte(treeFile(t, result, "/app-config.yaml")), &config))
		require.NoError(t, yaml.Unmarshal([]byte(str(get(config, "data", portalAppConfigFile))), &fragment))
		require.Equal(t, map[string]any{"installation": "otter", "app": name}, get(fragment, "gs", "github", "muster"))
	}
}
