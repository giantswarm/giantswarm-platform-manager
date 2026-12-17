package agentplatform

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

func TestHubMCPServerMap(t *testing.T) {
	for _, test := range []struct {
		name, line, metaHold, childHold, refused string
		enabled                                  bool
	}{
		{name: "lists by default", line: "4"},
		{name: "opted in", line: "4", enabled: true},
		{name: "compatible holds", line: "4", enabled: true, metaHold: "4.207.0", childHold: ">=0.17.0 <0.18.0"},
		{name: "old line", line: "3", enabled: true, refused: "agent-platform 4.207.0"},
		{name: "old meta hold", line: "4", enabled: true, metaHold: "4.206.1", refused: "agent-platform 4.207.0"},
		{name: "old child hold", line: "4", enabled: true, childHold: "0.16.1", refused: "agent-platform-mcps 0.17.0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, secrets := loadInput(t, shapeSecondHub)
			installation := input["installation"].(map[string]any)
			installation["chartLine"] = test.line
			installation["mcpServerMap"] = test.enabled
			if test.metaHold != "" || test.childHold != "" {
				input[keyVersions] = map[string]any{keyChart: test.metaHold, keyComponents: map[string]any{"agent-platform-mcps": test.childHold}}
			}
			result, err := Render(input, secrets, render.ModeCommit)
			if test.refused != "" {
				require.ErrorContains(t, err, test.refused)
				return
			}
			require.NoError(t, err)
			var patch struct {
				MCPs map[string]any `yaml:"agent-platform-mcps"`
			}
			path := "giantswarm/giantswarm-configs/installations/warren/apps/agent-platform/configmap-values.yaml.patch"
			require.NoError(t, yaml.Unmarshal(result.Tree()[path], &patch))
			require.NotContains(t, patch.MCPs, "mcpServersByName")
			if !test.enabled {
				require.IsType(t, []any{}, patch.MCPs["mcpServers"])
				return
			}
			registrations, ok := patch.MCPs["mcpServers"].(map[string]any)
			require.True(t, ok)
			require.NotEmpty(t, registrations)
			for name, registration := range registrations {
				entry := registration.(map[string]any)
				require.NotEqual(t, "warren", entry["cluster"])
				require.Equal(t, entry["cluster"].(string)+"-mcp-"+entry["group"].(string), name)
			}
		})
	}
}

func TestStandaloneTunnelportKeepsFederation(t *testing.T) {
	input, secrets := loadInput(t, shapeHubPrivateTarget)
	legacy, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)
	input["installation"].(map[string]any)["standaloneTunnelport"] = true
	standalone, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)

	const repository = render.Repository("giantswarm/giantswarm-management-clusters")
	const extras = "management-clusters/gopher/extras/"
	const platform = extras + "agent-platform/"
	const tunnel = platform + "tunnelport/"
	files := standalone.Files[repository]
	for _, file := range []string{"helm-release.yaml", "oci-repository.yaml", "kustomization.yaml"} {
		require.NotContains(t, files, tunnel+file)
	}
	require.Equal(t, []string{"tunnelport"}, files[platform+"kustomization.yaml"].MovedResources)
	require.Contains(t, files, platform+"federation/remoteapps.yaml")
	require.NotContains(t, files, tunnel+"remoteapps.yaml")
	require.Equal(t, legacy.Files[repository][platform+"federation/remoteapps.yaml"], files[platform+"federation/remoteapps.yaml"])
	require.Equal(t, legacy.Files[repository][platform+"federation/kustomization.yaml"], files[platform+"federation/kustomization.yaml"])
	require.Equal(t, legacy.Files[render.TeleportFleet], standalone.Files[render.TeleportFleet])
}

func TestNestedFederationSecretsKeepManifestsAndPeerValues(t *testing.T) {
	input, secrets := loadInput(t, shapeHubPrivateTarget)
	legacy, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)
	input["installation"].(map[string]any)["nestedFederationSecrets"] = true
	nested, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)

	const repository = render.Repository("giantswarm/giantswarm-management-clusters")
	const platform = "management-clusters/gopher/extras/agent-platform/"
	for _, credential := range []string{"dex-client-federation-burrow-secret.yaml", "burrow-token-exchange-credentials.yaml"} {
		oldPath := platform + "secrets/" + credential
		newPath := platform + "federation/secrets/" + credential
		require.NotContains(t, nested.Files[repository], oldPath)
		require.Contains(t, nested.Files[repository], newPath)
		require.Equal(t, legacy.Files[repository][oldPath], nested.Files[repository][newPath])
		require.Contains(t, string(nested.Files[repository][platform+"federation/secrets/kustomization.yaml"].Content), credential)
	}
	require.Contains(t, string(nested.Files[repository][platform+"federation/kustomization.yaml"].Content), "  - secrets\n")
	require.Equal(t, legacy.Files[repository][platform+"federation/remoteapps.yaml"], nested.Files[repository][platform+"federation/remoteapps.yaml"])
	require.Equal(t, legacy.Files[repository][platform+"secrets/muster-broker-clients.yaml"], nested.Files[repository][platform+"secrets/muster-broker-clients.yaml"])
}

