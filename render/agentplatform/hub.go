package agentplatform

import (
	"bytes"
	"slices"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The hub side of federation: what an installation renders for the targets its
// muster exchanges tokens into. The broker's targets and the agentgateway's
// identity providers in the configmap patch, the targets' MCP servers with
// exchange auth in muster's list, a credentials Secret per target, and for a
// private target the tunnel on this hub: the tunnelport release next to muster
// and a RemoteApp per tunnelled app. The hub's entries of teleport-fleet's
// tunnelport values, which render the Teleport objects the tunnel joins with,
// are teleport.go's.

const (
	mcpServerMapMetaFloor  = "4.207.0"
	mcpServerMapChartFloor = "0.17.0"

	// brokerScopes is what the broker requests at a target's Dex: the cross-client
	// audience mints tokens the target's API server accepts.
	brokerScopes = "openid profile email groups audience:server:client_id:dex-k8s-authenticator"
	// providerScopes is what the agentgateway's identity provider requests at a target's Dex.
	providerScopes = "openid profile email groups"
	// tunnelPort is the port of every RemoteApp Service on the hub: ghostunnel
	// terminates TLS there with the app's SVID.
	tunnelPort = render.TunnelPort
	// spiffeBundle is the trust-bundle Secret the tunnelport release writes
	// and muster mounts to trust the tunnelled Services.
	spiffeBundle = "tunnelport-spiffe-bundle"
	// brokerClients is the Secret muster seeds the broker client record from
	// at startup, so a Valkey wipe self-heals.
	brokerClients = "muster-broker-clients"
	// tunnelportChart is the tunnelport operator chart; the floor is the first
	// release whose chart version label survives a digest-pinned OCI consumer.
	tunnelportChart  = "oci://gsoci.azurecr.io/charts/giantswarm/tunnelport"
	tunnelportSemver = ">=1.0.4"
	// githubGrantTarget is the broker's grant target on the registry's hub
	// (installation.hub): it releases the person's own GitHub grant — from the
	// provider App or the subject-scoped GitHub MCP server — to the hub's broker
	// client, an access token and its expiry, never the refresh token. The
	// hub's Dev Portal backs its GitHub auth API with it, so the portal needs
	// no GitHub App. A customer aggregator brokers for its siblings but holds
	// no GitHub grant, so it renders none. Another installation whose muster
	// holds the grant renders it for the portal it hosts (github.go).
	githubGrantTarget = "github"
	githubGrantIssuer = "https://github.com/login/oauth"
)

// tunnelledApp is one app reached through the tunnel on a private target. port is
// the tunnel's loopback port on the hub (the ghostunnel target), distinct from
// tunnelPort; the upstream port is the Teleport app's, advertised by the target.
// probe is the path of tunnelport's end-to-end probe through the tunnel where
// the upstream would not answer GET / over HTTP (a gRPC listener, a route that
// needs a token); empty for tunnelport's default, GET /. replicas is the proxy's
// pod count, 0 for tunnelport's default of one.
type tunnelledApp struct {
	name     string
	port     int
	probe    string
	replicas int
}

// tunnelledApps are the target's Dex (the exchange endpoint), each federated
// group's MCP server, its agentgateway where tunnelsAgentgateway says so (the
// in-cluster listener, whose health route is /healthz: GET / gets no HTTP
// answer there), and the API server the broker's tokens are for. No app
// reaches the target's kagent UI or its oauth2-proxy: the portal speaks to
// the controller through the agentgateway alone. A browse-only target has no
// federated group and no agentgateway: its Dex and its API server alone.
func (t Target) tunnelledApps() []tunnelledApp {
	// Dex runs two proxy pods: every token refresh of a user of the target
	// passes it, and tunnelport's disruption budget keeps one of them serving
	// while a node drains, so an eviction no longer answers a refresh with 503.
	apps := []tunnelledApp{{name: render.DexTunnelApp, port: 5556, replicas: 2}}
	for _, g := range t.groups() {
		apps = append(apps, tunnelledApp{name: "mcp-" + g, port: 8080})
	}
	if t.tunnelsAgentgateway() {
		apps = append(apps, tunnelledApp{name: "agentgateway", port: 8080, probe: "/healthz"})
	}
	return append(apps, tunnelledApp{name: "kubernetes", port: 6443})
}

// tunnelsAgentgateway says whether the hub tunnels to the target's
// agentgateway: the target runs the agent platform, whose agentgateway's
// in-cluster listener routes / to muster's /mcp and serves the kagent
// controller, where the portal reaches them. A browse-only target is reached
// for browsing alone.
func (t Target) tunnelsAgentgateway() bool {
	return t.AgentPlatform && !t.BrowseOnly
}

// appName is a tunnelled app's name on the hub and on Teleport: <app>-<target>.
func (t Target) appName(app string) string { return app + "-" + t.Installation }

// tokenName is the provision token hub's tunnel to app joins Teleport with.
// The tunnel is one entry of teleport-fleet's values shared by every hub that
// brokers into the target, each hub with a token of its own, so the names
// follow the connector's rule (first): the target's first hub's token is
// <app>-<target>-bot-token, every further hub's carries its name,
// <app>-<target>-bot-token-<hub>. The hub's RemoteApp names the same token.
func (t Target) tokenName(app, hub string) string {
	name := t.appName(app) + "-bot-token"
	if t.first(hub) {
		return name
	}
	return name + "-" + hub
}

// first says whether hub is the target's first hub of the organisation
// (t.Hubs, in the registry's order): the one whose names are the plain ones —
// the organisation's connector at the target's Dex, the unsuffixed tunnel
// tokens. A target naming no hubs is this hub's alone.
func (t Target) first(hub string) bool { return len(t.Hubs) == 0 || t.Hubs[0] == hub }

// tokenExchangeClient is the id of the token-exchange client hub uses in
// target's Dex (render.TokenExchangeClient): the fleet's plain id for the
// registry's hub, the hub's name in it for every other hub; both sides of the
// pair render it from the same two facts.
func tokenExchangeClient(target, hub string, registryHub bool) string {
	return render.TokenExchangeClient(target, hub, registryHub)
}

// hubClient is the id of this hub's token-exchange client in the target's Dex.
func (in *Input) hubClient(t Target) string {
	return tokenExchangeClient(t.Installation, in.Installation.Name, in.Installation.Hub)
}

// tunnelHost is the in-cluster DNS name of a tunnelled app's Service on the hub.
func (t Target) tunnelHost(app string) string { return render.TunnelServiceHost(app, t.Installation) }

// issuer is the target's Dex issuer, public whether or not the target is.
func (t Target) issuer() string { return "https://dex." + t.BaseDomain }

// dexTokenEndpoint is where the hub exchanges tokens: the target's Dex, through
// the tunnel for a private target.
func (t Target) dexTokenEndpoint() string {
	if t.Private {
		return "https://" + t.tunnelHost(render.DexTunnelApp) + "/token"
	}
	return t.issuer() + "/token"
}

// serverURL is a federated group's MCP server on the target.
func (t Target) serverURL(group string) string {
	if t.Private {
		return "https://" + t.tunnelHost("mcp-"+group) + "/mcp"
	}
	return "https://mcp-" + group + "." + t.BaseDomain + "/mcp"
}

// credentialsSecret is the hub-side Secret carrying the hub's client in the target's Dex.
func (t Target) credentialsSecret() string { return credentialsSecretName(t.Installation) }

// credentialsSecretName is a hub's credentials Secret for the target.
func credentialsSecretName(target string) string { return render.ExchangeCredentialsSecret(target) }

// exchangeSecretName is the generated value shared by the hub's credentials
// Secret for a target and the target's Dex-side copy (render.ExchangeSecretName):
// named after the client, which names the pair, so the two installations'
// filesets agree on which value they share, and each side names the other as
// its peer (render.Peer).
func exchangeSecretName(client string) string { return render.ExchangeSecretName(client) }

// federationLogins are the targets whose Dex signs people in through this
// hub, each with a login client on this hub's Dex: those whose own definition
// renders the Dex side, and so the connector for this hub with the client's
// Secret (render.FederatedConnectors), but where this is a further hub whose
// connector the target keeps by hand.
func (in *Input) federationLogins() []Target {
	var list []Target
	for _, t := range in.Installation.Federation.Targets {
		if t.rendersDexSide() && (t.first(in.Installation.Name) || !in.Connectors.FurtherByHand) && !slices.Contains(in.withoutLogins, t.Installation) {
			list = append(list, t)
		}
	}
	return list
}

// rendersDexSide says whether the target's own definition renders the Dex
// side of this hub's client there, in the target's agent-platform Secrets:
// the agent platform's where the platform is on record, cluster-mcp-servers'
// where the target runs its MCP servers without it. The pair's two files
// then name each other (exchangeSecretName). A target with neither keeps the
// client in its Dex by hand: the hub's side draws alone.
func (t Target) rendersDexSide() bool { return t.AgentPlatform || t.ClusterMCPServers }

// brokerValues is muster.muster.oauth.server.tokenExchangeBroker: the
// broker client, where muster holds the person's GitHub grant for the portal
// the GitHub grant target, the targets it may mint for, and each target's
// exchange.
func (in *Input) brokerValues() render.Map {
	m := render.Map{}
	if in.hasPrivateTarget() {
		// A tunnelled target's token endpoint resolves to a ClusterIP; the broker's
		// SSRF guard would refuse it.
		m = append(m, e("allowPrivateIP", true))
	}
	names := make([]string, 0, len(in.Installation.Federation.Targets)+1)
	targets := render.Map{}
	if in.federationBrokers() && in.grantsGitHub() {
		names = append(names, githubGrantTarget)
		issuer := githubGrantIssuer
		if provider := in.Installation.GitHubProvider; provider != nil {
			issuer = "https://github.com/apps/" + provider.AppID
		}
		targets = append(targets, e(githubGrantTarget, render.Map{e("grantIssuer", issuer)}))
	}
	for _, t := range in.Installation.Federation.Targets {
		names = append(names, t.Installation)
		entry := render.Map{e("dexTokenEndpoint", t.dexTokenEndpoint())}
		if t.Private {
			entry = append(entry, e("expectedIssuer", t.issuer()))
		}
		entry = append(entry, e("connectorId", in.exchangeConnector(t)), e("scopes", brokerScopes),
			e("clientCredentialsSecretRef", render.Map{e("name", t.credentialsSecret())}))
		targets = append(targets, e(t.Installation, entry))
	}
	clients, audiences := render.Map{}, render.Map{}
	if in.federationBrokers() {
		clients = append(clients, e(in.brokerClient(), render.Map{e("clientCredentialsSecretRef", render.Map{e("name", brokerClients)})}))
		audiences = append(audiences, e(in.brokerClient(), names))
	}
	if in.AgentManagerTokenExchange {
		clients = append(clients, e(componentAgentManager, render.Map{e("clientCredentialsSecretRef", render.Map{e("name", agentManagerBrokerSecret)})}))
		audiences = append(audiences, e(componentAgentManager, []string{managerProviderAppName}))
		targets = append(targets, e(managerProviderAppName, render.Map{e("grantIssuer", managerGrantIssuer)}))
	}
	for _, grant := range in.additionalManagerGrants() {
		clients = append(clients, e(grant.component, render.Map{e("clientCredentialsSecretRef", render.Map{e("name", grant.brokerSecret())})}))
		audiences = append(audiences, e(grant.component, []string{grant.component}))
		targets = append(targets, e(grant.component, render.Map{e("grantIssuer", grant.issuer)}))
	}
	if in.ConnectorManager.Commit.Audience != "" {
		clients = append(clients, e(componentConnectorManager, render.Map{e("clientCredentialsSecretRef", render.Map{e("name", connectorManagerBrokerSecret)})}))
		audiences = append(audiences, e(componentConnectorManager, []string{in.ConnectorManager.Commit.Audience}))
	}
	return append(m, e("brokerClients", clients), e("clientAudiences", audiences), e("targets", targets))
}

// extraCaFile is muster.muster.extraCaFile: the SPIFFE bundle muster trusts the
// tunnelled Services' SVIDs with.
func extraCaFile() render.Map {
	return render.Map{e("path", "/etc/muster/ca/spiffe-bundle.pem"),
		e("secret", render.Map{e("name", spiffeBundle), e("key", render.TunnelBundleKey)})}
}

// identityProviders is agent-platform-mcps.identityProviders: the exchange at
// each target's Dex that the targets' MCP servers authenticate through; a
// browse-only target federates no server and gets none.
func (in *Input) identityProviders() render.Map {
	providers := render.Map{}
	for _, t := range in.Installation.Federation.Targets {
		if t.BrowseOnly {
			continue
		}
		entry := render.Map{e("tokenEndpoint", t.dexTokenEndpoint())}
		if t.Private {
			entry = append(entry, e("expectedIssuer", t.issuer()))
		}
		entry = append(entry, e("connectorId", in.exchangeConnector(t)), e("scopes", providerScopes),
			e("credentialsSecret", render.Map{e("name", t.credentialsSecret()),
				e("clientIdKey", "client-id"), e("clientSecretKey", "client-secret")}))
		providers = append(providers, e(t.Installation, entry))
	}
	return providers
}

// takesMCPServerMap says whether the installation's charts take their MCP
// servers by name: the 4.x line, unless a hold keeps either chart below the
// release that brought the map.
func (in *Input) takesMCPServerMap() bool {
	reaches := func(hold, floor string) bool { return hold == "" || floorAtLeast(hold, floor) }
	return in.Installation.ChartLine == lineFour &&
		reaches(in.Versions.Chart, mcpServerMapMetaFloor) &&
		reaches(in.Versions.Components["agent-platform-mcps"], mcpServerMapChartFloor)
}

// hubServerRegistrations is agent-platform-mcps.mcpServers of a hub. As a map it
// holds the targets' servers, merged by name with the hub's own from the shared
// values. As a list it replaces the shared value, so it names the hub's own too.
func (in *Input) hubServerRegistrations() any {
	remoteServers := in.targetServers()
	if in.takesMCPServerMap() {
		named := render.Map{}
		for _, server := range remoteServers {
			named = append(named, e(server.Cluster+"-mcp-"+server.Group, server))
		}
		return named
	}
	registrations := make([]MCPServer, 0, len(servers)+len(remoteServers))
	for _, server := range servers {
		registrations = append(registrations, mcpServerEntry(server, in.Installation.Name))
	}
	return append(registrations, remoteServers...)
}

// targetServers are the targets' MCP servers, each authenticated
// by the exchange at its target's provider.
func (in *Input) targetServers() []MCPServer {
	var list []MCPServer
	for _, t := range in.Installation.Federation.Targets {
		for _, g := range t.groups() {
			list = append(list, MCPServer{Cluster: t.Installation, Group: g, URL: t.serverURL(g), Timeout: 30,
				Auth: MCPAuth{Mode: "exchange", Provider: t.Installation}})
		}
	}
	return list
}

// hubSecrets are the extras Secrets of a broker: the broker client's
// credentials and, per target, the hub's client in the target's Dex.
func (in *Input) hubSecrets(add, addFederation func(file string, f render.File)) {
	secret := in.brokerClientSecretKey()
	clients := render.Secret(brokerClients, platformNamespace,
		map[string]string{"muster.giantswarm.io/type": "broker-client-credentials"},
		render.ValueKey("client-id", in.brokerClient()), secret)
	if !in.portalGitHub() {
		// The portal's copy is the customer-portal definition's supplied
		// value; a hosted portal's GitHub broker renders it here instead.
		clients = clients.HeldBy(secret.Generated.Name, portalBrokerHolder)
	}
	add(brokerClients+".yaml", clients)
	for _, t := range in.Installation.Federation.Targets {
		client := in.hubClient(t)
		f := render.Secret(t.credentialsSecret(), platformNamespace,
			map[string]string{"muster.giantswarm.io/management-cluster": t.Installation, "muster.giantswarm.io/type": "token-exchange-credentials"},
			render.ValueKey("client-id", client),
			render.DexClientSecretKey("client-secret", exchangeSecretName(client)))
		if t.rendersDexSide() {
			// The target's own definition renders the Dex side of the client.
			f = f.Peered(exchangeSecretName(client), render.Peer{Installation: t.Installation, Path: secretsPath(t.Installation, dexClientSecretFile(client))})
		}
		addFederation(t.credentialsSecret()+".yaml", f)
	}
}

// secretsPath is a file of an installation's agent-platform Secrets in its
// management-clusters repository: where a pair's other side is on record
// (render.PlatformSecretsPath).
func secretsPath(installation, file string) string {
	return render.PlatformSecretsPath(installation, file)
}

// trustBundleTokenName is the provision token of this hub's trust-bundle bot,
// named in the tunnelport release and among the hub's entries of the
// tunnelport values.
func trustBundleTokenName(hub string) string { return "tunnelport-trust-bundle-token-" + hub }

func (in *Input) tunnelportRelease(r *render.Result, repo render.Repository, dir string) {
	r.Add(repo, dir+"/kustomization.yaml", render.File{
		Content: kustomization("oci-repository.yaml", "helm-release.yaml"), MovedResources: []string{"remoteapps.yaml"},
	})
	r.Add(repo, dir+"/oci-repository.yaml", yamlFile(render.Map{
		e("apiVersion", "source.toolkit.fluxcd.io/v1"), e("kind", "OCIRepository"),
		e("metadata", render.Map{e("name", "tunnelport"), e("namespace", fluxNamespace)}),
		e("spec", render.Map{e("interval", in.SourceInterval), e("url", tunnelportChart), e("ref", render.Map{e("semver", tunnelportSemver)}), e("provider", "generic")}),
	}))
	remediation := render.Map{e("remediation", render.Map{e("retries", 10), e("remediateLastFailure", false)})}
	r.Add(repo, dir+"/helm-release.yaml", yamlFile(render.Map{
		e("apiVersion", "helm.toolkit.fluxcd.io/v2"), e("kind", "HelmRelease"),
		e("metadata", render.Map{e("name", "tunnelport"), e("namespace", fluxNamespace)}),
		e("spec", render.Map{
			e("releaseName", "tunnelport"),
			e("chartRef", render.Map{e("kind", "OCIRepository"), e("name", "tunnelport"), e("namespace", fluxNamespace)}),
			e("interval", "10m"), e("targetNamespace", platformNamespace), e("timeout", "10m"),
			e("install", remediation), e("upgrade", remediation),
			e("values", render.Map{
				// The platform's pods pull through node-level registry access; the chart's default pull Secret does not exist here.
				e("imagePullSecret", ""),
				// Where the trust-bundle Secret and ServiceAccount are created; the trust-bundle token admits exactly this ServiceAccount.
				e("installNamespace", platformNamespace),
				e("teleport", render.Map{e("clusterName", in.Teleport.ClusterName), e("proxyAddr", in.Teleport.ProxyAddr)}),
				// Mimir loads a rule only with its tenant label.
				e("monitoring", render.Map{e("prometheusRule", render.Map{e("labels", render.Map{e("observability.giantswarm.io/tenant", "giantswarm")})})}),
				e("trustBundle", render.Map{e("enabled", true), e("secretName", spiffeBundle), e("tokenName", trustBundleTokenName(in.Installation.Name))}),
			}),
		}),
	}))
}

func (in *Input) remoteApps(r *render.Result, repo render.Repository, dir string) {
	var docs [][]byte
	for _, t := range in.Installation.Federation.Targets {
		if !t.Private {
			continue
		}
		for _, app := range t.tunnelledApps() {
			spec := render.Map{e("appName", t.appName(app.name)), e("port", app.port), e("tokenName", t.tokenName(app.name, in.Installation.Name))}
			if app.replicas > 0 {
				spec = append(spec, e("replicas", app.replicas))
			}
			if app.probe != "" {
				spec = append(spec, e("probe", render.Map{e("path", app.probe)}))
			}
			docs = append(docs, render.MustYAML(render.Map{
				e("apiVersion", "access.giantswarm.io/v1alpha1"), e("kind", "RemoteApp"),
				e("metadata", render.Map{e("name", t.appName(app.name)), e("namespace", platformNamespace)}),
				e("spec", spec),
			}))
		}
	}
	header := fileHeader + "# One RemoteApp per tunnelled app of every private target: a tbot + ghostunnel Deployment and a\n" +
		"# Service named <app>-<target> on :" + tunnelPort + ", TLS terminated with the app's SVID. spec.port is the\n" +
		"# tunnel's loopback port; the upstream port is the Teleport app's, advertised by the target. A target\n" +
		"# that runs the agent platform, or whose agent platform the portal proxies, is also tunnelled to its\n" +
		"# agentgateway.\n"
	for _, t := range in.Installation.Federation.Targets {
		if t.BrowseOnly {
			header += "# " + t.Installation + " is browse-only (policy federation.browseOnly): no MCP server or agentgateway tunnel.\n"
		}
	}
	r.Add(repo, dir+"/remoteapps.yaml", render.File{Content: append([]byte(header), bytes.Join(docs, []byte("---\n"))...)})
}

func (in *Input) federationExtras(r *render.Result, repo render.Repository, platformDir string, resources []string) {
	const name = "agent-platform-federation"
	r.Add(repo, platformDir+"/federation/kustomization.yaml", render.File{Content: kustomization(resources...)})
	r.Add(repo, platformDir+"/federation-kustomization.yaml", yamlFile(render.Map{
		e("apiVersion", "kustomize.toolkit.fluxcd.io/v1"),
		e("kind", "Kustomization"),
		e("metadata", render.Map{e("name", name), e("namespace", fluxNamespace)}),
		e("spec", render.Map{
			e("interval", "10m"), e("path", "./"+platformDir+"/federation"), e("prune", true), e("deletionPolicy", "Orphan"),
			e("sourceRef", render.Map{e("kind", "GitRepository"), e("name", "management-clusters-fleet"), e("namespace", fluxNamespace)}),
			e("decryption", render.Map{e("provider", "sops"), e("secretRef", render.Map{e("name", "sops-keys")})}),
		}),
	}))
}
