package agentplatform

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const (
	// privateHostsHold holds muster at the first release that takes an
	// entry of outbound.privateHosts for some namespaces only.
	privateHostsHold = ">=5.75.0-rc.1 <6.0.0-0"
	pagerdutyHost    = "pagerduty.tools.svc.cluster.local"
	jiraHost         = "jira.tools.svc.cluster.local"
)

// musterHold is a versions block that holds muster at the range r.
func musterHold(r string) map[string]any {
	return map[string]any{keyComponents: map[string]any{componentMuster: r}}
}

// The private hosts of public-agents render under muster's outbound guard
// each as an entry for public-agents alone, in the input's order: none is
// a plain hostname, which would hold for every namespace muster guards.
func TestPrivateHosts(t *testing.T) {
	input, secrets := loadInput(t, shapeChangeOver)
	input["platformPublicNamespace"] = map[string]any{"changeOver": true, "privateHosts": []any{pagerdutyHost, jiraHost}}
	input["versions"] = musterHold(privateHostsHold)
	result, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)
	muster := configmapPatch(t, result, "garnet")["muster"].(map[string]any)["muster"].(map[string]any)
	require.Equal(t, map[string]any{"privateHosts": []any{
		map[string]any{"host": pagerdutyHost, "namespaces": []any{"public-agents"}},
		map[string]any{"host": jiraHost, "namespaces": []any{"public-agents"}},
	}}, muster["outbound"])
}

// The private hosts are refused where public-agents does not exist (the
// organizations off) and where the installation does not hold muster at
// 5.75.0-rc.1 or later — no hold, since no meta chart's own muster range
// starts there yet, or a hold below — each naming the input and the way out.
// Each case keeps the other two conditions met.
func TestPrivateHostsRefusals(t *testing.T) {
	hosts := []any{pagerdutyHost}
	for _, c := range []struct {
		name   string
		change func(input map[string]any)
		names  string
	}{
		{"the organizations off", func(input map[string]any) {
			delete(input, keyOrganizations)
			input["platformPublicNamespace"] = map[string]any{"privateHosts": hosts}
			input["versions"] = musterHold(privateHostsHold)
		}, "turn the organizations on first (" + keyOrganizations + "." + keyEnabled + ": true), or type " + inputPrivateHosts + " empty"},
		{"no muster hold", func(input map[string]any) {
			input["platformPublicNamespace"].(map[string]any)["privateHosts"] = hosts
		}, "versions.components.muster holds none"},
		{"a muster hold below the release", func(input map[string]any) {
			input["platformPublicNamespace"].(map[string]any)["privateHosts"] = hosts
			input["versions"] = musterHold(">=5.74.0 <6.0.0-0")
		}, "holds it at >=5.74.0 <6.0.0-0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			input, secrets := loadInput(t, shapeChangeOver)
			c.change(input)
			_, err := Render(input, secrets, render.ModeCommit)
			if !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), inputPrivateHosts) || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("got %v, want ErrInput naming %s and %q", err, inputPrivateHosts, c.names)
			}
		})
	}
}

// A registered server outside muster's namespace is probed there and named in
// the Hive's blocks as muster keys it, <namespace>/<name>, its toolPrefix
// <namespace>_<prefix> (the server's prefix, else its name) always written,
// as muster names its tools; a server that names muster's namespace is probed
// and named as one that names none.
func TestRegisteredServerOutsideMuster(t *testing.T) {
	const board = "otter-mcp-pro"
	for _, tc := range []struct {
		name      string
		change    func(server map[string]any)
		namespace string
		muster    string
	}{
		{"muster's namespace named", func(server map[string]any) { server["namespace"] = "agent-platform" },
			"agent-platform", "server: otter-mcp-pro\n        toolPrefix: pro"},
		{"public-agents with its own prefix", func(server map[string]any) { server["namespace"] = "public-agents" },
			"public-agents", "server: public-agents/otter-mcp-pro\n        toolPrefix: public-agents_pro"},
		{"public-agents without a prefix", func(server map[string]any) {
			server["namespace"] = "public-agents"
			delete(server, "toolPrefix")
		}, "public-agents", "server: public-agents/otter-mcp-pro\n        toolPrefix: public-agents_otter-mcp-pro"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, secrets := loadInput(t, shapePortalHive)
			server := input["installation"].(map[string]any)["mcpServers"].([]any)[1].(map[string]any)
			require.Equal(t, board, server["name"])
			tc.change(server)
			result, err := Render(input, secrets, render.ModeCommit)
			require.NoError(t, err)
			namespaces := []string{}
			for _, p := range result.Probes {
				if p.ID == registeredServersDimension && p.Name == board {
					namespaces = append(namespaces, p.Namespace)
				}
			}
			require.Equal(t, []string{tc.namespace}, namespaces)
			require.Contains(t, string(result.Tree()[hiveFragment]), tc.muster)
		})
	}
}
