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
// toolPrefix (the server's prefix, else its name) always written as muster
// names its tools: the board server in the roadmap block, the grant server in
// the plans block and in gs.github, which the portal signs a person in to and
// out of. A server of public-agents gets the plain prefix where muster
// exposes that namespace's servers without the segment, as the meta chart
// derives muster.platformNamespaces: the organizations on, a meta chart from
// 4.202.0-rc.3 on, and a muster hold, if any, at 5.78.0 (its release
// candidates included) or 6.0.0-rc.76 or later. Elsewhere, and for any
// other namespace, the prefix is <namespace>_<prefix>. A server that names
// muster's namespace is probed and named as one that names none.
func TestRegisteredServerOutsideMuster(t *testing.T) {
	const keyNamespace = "namespace"
	inPublicAgents := func(server map[string]any) { server[keyNamespace] = publicAgentsNamespace }
	// organizationsOn puts the installation on the 4 chart line (its cluster
	// serving pod certificates, which the line needs) with the organizations
	// on, and holds the meta chart and muster where given.
	organizationsOn := func(chart, muster string) func(input map[string]any) {
		return func(input map[string]any) {
			installation := input["installation"].(map[string]any)
			installation["chartLine"] = lineFour
			installation["podCertificateRequest"] = true
			input[keyOrganizations] = map[string]any{keyEnabled: true}
			versions := map[string]any{}
			if chart != "" {
				versions["chart"] = chart
			}
			if muster != "" {
				versions[keyComponents] = map[string]any{componentMuster: muster}
			}
			input[keyVersions] = versions
		}
	}
	board := func(prefix string) []string {
		return []string{"      muster:\n        installation: otter\n        server: public-agents/otter-mcp-pro\n        toolPrefix: " + prefix + "\n"}
	}
	for _, tc := range []struct {
		name      string
		setup     func(input map[string]any) // nil: the shape as it is, the 3 line with the organizations off
		server    int                        // the index in installation.mcpServers: 0 the grant server, 1 the board server
		change    func(server map[string]any)
		namespace string
		muster    []string
	}{
		{"the board server names muster's namespace", nil, 1, func(server map[string]any) { server[keyNamespace] = platformNamespace },
			platformNamespace, []string{"      muster:\n        installation: otter\n        server: otter-mcp-pro\n        toolPrefix: pro\n"}},
		{"the board server in public-agents with its own prefix", nil, 1, inPublicAgents,
			publicAgentsNamespace, board("public-agents_pro")},
		{"the board server in public-agents without a prefix", nil, 1, func(server map[string]any) {
			server[keyNamespace] = publicAgentsNamespace
			delete(server, "toolPrefix")
		}, publicAgentsNamespace, board("public-agents_otter-mcp-pro")},
		{"the grant server names muster's namespace", nil, 0, func(server map[string]any) { server[keyNamespace] = platformNamespace },
			platformNamespace, []string{
				"brokerAudience: github\n        muster:\n          installation: otter\n          server: github\n    plans:\n",
				"repository: riverbend/team-magazine\n      muster:\n        installation: otter\n        server: github\n    roadmap:\n",
			}},
		{"the grant server in public-agents", nil, 0, inPublicAgents,
			publicAgentsNamespace, []string{
				"brokerAudience: github\n        muster:\n          installation: otter\n          server: public-agents/github\n          toolPrefix: public-agents_github\n",
				"repository: riverbend/team-magazine\n      muster:\n        installation: otter\n        server: public-agents/github\n        toolPrefix: public-agents_github\n",
			}},
		{"the grant server in public-agents with the organizations on and no hold", organizationsOn("", ""), 0, inPublicAgents,
			publicAgentsNamespace, []string{
				"brokerAudience: github\n        muster:\n          installation: otter\n          server: public-agents/github\n          toolPrefix: github\n",
				"repository: riverbend/team-magazine\n      muster:\n        installation: otter\n        server: public-agents/github\n        toolPrefix: github\n",
			}},
		{"the board server in public-agents with a meta chart before platformNamespaces", organizationsOn("4.202.0-rc.2", ""), 1, inPublicAgents,
			publicAgentsNamespace, board("public-agents_pro")},
		{"the board server in public-agents with muster held at 5.78.0 and a meta chart before platformNamespaces", organizationsOn("4.202.0-rc.2", ">=5.78.0 <6.0.0"), 1, inPublicAgents,
			publicAgentsNamespace, board("public-agents_pro")},
		{"the board server in public-agents with muster held at 5.78.0", organizationsOn("", ">=5.78.0 <6.0.0"), 1, inPublicAgents,
			publicAgentsNamespace, board("pro")},
		// The chart reads no floor with build metadata, so the next term's
		// 5.77.0 is the floor.
		{"the board server in public-agents with muster held at 5.78.0+build.1 >=5.77.0", organizationsOn("", ">=5.78.0+build.1 >=5.77.0 <6.0.0"), 1, inPublicAgents,
			publicAgentsNamespace, board("public-agents_pro")},
		{"the board server in public-agents with muster held at 5.78.0 or 6.0.0-rc.76", organizationsOn("", ">=5.78.0 <6.0.0 || >=6.0.0-rc.76 <7.0.0-0"), 1, inPublicAgents,
			publicAgentsNamespace, board("pro")},
		{"the board server in public-agents with muster held at 5.77.0 or 6.0.0-rc.76", organizationsOn("", ">=5.77.0 <6.0.0 || >=6.0.0-rc.76 <7.0.0-0"), 1, inPublicAgents,
			publicAgentsNamespace, board("public-agents_pro")},
		{"the board server in public-agents with muster held at 6.0.0 on stable releases", organizationsOn("", ">=6.0.0 <7.0.0"), 1, inPublicAgents,
			publicAgentsNamespace, board("pro")},
		{"the board server in public-agents with muster held at 5.78.0-rc.1", organizationsOn("", ">=5.78.0-rc.1 <6.0.0-0"), 1, inPublicAgents,
			publicAgentsNamespace, board("pro")},
		{"the board server in public-agents with muster held below 5.78.0", organizationsOn("", ">=5.77.0 <6.0.0"), 1, inPublicAgents,
			publicAgentsNamespace, board("public-agents_pro")},
		{"the board server in public-agents with muster held at 6.0.0-rc.76", organizationsOn("", ">=6.0.0-rc.76 <7.0.0-0"), 1, inPublicAgents,
			publicAgentsNamespace, board("pro")},
		{"the board server in public-agents with muster held at 6.0.0-rc.75", organizationsOn("", ">=6.0.0-rc.75 <7.0.0-0"), 1, inPublicAgents,
			publicAgentsNamespace, board("public-agents_pro")},
		{"the board server in public-agents with muster held at 6.0.0 on release candidates", func(input map[string]any) {
			organizationsOn("", ">=6.0.0 <7.0.0")(input)
			// The policy runs release candidates on a giantswarm installation
			// at the testing stage, the portal it hosts its own.
			installation := input["installation"].(map[string]any)
			installation["customer"] = render.OwnerGiantswarm
			installation["portals"].([]any)[0].(map[string]any)["customer"] = render.OwnerGiantswarm
			runReleaseCandidates(input)
		}, 1, inPublicAgents, publicAgentsNamespace, board("public-agents_pro")},
		{"the board server in an organization namespace with the organizations on", organizationsOn("", ""), 1, func(server map[string]any) { server[keyNamespace] = "org-riverbend-otters" },
			"org-riverbend-otters", []string{"      muster:\n        installation: otter\n        server: org-riverbend-otters/otter-mcp-pro\n        toolPrefix: org-riverbend-otters_pro\n"}},
		{"the board server names muster's namespace with the organizations on", organizationsOn("", ""), 1, func(server map[string]any) { server[keyNamespace] = platformNamespace },
			platformNamespace, []string{"      muster:\n        installation: otter\n        server: otter-mcp-pro\n        toolPrefix: pro\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, secrets := loadInput(t, shapePortalHive)
			if tc.setup != nil {
				tc.setup(input)
			}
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
			// The fragment of the customer's repository: riverbend's, or
			// giantswarm's for the installation the policy runs release
			// candidates on.
			path := hiveFragment
			if customer := input["installation"].(map[string]any)["customer"]; customer != "riverbend" {
				path = strings.ReplaceAll(hiveFragment, "riverbend", customer.(string))
			}
			fragment := string(result.Tree()[path])
			require.NotEmpty(t, fragment, path)
			for _, want := range tc.muster {
				require.Contains(t, fragment, want)
			}
		})
	}
}
