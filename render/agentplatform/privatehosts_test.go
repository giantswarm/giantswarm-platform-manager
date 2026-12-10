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
	privateHostsHold   = ">=5.75.0-rc.1 <6.0.0-0"
	pagerdutyHost      = "pagerduty.tools.svc.cluster.local"
	jiraHost           = "jira.tools.svc.cluster.local"
	keyPublicNamespace = "platformPublicNamespace"
	keyPrivateHosts    = "privateHosts"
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
	input[keyPublicNamespace].(map[string]any)[keyPrivateHosts] = []any{pagerdutyHost, jiraHost}
	input["versions"] = musterHold(privateHostsHold)
	require.Contains(t, renderedPatch(t, input, secrets), "    outbound:\n      privateHosts:\n"+
		"        - host: pagerduty.tools.svc.cluster.local\n          namespaces:\n            - public-agents\n"+
		"        - host: jira.tools.svc.cluster.local\n          namespaces:\n            - public-agents\n")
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
			input[keyPublicNamespace] = map[string]any{keyPrivateHosts: hosts}
			input["versions"] = musterHold(privateHostsHold)
		}, "turn the organizations on first (" + keyOrganizations + "." + keyEnabled + ": true), or type " + inputPrivateHosts + " empty"},
		{"no muster hold", func(input map[string]any) {
			input[keyPublicNamespace].(map[string]any)[keyPrivateHosts] = hosts
		}, "versions.components.muster holds none"},
		{"a muster hold below the release", func(input map[string]any) {
			input[keyPublicNamespace].(map[string]any)[keyPrivateHosts] = hosts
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
// the portal's muster blocks as muster keys it, <namespace>/<name>, its
// toolPrefix <namespace>_<prefix> (the server's prefix, else its name) always
// written, as muster names its tools: the board server in the roadmap block,
// the grant server in the plans block and in gs.github, which the portal
// signs a person in to and out of. A server that names muster's namespace is
// probed and named as one that names none.
func TestRegisteredServerOutsideMuster(t *testing.T) {
	const keyNamespace = "namespace"
	for _, tc := range []struct {
		name      string
		server    int // the index in installation.mcpServers: 0 the grant server, 1 the board server
		change    func(server map[string]any)
		namespace string
		muster    []string
	}{
		{"the board server names muster's namespace", 1, func(server map[string]any) { server[keyNamespace] = platformNamespace },
			platformNamespace, []string{"      muster:\n        installation: otter\n        server: otter-mcp-pro\n        toolPrefix: pro\n"}},
		{"the board server in public-agents with its own prefix", 1, func(server map[string]any) { server[keyNamespace] = publicAgentsNamespace },
			publicAgentsNamespace, []string{"      muster:\n        installation: otter\n        server: public-agents/otter-mcp-pro\n        toolPrefix: public-agents_pro\n"}},
		{"the board server in public-agents without a prefix", 1, func(server map[string]any) {
			server[keyNamespace] = publicAgentsNamespace
			delete(server, "toolPrefix")
		}, publicAgentsNamespace, []string{"      muster:\n        installation: otter\n        server: public-agents/otter-mcp-pro\n        toolPrefix: public-agents_otter-mcp-pro\n"}},
		{"the grant server names muster's namespace", 0, func(server map[string]any) { server[keyNamespace] = platformNamespace },
			platformNamespace, []string{
				"brokerAudience: github\n        muster:\n          installation: otter\n          server: github\n    plans:\n",
				"repository: riverbend/team-magazine\n      muster:\n        installation: otter\n        server: github\n    roadmap:\n",
			}},
		{"the grant server in public-agents", 0, func(server map[string]any) { server[keyNamespace] = publicAgentsNamespace },
			publicAgentsNamespace, []string{
				"brokerAudience: github\n        muster:\n          installation: otter\n          server: public-agents/github\n          toolPrefix: public-agents_github\n",
				"repository: riverbend/team-magazine\n      muster:\n        installation: otter\n        server: public-agents/github\n        toolPrefix: public-agents_github\n",
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, secrets := loadInput(t, shapePortalHive)
			server := input["installation"].(map[string]any)["mcpServers"].([]any)[tc.server].(map[string]any)
			tc.change(server)
			result, err := Render(input, secrets, render.ModeCommit)
			require.NoError(t, err)
			namespaces := []string{}
			for _, p := range result.Probes {
				if p.ID == registeredServersDimension && p.Name == server["name"] {
					namespaces = append(namespaces, p.Namespace)
				}
			}
			require.Equal(t, []string{tc.namespace}, namespaces)
			fragment := string(result.Tree()[hiveFragment])
			for _, want := range tc.muster {
				require.Contains(t, fragment, want)
			}
		})
	}
}