// The registry's hub's broker carries the GitHub grant target with the GitHub
// issuer, and its broker client is an audience of it; a customer aggregator
// brokers for its siblings without the grant target, and an installation that
// brokers for nobody renders no broker.
func TestHubBrokerGrantTarget(t *testing.T) {
	patch := func(shape, repo, name string) string {
		input, secrets := loadInput(t, shape)
		result, err := Render(input, secrets, render.ModeCommit)
		if err != nil {
			t.Fatal(err)
		}
		p := "giantswarm/" + repo + "-configs/installations/" + name + "/apps/agent-platform/configmap-values.yaml.patch"
		content, ok := result.Tree()[p]
		if !ok {
			t.Fatalf("%s: no %s", shape, p)
		}
		return string(content)
	}
	hub := patch(shapeHubPrivateTarget, "giantswarm", "gopher")
	if !strings.Contains(hub, "            github:\n              grantIssuer: "+githubGrantIssuer+"\n") {
		t.Errorf("the hub's broker carries no github grant target:\n%s", hub)
	}
	if !strings.Contains(hub, "          clientAudiences:\n            broker-client-id-placeholder:\n              - github\n") {
		t.Errorf("github is not the broker client's audience:\n%s", hub)
	}
	if owned := patch(shapeGiantswarmOwned, "giantswarm", "gopher"); strings.Contains(owned, "tokenExchangeBroker") || strings.Contains(owned, "grantIssuer") {
		t.Errorf("an installation without targets renders a broker:\n%s", owned)
	}
	if aggregator := patch(shapeMultiClusterAggregator, "oakridge", "heron"); !strings.Contains(aggregator, "tokenExchangeBroker") || strings.Contains(aggregator, "github") {
		t.Errorf("a customer aggregator's broker carries the github grant target:\n%s", aggregator)
	}
}

// A private target whose agent platform the hub's portal proxies is also
// tunnelled to its agentgateway (probed at /healthz, since its gRPC listener
// gives GET / no HTTP answer): a RemoteApp on the hub and a tunnel among the
// hub's tunnelport entries. No tunnel reaches its kagent UI's oauth2-proxy,
// which the fleet turns off: a tunnel probing it would fire
// TunnelPortTunnelUnreachable. A public target and a private one the portal
// does not proxy get no agentgateway tunnel.
func TestPrivatePlatformTargetTunnels(t *testing.T) {
	input, secrets := loadInput(t, shapeHubPrivateTarget)
	result, err := Render(input, secrets, render.ModeCommit)
	if err != nil {
		t.Fatal(err)
	}
	tree := result.Tree()
	remoteapps := string(tree["giantswarm/giantswarm-management-clusters/management-clusters/gopher/extras/agent-platform/federation/remoteapps.yaml"])
	tunnels := string(tree["giantswarm/teleport-fleet/kubernetes/envs/prod/values.yaml"])
	for _, want := range []string{
		"  name: agentgateway-burrow\n", "  appName: agentgateway-burrow\n  port: 8080\n  tokenName: agentgateway-burrow-bot-token\n  probe:\n    path: /healthz\n",
	} {
		if !strings.Contains(remoteapps, want) {
			t.Errorf("remoteapps.yaml lacks %q:\n%s", want, remoteapps)
		}
	}
	for _, want := range []string{
		"    - name: agentgateway-burrow\n      appLabels:\n        app: agentgateway\n        cluster: burrow\n        customer: giantswarm\n      tokens:\n        - name: agentgateway-burrow-bot-token\n          consumer: gopher\n",
	} {
		if !strings.Contains(tunnels, want) {
			t.Errorf("the tunnelport values lack %q:\n%s", want, tunnels)
		}
	}
	if strings.Contains(remoteapps, "kagent-burrow") || strings.Contains(tunnels, "kagent-burrow") {
		t.Errorf("burrow's kagent UI is tunnelled:\n%s\n%s", remoteapps, tunnels)
	}
	if strings.Contains(remoteapps, "marmot") || strings.Contains(tunnels, "marmot") {
		t.Errorf("the public target marmot is tunnelled")
	}
	var values struct {
		Tunnelport struct {
			Tunnels []struct {
				Name string
				App  struct{ URI string }
			}
		}
	}
	require.NoError(t, yaml.Unmarshal([]byte(tunnels), &values))
	uris := make(map[string]string, len(values.Tunnelport.Tunnels))
	for _, tunnel := range values.Tunnelport.Tunnels {
		uris[tunnel.Name] = tunnel.App.URI
	}
	require.Equal(t, "http://dex.giantswarm.svc.cluster.local:5556", uris["dex-burrow"])
	require.Equal(t, "http://mcp-kubernetes.mcp-kubernetes.svc.cluster.local:8080", uris["mcp-kubernetes-burrow"])
	require.Equal(t, "http://mcp-capi.mcp-capi.svc.cluster.local:8080", uris["mcp-capi-burrow"])
	require.Equal(t, "http://mcp-prometheus.mcp-prometheus.svc.cluster.local:8080", uris["mcp-prometheus-burrow"])
	require.Equal(t, "tcp://agentgateway.agent-platform.svc.cluster.local:8080", uris["agentgateway-burrow"])
	require.Contains(t, uris, "kubernetes-burrow")
	require.Empty(t, uris["kubernetes-burrow"])
	if got := (Target{Installation: "x", Private: true, Servers: []string{groupKubernetes, "prometheus", "capi"}}).tunnelledApps(); len(got) != 5 || got[4].name != "kubernetes" {
		t.Errorf("a private target the portal does not proxy: %+v", got)
	}
}

