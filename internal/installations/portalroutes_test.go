package installations

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
)

func TestPortalRoutesToAgentPlatform(t *testing.T) {
	host := Installation{Name: "aspen", Repositories: Repositories{ManagementClusters: "example/clusters"}}
	const target = "rowan"
	const fallback = "data:\n  values: |\n    backstage:\n      appConfig: |\n        gs:\n          installations:\n            rowan:\n              baseDomain: rowan.example.test\n"
	const fragment = "data:\n  app-config.agent-platform.yaml: |\n"
	const routesDisabled = "    gs:\n      installations:\n        rowan:\n          agentPlatform:\n            muster: {enabled: false}\n            kagent: {enabled: false}\n"
	for _, test := range []struct {
		name        string
		config      string
		extraConfig string
		active      bool
	}{
		{name: "legacy derived routes", config: fallback, active: true},
		{name: "browse only", config: fallback, extraConfig: fragment + routesDisabled},
		{
			name:        "explicit Muster override survives browse only",
			config:      fallback + "        muster:\n          installations:\n            - name: rowan\n              url: https://muster.rowan.example.test/mcp\n",
			extraConfig: fragment + routesDisabled,
			active:      true,
		},
		{
			name:        "empty generated Muster list replaces the manual list",
			config:      fallback + "        muster:\n          installations:\n            - name: rowan\n              url: https://muster.rowan.example.test/mcp\n",
			extraConfig: fragment + routesDisabled + "    muster:\n      installations: []\n",
		},
		{
			name:        "explicit kagent membership survives browse only",
			config:      fallback + "        agentPlatform:\n          kagent:\n            installations:\n              rowan: {}\n",
			extraConfig: fragment + routesDisabled + "    agentPlatform:\n      kagent:\n        installations:\n          aspen: {}\n",
			active:      true,
		},
		{
			name:        "explicit kagent membership excludes a derived route",
			config:      fallback,
			extraConfig: fragment + "    gs:\n      installations:\n        rowan:\n          agentPlatform:\n            muster: {enabled: false}\n            kagent: {enabled: true}\n    agentPlatform:\n      kagent:\n        installations:\n          aspen: {}\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			active, err := PortalRoutesToAgentPlatform(t.Context(), host, target, func(_ context.Context, repo, path string) (string, error) {
				require.Equal(t, host.Repositories.ManagementClusters, repo)
				switch path {
				case PortalConfigPath(host.Name):
					return test.config, nil
				case "management-clusters/" + host.Name + "/extras/backstage/agent-platform/app-config.yaml":
					if test.extraConfig != "" {
						return test.extraConfig, nil
					}
					return "", gh.ErrNotFound
				default:
					t.Fatalf("unexpected app-config path %q", path)
					return "", gh.ErrNotFound
				}
			})
			require.NoError(t, err)
			require.Equal(t, test.active, active)
		})
	}
	unreadable := errors.New("forbidden")
	_, err := PortalRoutesToAgentPlatform(t.Context(), host, target, func(context.Context, string, string) (string, error) {
		return "", unreadable
	})
	require.ErrorIs(t, err, unreadable)
}