// A private target is tunnelled to its agentgateway when it runs the agent
// platform, whose agentgateway serves muster's /mcp and the kagent controller
// to the portal; a browse-only target, and one without the agent platform,
// are not.
func TestAgentgatewayTunnelledWhereThePlatformRuns(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target Target
		want   bool
	}{
		{name: "agent platform", target: Target{AgentPlatform: true}, want: true},
		{name: "agent platform, browse-only", target: Target{AgentPlatform: true, BrowseOnly: true}, want: false},
		{name: "MCP servers alone", target: Target{ClusterMCPServers: true}, want: false},
		{name: "neither", target: Target{}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.target.Installation, tc.target.Private = "x", true
			var got bool
			for _, a := range tc.target.tunnelledApps() {
				if a.name == "agentgateway" {
					got = true
					if a.port != 8080 || a.probe != "/healthz" {
						t.Errorf("agentgateway tunnel: %+v", a)
					}
				}
			}
			if got != tc.want {
				t.Errorf("agentgateway tunnelled = %v, want %v", got, tc.want)
			}
		})
	}
}

// A target's Dex registers one connector per hub that brokers into it, and
// only one of an organisation's hubs carries the organisation's plain name:
// the target's first hub (the registry's, where it is one) names
// <customer>-simple-oidc in its broker and identity provider, every further
// hub of the organisation its own <customer>-<hub>-oidc; a target this hub
// alone brokers into — its hubs naming this hub only, or none — names the
// plain one. A target whose hubs do not name this hub is refused.
func TestConnectorPerHubAndTarget(t *testing.T) {
	patch := func(shape, repo, name string) string {
		input, secrets := loadInput(t, shape)
		result, err := Render(input, secrets, render.ModeCommit)
		if err != nil {
			t.Fatal(err)
		}
		return string(result.Tree()["giantswarm/"+repo+"-configs/installations/"+name+"/apps/agent-platform/configmap-values.yaml.patch"])
	}
	second := patch(shapeSecondHub, "giantswarm", "warren")
	for _, want := range []string{
		"            marmot:\n              dexTokenEndpoint: https://dex.marmot.example.io/token\n              connectorId: giantswarm-warren-oidc\n",
		"            vole:\n              dexTokenEndpoint: https://dex.vole.example.io/token\n              connectorId: giantswarm-warren-oidc\n",
		"    marmot:\n      tokenEndpoint: https://dex.marmot.example.io/token\n      connectorId: giantswarm-warren-oidc\n",
		"    vole:\n      tokenEndpoint: https://dex.vole.example.io/token\n      connectorId: giantswarm-warren-oidc\n",
	} {
		if !strings.Contains(second, want) {
			t.Errorf("the second hub's patch lacks %q:\n%s", want, second)
		}
	}
	if first := patch(shapeHubPrivateTarget, "giantswarm", "gopher"); strings.Count(first, "connectorId: giantswarm-gopher-oidc\n") != 4 || strings.Contains(first, "simple-oidc") {
		t.Errorf("the first hub names its own connector for both targets, twice each:\n%s", first)
	}
	// The aggregator's record with a target's hubs edited: none names this hub alone.
	aggregator := func(hubs any) map[string]any {
		input, _ := loadInput(t, shapeMultiClusterAggregator)
		target := input["installation"].(map[string]any)["federation"].(map[string]any)["targets"].([]any)[0].(map[string]any)
		if hubs == nil {
			delete(target, "hubs")
		} else {
			target["hubs"] = hubs
		}
		return input
	}
	in, err := Parse(aggregator(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := in.connector(in.Installation.Federation.Targets[0]); got != "oakridge-simple-oidc" {
		t.Errorf("a target naming no hubs: %s", got)
	}
	if in.Connectors.Further != "oakridge-heron-oidc" {
		t.Errorf("the further hub's connector: %s", in.Connectors.Further)
	}
	_, err = Parse(aggregator([]any{"plover"}))
	if err == nil || !strings.Contains(err.Error(), "targets[0].hubs") || !strings.Contains(err.Error(), "heron is not among them") {
		t.Errorf("a target whose hubs do not name this hub: %v", err)
	}
}

// A tunnel is shared by every hub that brokers into its target, each hub with
// a token of its own in teleport-fleet's values, so a token is named for the
// hub the way the connector is: the target's first hub's is
// <app>-<target>-bot-token, every further hub's carries its name — in the
// values entries and in the RemoteApp that names the token alike. warren is
// marmot's second hub after gopher; gopher is burrow's first.
func TestTunnelTokensPerHub(t *testing.T) {
	input, secrets := loadInput(t, shapeSecondHub)
	marmot := input["installation"].(map[string]any)["federation"].(map[string]any)["targets"].([]any)[0].(map[string]any)
	marmot["private"] = true
	result, err := Render(input, secrets, render.ModeCommit)
	if err != nil {
		t.Fatal(err)
	}
	tree := result.Tree()
	remoteapps := string(tree["giantswarm/giantswarm-management-clusters/management-clusters/warren/extras/agent-platform/federation/remoteapps.yaml"])
	tunnels := string(tree["giantswarm/teleport-fleet/kubernetes/envs/prod/values.yaml"])
	for _, want := range []string{
		"  appName: dex-marmot\n  port: 5556\n  tokenName: dex-marmot-bot-token-warren\n",
		"  appName: kubernetes-marmot\n  port: 6443\n  tokenName: kubernetes-marmot-bot-token-warren\n",
	} {
		if !strings.Contains(remoteapps, want) {
			t.Errorf("the second hub's remoteapps.yaml lacks %q:\n%s", want, remoteapps)
		}
	}
	for _, want := range []string{
		"    - name: dex-marmot\n      appLabels:\n        app: dex\n        cluster: marmot\n        customer: giantswarm\n      tokens:\n        - name: dex-marmot-bot-token-warren\n          consumer: warren\n",
		"    - name: kubernetes-marmot\n      appLabels:\n        app: kubernetes\n        cluster: marmot\n        customer: giantswarm\n      tokens:\n        - name: kubernetes-marmot-bot-token-warren\n          consumer: warren\n",
	} {
		if !strings.Contains(tunnels, want) {
			t.Errorf("the second hub's tunnelport values lack %q:\n%s", want, tunnels)
		}
	}
	if strings.Contains(remoteapps, "-bot-token\n") || strings.Contains(tunnels, "-bot-token\n") {
		t.Errorf("the second hub names an unsuffixed token:\n%s\n%s", remoteapps, tunnels)
	}
	// The first hub's tokens are unsuffixed (TestPrivatePlatformTargetTunnels holds gopher's fileset).
	const plain = "dex-burrow-bot-token"
	gopher, warren := "gopher", "warren"
	for _, tc := range []struct {
		hubs      []string
		hub, want string
	}{
		{nil, gopher, plain},
		{[]string{gopher}, gopher, plain},
		{[]string{gopher, warren}, gopher, plain},
		{[]string{gopher, warren}, warren, plain + "-" + warren},
	} {
		if got := (Target{Installation: "burrow", Hubs: tc.hubs}).tokenName("dex", tc.hub); got != tc.want {
			t.Errorf("hubs %v, hub %s: tokenName = %s, want %s", tc.hubs, tc.hub, got, tc.want)
		}
	}
}

// secondHubName is the second-hub shape's installation: the organisation's further hub.
const secondHubName = "warren"

// A hub's token-exchange client in a target's Dex carries the fleet's id:
// muster-token-exchange-<target> for the registry's hub — the client every
// installation registered for it by hand, the id the hub's credentials on
// record present — and muster-token-exchange-<target>-<hub> for every other
// hub, since a target's Dex registers one client per hub and only one can
// carry the plain id. The hub renders it into the target's credentials Secret
// from its own installation.hub, the target into its Dex patch, its trusted
// peers and the client's Secret from installation.federation.registryHub, and
// the generated secret is named after the client on both sides, so the pair's
// filesets agree on the client and the value they share. The former id,
// <hub>-token-exchange, is gone from both sides.
func TestTokenExchangeClientIsTheFleets(t *testing.T) {
	for _, tc := range []struct {
		target, hub string
		registryHub bool
		want        string
	}{
		{"burrow", portalCaseOwn, true, "muster-token-exchange-burrow"},
		{"marmot", secondHubName, false, "muster-token-exchange-marmot-warren"},
	} {
		if got := tokenExchangeClient(tc.target, tc.hub, tc.registryHub); got != tc.want {
			t.Errorf("tokenExchangeClient(%s, %s, %v) = %s, want %s", tc.target, tc.hub, tc.registryHub, got, tc.want)
		}
	}
	tree := func(input map[string]any, secrets map[string]string) map[string][]byte {
		result, err := Render(input, secrets, render.ModeCommit)
		if err != nil {
			t.Fatal(err)
		}
		return result.Tree()
	}
	credentials := func(tree map[string][]byte, hub, target, client string) {
		path := "giantswarm/giantswarm-management-clusters/management-clusters/" + hub + "/extras/agent-platform/secrets/" + target + "-token-exchange-credentials.yaml"
		want := "  client-id: " + client + "\n  client-secret: GENERATED(" + client + "-client-secret)\n"
		if got := string(tree[path]); !strings.Contains(got, want) {
			t.Errorf("%s lacks %q:\n%s", path, want, got)
		}
	}
	// The registry's hub gopher into burrow and marmot: the plain id.
	input, secrets := loadInput(t, shapeHubPrivateTarget)
	gopher := tree(input, secrets)
	credentials(gopher, portalCaseOwn, "burrow", "muster-token-exchange-burrow")
	credentials(gopher, portalCaseOwn, "marmot", "muster-token-exchange-marmot")
	// warren, a further hub, into marmot and vole: its name in the id.
	input, secrets = loadInput(t, shapeSecondHub)
	warren := tree(input, secrets)
	credentials(warren, secondHubName, "marmot", "muster-token-exchange-marmot-warren")
	credentials(warren, secondHubName, "vole", "muster-token-exchange-vole-warren")
	// warren as gopher's target: the registry's hub's client in its Dex under the plain id, its Secret and the peer.
	const warrenSecrets = "giantswarm/giantswarm-management-clusters/management-clusters/warren/extras/agent-platform/secrets/"
	patch := string(warren["giantswarm/giantswarm-configs/installations/warren/apps/dex-app/configmap-values.yaml.patch"])
	for _, want := range []string{
		"        - muster-token-exchange-warren\n",
		"    muster-token-exchange-warren:\n      name: gopher token exchange\n      secretRef:\n        name: dex-client-muster-token-exchange-warren\n        key: secret\n",
	} {
		if !strings.Contains(patch, want) {
			t.Errorf("warren's dex patch lacks %q:\n%s", want, patch)
		}
	}
	if secret := string(warren[warrenSecrets+"dex-client-muster-token-exchange-warren-secret.yaml"]); !strings.Contains(secret, "  name: dex-client-muster-token-exchange-warren\n") || !strings.Contains(secret, "  secret: GENERATED(muster-token-exchange-warren-client-secret)\n") {
		t.Errorf("the client's Secret on warren:\n%s", secret)
	}
	for path, content := range warren {
		if strings.Contains(path, "gopher-token-exchange") || strings.Contains(string(content), "gopher-token-exchange") || strings.Contains(string(content), "warren-token-exchange") {
			t.Errorf("%s carries the former id", path)
		}
	}
	// A target of two hubs, the registry's and another (aspen): one client each, aspen's suffixed, each with its
	// Secret — the name the other hub's own render gives the pair's value.
	input, secrets = loadInput(t, shapeSecondHub)
	input["installation"].(map[string]any)["federation"].(map[string]any)["hubs"] = []any{portalCaseOwn, portalCaseHub}
	two := tree(input, secrets)
	patch = string(two["giantswarm/giantswarm-configs/installations/warren/apps/dex-app/configmap-values.yaml.patch"])
	for _, want := range []string{
		"        - muster-token-exchange-warren\n        - muster-token-exchange-warren-aspen\n",
		"    muster-token-exchange-warren-aspen:\n      name: aspen token exchange\n      secretRef:\n        name: dex-client-muster-token-exchange-warren-aspen\n",
	} {
		if !strings.Contains(patch, want) {
			t.Errorf("a target of two hubs lacks %q:\n%s", want, patch)
		}
	}
	in, err := Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	aspen := &Input{Installation: Installation{Name: "aspen", Hub: false}}
	if shared := exchangeSecretName(aspen.hubClient(Target{Installation: secondHubName})); shared != "muster-token-exchange-warren-aspen-client-secret" || exchangeSecretName(in.targetClient("aspen")) != shared {
		t.Errorf("the pair's value is named %s on aspen and %s on warren", shared, exchangeSecretName(in.targetClient("aspen")))
	}
	if secret := string(two[warrenSecrets+"dex-client-muster-token-exchange-warren-aspen-secret.yaml"]); !strings.Contains(secret, "GENERATED(muster-token-exchange-warren-aspen-client-secret)") {
		t.Errorf("aspen's client Secret on warren:\n%s", secret)
	}
	if kustomization := string(two[warrenSecrets+"kustomization.yaml"]); !strings.Contains(kustomization, "  - dex-client-muster-token-exchange-warren-secret.yaml\n  - dex-client-muster-token-exchange-warren-aspen-secret.yaml\n") {
		t.Errorf("the secrets kustomization:\n%s", kustomization)
	}
}

// The group and the target the servers test narrows the federation to.
const (
	groupKubernetes = "kubernetes"
	targetBurrow    = "burrow"
)

// A hub federates only the servers a target runs: a target running
// mcp-kubernetes alone gets one entry in muster's list and, private, one
// tunnelled MCP server.
func TestTargetFederatesTheServersItRuns(t *testing.T) {
	input, _ := loadInput(t, shapeHubPrivateTarget)
	burrow := input["installation"].(map[string]any)["federation"].(map[string]any)["targets"].([]any)[0].(map[string]any)
	burrow["servers"] = []any{groupKubernetes}
	in, err := Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	var groups []string
	for _, s := range in.targetServers() {
		if s.Cluster == targetBurrow {
			groups = append(groups, s.Group)
		}
	}
	if strings.Join(groups, ",") != groupKubernetes {
		t.Errorf("burrow's servers in muster's list: %v", groups)
	}
	var mcps []string
	for _, a := range in.Installation.Federation.Targets[0].tunnelledApps() {
		if strings.HasPrefix(a.name, "mcp-") {
			mcps = append(mcps, a.name)
		}
	}
	if strings.Join(mcps, ",") != "mcp-kubernetes" {
		t.Errorf("burrow's tunnelled MCP servers: %v", mcps)
	}
	burrow["servers"] = []any{groupKubernetes, "grafana"}
	if _, err := Parse(input); err == nil {
		t.Errorf("a server the platform does not run is accepted")
	}
}

// A target the policy keeps to browsing (federation.browseOnly) keeps the
// broker's exchange and its credentials, and the hub federates none of its
// servers, registers no identity provider for it and tunnels its Dex and its
// API server alone. The test's own policy names the target, whatever the
// fleet's policy.yaml lists; marmot, which it does not name, stays federated.
// The test applies that policy after Parse, so while policy.yaml names no
// browse-only target no test holds Parse applying the fleet's list.
func TestBrowseOnlyTargetIsBrowsedAlone(t *testing.T) {
	input, _ := loadInput(t, shapeHubPrivateTarget)
	target := input["installation"].(map[string]any)["federation"].(map[string]any)["targets"].([]any)[0].(map[string]any)
	target["installation"] = "elver"
	in, err := Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	pol, err := parsePolicy([]byte("flux: {sourceInterval: 1m}\nfederation: {browseOnly: [elver]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	pol.browseOnly(in.Installation.Federation.Targets)
	if !in.Installation.Federation.Targets[0].BrowseOnly {
		t.Fatal("elver is not browse-only")
	}
	for _, s := range in.targetServers() {
		if s.Cluster == "elver" {
			t.Errorf("elver's %s server is in muster's list", s.Group)
		}
	}
	if entry := lookup(in.identityProviders(), "elver"); entry != nil {
		t.Errorf("elver has an identity provider: %v", entry)
	}
	if entry := lookup(lookup(in.brokerValues(), "targets").(render.Map), "elver"); entry == nil {
		t.Error("the broker no longer exchanges into elver")
	}
	var apps []string
	for _, a := range in.Installation.Federation.Targets[0].tunnelledApps() {
		apps = append(apps, a.name)
	}
	if strings.Join(apps, ",") != "dex,kubernetes" {
		t.Errorf("elver's tunnelled apps: %v", apps)
	}
	const marmot = "marmot"
	if in.Installation.Federation.Targets[1].BrowseOnly || lookup(in.identityProviders(), marmot) == nil || !slices.ContainsFunc(in.targetServers(), func(s MCPServer) bool { return s.Cluster == marmot }) {
		t.Error("marmot, which the policy does not name, is browsed alone")
	}
}

// The two files of a token-exchange client name each other as the pair's
// peer: the hub's credentials Secret the target's Dex-side copy where the
// target runs the agent platform, the target's copy the hub's credentials
// Secret. A target without the agent platform keeps the client by hand: the
// hub's side has no peer.
func TestExchangePairNamesItsPeer(t *testing.T) {
	peerOf := func(input map[string]any, supplied map[string]string, path string) *render.Peer {
		t.Helper()
		result, err := Render(input, supplied, render.ModeCommit)
		if err != nil {
			t.Fatal(err)
		}
		for _, files := range result.Files {
			if f, ok := files[path]; ok {
				if len(f.Generated) != 1 {
					t.Fatalf("%s generates %+v", path, f.Generated)
				}
				return f.Generated[0].Peer
			}
		}
		t.Fatalf("no %s rendered", path)
		return nil
	}
	secrets := func(installation, file string) string {
		return "management-clusters/" + installation + "/extras/agent-platform/secrets/" + file
	}
	hub, hubSecrets := loadInput(t, shapeHubPrivateTarget)
	marmot := hub["installation"].(map[string]any)["federation"].(map[string]any)["targets"].([]any)[1].(map[string]any)
	marmot["agentPlatform"] = false
	want := render.Peer{Installation: targetBurrow, Path: secrets(targetBurrow, "dex-client-muster-token-exchange-burrow-secret.yaml")}
	if got := peerOf(hub, hubSecrets, secrets("gopher", "burrow-token-exchange-credentials.yaml")); got == nil || *got != want {
		t.Errorf("the hub's credentials for burrow: peer %+v, want %+v", got, want)
	}
	if got := peerOf(hub, hubSecrets, secrets("gopher", "marmot-token-exchange-credentials.yaml")); got != nil {
		t.Errorf("the hub's credentials for marmot, which keeps its client by hand: peer %+v", got)
	}
	// A target running its servers under cluster-mcp-servers renders the Dex side in the same file.
	marmot["clusterMcpServers"] = true
	name := marmot["installation"].(string)
	want = render.Peer{Installation: name, Path: secrets(name, "dex-client-muster-token-exchange-"+name+"-secret.yaml")}
	if got := peerOf(hub, hubSecrets, secrets("gopher", name+"-token-exchange-credentials.yaml")); got == nil || *got != want {
		t.Errorf("the hub's credentials for marmot under cluster-mcp-servers: peer %+v, want %+v", got, want)
	}
	target, targetSecrets := loadInput(t, shapeGiantswarmSlackApp)
	want = render.Peer{Installation: "gopher", Path: secrets("gopher", "glean-token-exchange-credentials.yaml")}
	if got := peerOf(target, targetSecrets, secrets("glean", "dex-client-muster-token-exchange-glean-secret.yaml")); got == nil || *got != want {
		t.Errorf("glean's Dex-side copy of gopher's client: peer %+v, want %+v", got, want)
	}
}

// A broker's client secret is held by the portal too. Where the portal's
// copy is the customer-portal definition's supplied value (a hub, an
// aggregator), muster's side names that holder, so a rotation here alone is
// refused; where the hosted portal reads GitHub through this muster, both
// files are rendered here and hold the one generated name, no outside holder.
func TestBrokerClientSecretHeldByThePortal(t *testing.T) {
	for _, tc := range []struct {
		shape, repo, name string
		heldBy            string
	}{
		{shapeHubPrivateTarget, portalTenant, portalCaseOwn, portalBrokerHolder},
		{shapeSecondHub, portalTenant, "warren", portalBrokerHolder},
		{shapeMultiClusterAggregator, "oakridge", "heron", portalBrokerHolder},
		{shapePortalGitHubGrant, "riverbend", "otter", ""},
	} {
		t.Run(tc.shape, func(t *testing.T) {
			input, secrets := loadInput(t, tc.shape)
			result, err := Render(input, secrets, render.ModeCommit)
			if err != nil {
				t.Fatal(err)
			}
			path := "management-clusters/" + tc.name + "/extras/agent-platform/secrets/" + brokerClients + ".yaml"
			f, ok := result.Files[render.Repository("giantswarm/"+tc.repo+"-management-clusters")][path]
			if !ok || len(f.Generated) != 1 {
				t.Fatalf("no %s with one generated value: %+v", path, f.Generated)
			}
			if g := f.Generated[0]; g.HeldBy != tc.heldBy {
				t.Errorf("%s held by %q, want %q", g.Name, g.HeldBy, tc.heldBy)
			}
		})
	}
}

// lookup is the value under key in m; nil where m lacks it.
func lookup(m render.Map, key string) any {
	for _, entry := range m {
		if entry.Key == key {
			return entry.Value
		}
	}
	return nil
}

// A target's Dex registers the connector the hub names, for every hub but a
// further one of an organisation that keeps those by hand, each with the
// hub's login client for the target: the client's id in the connector's
// config, its secret referenced from the connector Secret. A staff
// organisation's connector goes under oidc.giantswarm, named after the hub,
// next to the one dex-operator registers. The hub's
// Dex registers the login client for every target whose Dex renders its
// connector, redirecting to the target's Dex callback, and none for a
// target where it is a further hub kept by hand.
func TestTargetRegistersTheConnectorTheHubNames(t *testing.T) {
	render1 := func(shape string) map[string][]byte {
		input, secrets := loadInput(t, shape)
		result, err := Render(input, secrets, render.ModeCommit)
		if err != nil {
			t.Fatal(err)
		}
		return result.Tree()
	}
	patch := func(tree map[string][]byte, repo, name, app string) string {
		return string(tree["giantswarm/"+repo+"-configs/installations/"+name+"/apps/"+app+"/configmap-values.yaml.patch"])
	}
	sibling := patch(render1(shapeCustomerSibling), "oakridge", "plover", "dex-app")
	for _, want := range []string{
		"  giantswarm:\n    connectors:\n      giantswarm-gopher-oidc:\n        connectorType: oidc\n        connectorName: Giant Swarm (central login)\n        config:\n          issuer: https://dex.gopher.example.io\n          insecureEnableGroups: true\n          clientID: federation-plover\n",
		"  customer:\n    connectors:\n      oakridge-simple-oidc:\n        connectorType: oidc\n        connectorName: heron\n        config:\n          issuer: https://dex.heron.oakridge.example\n          insecureEnableGroups: true\n          clientID: federation-plover\n          redirectURI: https://dex.plover.oakridge.example/callback\n",
		"        clientSecretRef:\n          name: dex-connector-oakridge-simple-oidc\n          key: client-secret\n",
	} {
		if !strings.Contains(sibling, want) {
			t.Errorf("the sibling's Dex lacks\n%s\nin\n%s", want, sibling)
		}
	}
	if strings.Contains(sibling, "envVars") || strings.Contains(sibling, "giantswarm-simple-oidc") {
		t.Errorf("the sibling's Dex neither projects the clients itself nor registers the connector dex-operator owns:\n%s", sibling)
	}
	hubTree := render1(shapeMultiClusterAggregator)
	hub := patch(hubTree, "oakridge", "heron", "agent-platform")
	if !strings.Contains(hub, "            plover:\n              dexTokenEndpoint: https://dex.plover.oakridge.example/token\n              connectorId: oakridge-simple-oidc\n") {
		t.Errorf("the hub names the connector the sibling registers:\n%s", hub)
	}
	if hubDex := patch(hubTree, "oakridge", "heron", "dex-app"); !strings.Contains(hubDex, "    federation-plover:\n      name: plover federation login\n      redirectURIs:\n        - https://dex.plover.oakridge.example/callback\n      secretRef:\n        name: dex-client-federation-plover\n") {
		t.Errorf("the hub's Dex registers the sibling's login client:\n%s", hubDex)
	}
	second := render1(shapeSecondHub)
	secondDex := patch(second, "giantswarm", "warren", "dex-app")
	if strings.Contains(secondDex, "federation-marmot") || !strings.Contains(secondDex, "    federation-vole:\n") {
		t.Errorf("a further hub kept by hand registers no login client for marmot, the only hub one for vole:\n%s", secondDex)
	}
	if _, ok := second["giantswarm/giantswarm-management-clusters/management-clusters/warren/extras/agent-platform/secrets/dex-client-federation-marmot-secret.yaml"]; ok {
		t.Errorf("a further hub kept by hand renders no login client Secret for marmot")
	}
	input, _ := loadInput(t, shapeCustomerSibling)
	fed := input["installation"].(map[string]any)["federation"].(map[string]any)
	fed["connectors"] = []any{map[string]any{"hub": "kestrel", "customer": "oakridge", "baseDomain": "kestrel.oakridge.example"}}
	_, err := Parse(input)
	if err == nil || !strings.Contains(err.Error(), "connectors[0]") || !strings.Contains(err.Error(), "kestrel") || !strings.Contains(err.Error(), "gopher, heron") {
		t.Errorf("a connector of a hub that does not broker into the installation: %v", err)
	}
}

// BrowseOnly answers the policy's federation.browseOnly by installation: the
// watch reads the hub's muster registering none of the target's servers as
// by design for those alone, so an installation the policy does not name is
// not browse-only. TestBrowseOnlyTargetIsBrowsedAlone holds a named one
// through the policy's own list.
func TestBrowseOnlyIsFalseForUnnamedInstallations(t *testing.T) {
	for _, name := range []string{"gazelle", "finch", ""} {
		if BrowseOnly(name) {
			t.Errorf("%q is browse-only", name)
		}
	}
}
