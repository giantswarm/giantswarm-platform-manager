// Package agentplatform is the agent-platform capability definition over the
// render library: an installation's record and its one choice
// (definitions/agent-platform/schema.json) in, the files of its configs and
// management-clusters repositories out, with the probes of the running
// installation and the customer's actions as data.
//
// It renders a public or private installation's own platform: the
// agent-platform configmap patch with the components the fleet policy gives
// its organisation, the dex-app configmap patch with every Dex client as a
// plaintext entry referencing a Secret, the extras/agent-platform tree, the
// extras of the installation's own MCP servers and the platform's section of
// the organisation's developer portal; and the hub side of federation: the
// broker and identity provider per target, the targets' MCP servers, the
// credentials Secrets and, for a private target, the tunnel on the hub
// (hub.go) with the hub's entries of teleport-fleet's tunnelport values
// (teleport.go).
package agentplatform

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// Render turns an installation's record and choices into its fileset. raw
// is the decoded input document (map[string]any at the top, as a YAML or
// JSON decoder returns it); secrets carries the values the person supplies,
// by field name — the Slack app's credentials where the gateway runs, the
// chat's Anthropic API key where the portal runs the chat, nothing else.
// Everything else the platform needs is a placeholder the commit step
// generates, except the model key, which nobody supplies: kagent references
// the Secret by name and the person creates it (CustomerActions). The mode
// takes no part: this definition has no required person input a document
// can lack.
func Render(raw any, secrets map[string]string, _ render.Mode) (*render.Result, error) {
	in, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	if err := in.check(secrets); err != nil {
		return nil, err
	}
	return in.render(secrets)
}

func (in *Input) render(secrets map[string]string) (*render.Result, error) {
	name := in.Installation.Name
	configs := render.Repository("giantswarm/" + in.Installation.Customer + "-configs")
	clusters := render.Repository("giantswarm/" + in.Installation.Customer + "-management-clusters")
	apps := "installations/" + name + "/apps/"
	extras := "management-clusters/" + name + "/extras/"

	r := &render.Result{}
	configmap := yamlFile(in.configmapPatch())
	// The portal's client id looks like a credential to a secret scanner; it is a public identifier.
	configmap.Content = render.LineComment(configmap.Content, "oidc-extra-audience", "gitleaks:allow")
	r.Add(configs, apps+"agent-platform/configmap-values.yaml.patch", configmap)
	r.Add(configs, apps+"dex-app/configmap-values.yaml.patch", yamlFile(in.dexPatch()))
	if in.selectsLine {
		// The record is the installation's own file: the plan edits this key into it and keeps the rest.
		r.Add(configs, render.RecordPath(name), render.File{Content: []byte(in.recordSelection())})
	}
	platformDir := extras + "agent-platform"
	federationResources := in.platformExtras(r, clusters, platformDir, secrets)
	in.federationExtras(r, clusters, platformDir, federationResources)
	r.Include(clusters, extras+"kustomization.yaml", "./agent-platform/")
	for _, s := range servers {
		s.Extras(r, clusters, extras+s.Name, in.serverOptions())
		r.Include(clusters, extras+"kustomization.yaml", "./"+s.Name+"/")
	}
	if host := in.portalHost(); host != "" {
		backstage := "management-clusters/" + host + "/extras/backstage/"
		in.portalFiles(r, clusters, backstage+portalDir, secrets)
		r.IncludeComponent(clusters, backstage+"kustomization.yaml", render.PortalPlatformComponent())
	}
	in.tunnelValues(r)
	r.Probes = in.probes()
	r.Actions = in.actions()
	r.WithoutPairs = func(names []string) (*render.Result, error) {
		filtered := *in
		federation := &filtered.Installation.Federation
		federation.Hubs = slices.DeleteFunc(slices.Clone(federation.Hubs), func(hub string) bool {
			return slices.Contains(names, render.ExchangeSecretName(in.exchange().Client(hub)))
		})
		federation.Targets = slices.DeleteFunc(slices.Clone(federation.Targets), func(target Target) bool {
			return slices.Contains(names, exchangeSecretName(in.hubClient(target)))
		})
		filtered.withoutLogins = nil
		for _, t := range federation.Targets {
			if slices.Contains(names, render.FederationSecretName(in.Installation.Name, t.Installation)) {
				filtered.withoutLogins = append(filtered.withoutLogins, t.Installation)
			}
		}
		filtered.HubConnectors = slices.DeleteFunc(slices.Clone(in.HubConnectors), func(c render.FederatedConnector) bool {
			return slices.Contains(names, render.FederationSecretName(c.Hub.Hub, in.Installation.Name))
		})
		return filtered.render(secrets)
	}
	return r, nil
}

func yamlFile(v any) render.File {
	return render.File{Content: append([]byte(fileHeader), render.MustYAML(v)...)}
}

func e(key string, value any) render.Entry { return render.Entry{Key: key, Value: value} }

// host is a platform hostname on the installation's base domain.
func (in *Input) host(component string) string {
	return component + "." + in.Installation.BaseDomain
}

// kagentRedirectURI is where Dex sends the kagent UI's login back to: its
// oauth2-proxy's callback.
func (in *Input) kagentRedirectURI() string {
	return "https://" + in.host("kagent") + "/oauth2/callback"
}

// hasPortal says whether a developer portal signs people in on this installation.
func (in *Input) hasPortal() bool { return len(in.Installation.Portals) > 0 }

// portalClient says whether the render adds the portals' Dex client
// (backstage): a portal signs people in here and the client's Secret is on
// record — the customer-portal definition renders it, this one references
// it. Without the Secret, Dex's rollout would stall on the missing mount.
func (in *Input) portalClient() bool { return in.hasPortal() && in.Installation.PortalClientSecret }

// audiences are the Dex client ids whose tokens the platform accepts as
// bearer tokens: the authenticator, the kagent UI's client when it runs, and
// the portals' (portalAudiences).
func (in *Input) audiences() []string {
	a := []string{authenticatorClient}
	if in.kagent() {
		a = append(a, "kagent")
	}
	for _, id := range in.portalAudiences() {
		if !slices.Contains(a, id) {
			a = append(a, id)
		}
	}
	return a
}

// musterAudiences are the Dex client ids whose tokens muster accepts: the
// platform's (audiences), then every registered confidential client's, each
// once — the client signs a person in at Dex and calls muster with the token.
func (in *Input) musterAudiences() []string {
	a := in.audiences()
	for _, c := range in.confidentialClients() {
		if !slices.Contains(a, c.ClientID) {
			a = append(a, c.ClientID)
		}
	}
	return a
}

// portalAudiences are the Dex client ids the platform trusts for the
// portals, each once — the same set wherever a portal's token is accepted:
// the id of the installation's own portal's client where its Dex patch
// carries it, then the definition's client (backstage) when a portal signs
// people in here. A portal forwards tokens with the id of the client it
// signed in through, whatever it is named. A portal's client id is its
// host's: a client of the host's Dex, whose tokens no other installation's
// Dex issues, so it is never trusted on another installation. An id the
// installation trusts besides is not the definition's to render: the plan
// keeps it in the list it is on record in. An installation nobody lists
// renders none.
func (in *Input) portalAudiences() []string {
	var ids []string
	add := func(id string) {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, p := range in.Installation.Portals {
		if p.Installation == in.Installation.Name {
			add(p.ClientID)
		}
	}
	if in.portalClient() {
		add(render.PortalDexClientID)
	}
	return ids
}

// The meta chart's serving slice (4.44.0 and later): the llm-d control plane's
// components and the values the slice sets.
const (
	servingRuntimeClass = "nvidia"
)

var servingComponents = []string{"kserve-llmisvc-crd", "kserve-llmisvc-resources", "kserve-runtime-configs", "modelServing"}

// mcpBackends is the person's networkPolicy.mcpBackends in the chart's
// shape, by key and each map's labels in key order, so a render with the
// choice unchanged reproduces the patch on record.
func (in *Input) mcpBackends() render.Map {
	var m render.Map
	for _, key := range slices.Sorted(maps.Keys(in.MCPBackends)) {
		b := in.MCPBackends[key]
		entry := render.Map{e("namespace", b.Namespace), e("ports", b.Ports)}
		if len(b.PodSelector) > 0 {
			entry = append(entry, e("podSelector", labels(b.PodSelector)))
		}
		if b.Metrics != nil {
			entry = append(entry, e("metrics", *b.Metrics))
		}
		if len(b.AdditionalPeers) > 0 {
			peers := make([]render.Map, 0, len(b.AdditionalPeers))
			for _, p := range b.AdditionalPeers {
				peers = append(peers, render.Map{e("namespace", p.Namespace), e("matchLabels", labels(p.MatchLabels))})
			}
			entry = append(entry, e("additionalPeers", peers))
		}
		m = append(m, e(key, entry))
	}
	return m
}

// llmRouting is the meta chart's llmRouting block: the listener on, and the
// person's rate limits under the comment above them where any are chosen.
func (in *Input) llmRouting() render.Map {
	m := render.Map{e("enabled", true)}
	if len(in.LLMRateLimits) == 0 {
		return m
	}
	limits := make([]render.Map, 0, len(in.LLMRateLimits))
	for _, l := range in.LLMRateLimits {
		var entry render.Map
		if l.Tokens != nil {
			entry = append(entry, e("tokens", *l.Tokens))
		}
		if l.Requests != nil {
			entry = append(entry, e("requests", *l.Requests))
		}
		entry = append(entry, e("unit", l.Unit))
		if l.Burst != nil {
			entry = append(entry, e("burst", *l.Burst))
		}
		if l.Key != "" {
			entry = append(entry, e("key", l.Key))
		}
		limits = append(limits, entry)
	}
	return append(m, render.Entry{Key: "rateLimits", Value: limits, Comment: orGeneric(in.LLMRateLimitsComment, "The LLM listener's rate limits: the input\nllmRouting.rateLimits, read back so a reconcile keeps them.")})
}

// labels is a label map in key order.
func labels(l map[string]string) render.Map {
	var m render.Map
	for _, k := range slices.Sorted(maps.Keys(l)) {
		m = append(m, e(k, l[k]))
	}
	return m
}

// configmapPatch is installations/<name>/apps/agent-platform/configmap-values.yaml.patch,
// merged by konfigure over the shared template: only what deviates per installation.
func (in *Input) configmapPatch() render.Map {
	var m render.Map
	m = append(m, e("global", render.Map{e("domain", in.Installation.BaseDomain)}))
	if in.ReleaseCandidates {
		m = append(m, e("gitops", render.Map{e("prereleases", true)}))
	}

	components := render.Map{e("kagent", render.Map{e("enabled", in.kagent())}),
		e("agent-manager", render.Map{e("enabled", in.agentManager())})}
	components = in.componentToggles(components)
	if in.credentialAPI() {
		components = append(components, e(componentCredentialAPI, render.Map{e("enabled", true)}))
	}
	if in.DefaultAgent.disabled() {
		components = append(components, e(componentDefaultAgent, render.Map{e("enabled", false)}))
	}
	if in.ModelServing {
		for _, c := range servingComponents {
			components = append(components, e(c, render.Map{e("enabled", true)}))
		}
	}
	if in.musterRevision() {
		components = in.musterRevisionRefs(components)
		if in.kagent() {
			components = kagentRevisionRefs(components)
		}
	}
	if in.credentialAPI() {
		components = withValuesFromRefs(components, componentValkey, credentialAPIValkeyRefs())
		components = withValuesFromRefs(components, componentCredentialAPI, revisionRefs(credentialAPIRevisionSecret, credentialAPIRevisionAnnotation))
	}
	if in.skillManager() {
		components = withValuesFromRefs(components, componentValkey, managerValkeyRefs(componentSkillManager, skillManagerValkeySecret))
		components = withValuesFromRefs(components, componentSkillManager, revisionRefs(skillManagerValkeySecret, "podAnnotations.skill-manager-valkey-revision"))
	}
	if in.ModelManagerOAuthSignIn {
		components = withValuesFromRefs(components, componentValkey, managerValkeyRefs(componentModelManager, modelManagerValkeySecret))
		components = withValuesFromRefs(components, componentModelManager, revisionRefs(modelManagerValkeySecret, "podAnnotations.model-manager-valkey-revision"))
	}
	if in.workspaceGitHubEnabled() {
		components = withValuesFromRefs(components, componentValkey, workspaceValkeyRefs())
		m = append(m, e(workspaceManager, in.workspaceManagerValues()))
	}
	if in.WorkspacesEnabled != nil {
		m = append(m, e("workspaces", render.Map{e("enabled", *in.WorkspacesEnabled)}))
	}
	components = in.componentHolds(components)
	m = append(m, e("components", components))

	if in.kagent() {
		m = append(m, e("postgres", render.Map{e("enabled", true)}), e("llmRouting", in.llmRouting()), e("kagent", in.kagentValues()))
	}
	if in.ModelServing {
		m = append(m, e("modelServing", render.Map{
			e("serving", render.Map{e("runtimeClassName", servingRuntimeClass)}),
			e("modelsGateway", render.Map{e("enabled", true),
				e("tls", render.Map{e("issuerRef", render.Map{e("name", in.Installation.ClusterIssuer)})})}),
		}))
	}
	m = append(m, e("muster", in.musterValues()))
	if in.inlineApproval() {
		// The portal runs as a release of its own; its client is named here so
		// the meta chart takes it as muster's trusted client (inlineapproval.go).
		m = append(m, e("backstage", render.Map{e("oidcClientId", in.inlineApprovalClient())}))
	}
	targets := in.Installation.Federation.Targets
	var mcps render.Map
	if len(targets) > 0 {
		mcps = append(mcps, e("identityProviders", in.identityProviders()), e("mcpServers", in.hubServerRegistrations()))
	}
	if in.edgeJWTProvider() || in.agentManagerRoute() {
		// The agentgateway controller fetches the in-cluster Dex's keys for
		// the edge's provider and for agent-manager's route alike.
		m = append(m, e("gateway", render.Map{e("jwksEgress", render.Map{e("enabled", true)})}))
	}
	if in.edgeJWTProvider() {
		m = append(m, e("extraObjects", []render.Map{in.dexJWKSReferenceGrant()}))
		mcps = append(mcps, e("agentgateway", render.Map{e("jwt", render.Map{e("extraProviders", []render.Map{in.portalJWTProvider()})})}))
	}
	if len(mcps) > 0 {
		m = append(m, e("agent-platform-mcps", mcps))
	}
	m = in.componentValues(m)
	if mc := in.DefaultAgent.ModelConfig; mc != "" {
		m = append(m, e("defaultAgent", render.Map{e("modelConfig", mc)}))
	}
	if len(in.SkillManagerSources) > 0 {
		m = append(m, e("skillManager", render.Map{e("sources", in.SkillManagerSources)}))
	}
	skillManager := in.skillManagerOAuthValues()
	if in.SkillManagerAppSecret != "" || in.SkillManagerTokenExchange || in.skillManagerGitHubClient.ClientID != "" {
		github := render.Map{}
		if in.SkillManagerAppSecret != "" {
			github = append(github, e("app", render.Map{e("secretName", in.SkillManagerAppSecret)}))
		}
		if in.SkillManagerTokenExchange {
			github = append(github, in.managerGrantValues(componentSkillManager)...)
		} else if in.skillManagerGitHubClient.ClientID != "" {
			github = append(github, e("enabled", true))
		}
		if app := in.skillManagerGitHubClient; app.ClientID != "" {
			github = append(github, e("oauth", render.Map{e("client", app.values())}))
		}
		skillManager = append(skillManager, e("github", github))
	}
	if len(skillManager) > 0 {
		m = append(m, e(componentSkillManager, skillManager))
	}
	m = in.organizationsValues(m)
	m = in.changeOverValues(m)
	m = in.credentialAPIValues(m)
	m = in.platformTenantValues(m)
	m = in.governanceValues(m)
	if len(in.MCPBackends) > 0 {
		m = append(m, e("networkPolicy", render.Map{e("mcpBackends", in.mcpBackends())}))
	}
	if in.singletonsOnDemand() {
		// The on-demand pool's nodes carry a soft taint; Karpenter sizes a new
		// node for a pod that does not tolerate it without the pod's soft
		// scheduling rules. A toleration only admits: where no node carries
		// the taint it changes nothing.
		m = append(m, e("scheduling", render.Map{e("singletons", render.Map{
			e("nodeSelector", render.Map{e(karpenterCapacityType, capacityOnDemand)}),
			e("tolerations", []render.Map{{e("key", onDemandTaint), e("operator", "Exists")}}),
		})}))
	}
	users := render.Map{e("default", render.Map{e("passwordKey", "valkey-password")})}
	if in.credentialAPI() {
		// No password here: the Valkey HelmRelease reads it from
		// credentialAPIValkeySecret (credentialAPIValkeyRefs), and Flux lets
		// spec.values win over valuesFrom.
		users = append(users, e(credentialAPIValkeyUser, render.Map{e("permissions", credentialAPIValkeyPermissions)}))
	}
	if in.skillManager() {
		users = append(users, e(skillManagerValkeyUser, render.Map{e("permissions", "resetchannels -@all")}))
	}
	if in.ModelManagerOAuthSignIn {
		users = append(users, e(componentModelManager, render.Map{e("permissions", "resetchannels -@all")}))
	}
	if in.workspaceGitHubEnabled() {
		users = append(users, e(workspaceManager, render.Map{e("permissions", "resetchannels -@all")}))
	}
	m = append(m, e("valkey", render.Map{e("valkey", render.Map{e("auth", render.Map{
		e("usersExistingSecret", valkeySecret),
		e("aclUsers", users),
	})})}))
	return m
}

// The label Karpenter puts a node's capacity type in, and its on-demand value.
const karpenterCapacityType, capacityOnDemand = "karpenter.sh/capacity-type", "on-demand"

// onDemandTaint is the taint of the on-demand NodePool's nodes.
const onDemandTaint = "giantswarm.io/on-demand"

// singletonsOnDemand says whether the stateful singletons are pinned to
// Karpenter's on-demand capacity (scheduling.singletonsCapacity).
func (in *Input) singletonsOnDemand() bool {
	return in.SingletonsCapacity == capacityOnDemand
}

// edgeJWTProvider says whether the edge accepts the portals' Dex ID token: a
// portal's chat forwards the signed-in person's token to the edge on /mcp,
// which on the 4 chart line validates it against a JWT provider of its own
// (the 3 line's edge forwards the bearer untouched).
func (in *Input) edgeJWTProvider() bool {
	return in.Installation.ChartLine == lineFour && len(in.portalAudiences()) > 0
}

// dexService is the in-cluster Dex Service the edge fetches the JWKS from,
// on dexServicePort at dexJWKSPath.
const (
	dexService, dexServicePort = "dex", 5556
	dexJWKSPath                = "/keys"
)

// dexJWKSReferenceGrant lets the edge's AgentgatewayPolicy in the platform's
// namespace reference the Dex Service in Dex's namespace for the JWKS fetch.
func (in *Input) dexJWKSReferenceGrant() render.Map {
	return render.Map{
		e("apiVersion", "gateway.networking.k8s.io/v1beta1"), e("kind", "ReferenceGrant"),
		e("metadata", render.Map{e("name", "agentgateway-jwks-dex"), e("namespace", dexNamespace)}),
		e("spec", render.Map{
			e("from", []render.Map{{e("group", "agentgateway.dev"), e("kind", "AgentgatewayPolicy"), e("namespace", platformNamespace)}}),
			e("to", []render.Map{{e("group", ""), e("kind", "Service"), e("name", dexService)}}),
		}),
	}
}

// portalJWTProvider is the edge's JWT provider for the portals' ID tokens:
// the installation's Dex as issuer, the portals' clients as audiences, the
// JWKS fetched in-cluster from the Dex Service.
func (in *Input) portalJWTProvider() render.Map {
	return render.Map{
		e("issuer", "https://"+in.host("dex")),
		e("audiences", in.portalAudiences()),
		e("jwks", render.Map{e("remote", render.Map{
			e("backendRef", render.Map{e("name", dexService), e("namespace", dexNamespace), e("port", dexServicePort)}),
			e("jwksPath", dexJWKSPath), e("cacheDuration", "5m"),
		})}),
	}
}

// kagentModelMaxTokens caps the output of one call of kagent's default
// ModelConfig. kagent's own default, 8192, is shared by the model's adaptive
// thinking and its visible answer, so a long investigation's answer is cut
// mid-sentence once the thinking has used most of it; 32000 is about six
// times the largest complete call observed on the fleet and bounds a runaway
// call to roughly 6.5 minutes and $0.32. The bound follows from how the
// platform calls the model — the same agents through the same edge on every
// installation — so it is the definition's, not an installation's choice and
// not the shared defaults', which carry the default model.
const kagentModelMaxTokens = 32000

// kagentValues is the kagent section: the UI's oauth2-proxy with its
// credentials Secret and the audiences it accepts, the controller's trusted
// audiences (controllerAudiences) and its session idle TTL where the person
// chose one (sessions.idleTTL), and, where the meta
// chart still takes it (declaresModels), the model provider wired through the
// edge to the key Secret the installation creates (modelKeySecret; no file is
// rendered for it) with the output cap of a call. From modelFreeChart on the
// installation's models are ModelConfig objects under extras.
func (in *Input) kagentValues() render.Map {
	var m render.Map
	if in.declaresModels() {
		m = append(m, e("providers", render.Map{e("anthropic", render.Map{
			e("apiKeySecretRef", modelKeySecret),
			e("config", render.Map{
				e("baseUrl", "http://agentgateway.agent-platform.svc:8081"),
				e("maxTokens", kagentModelMaxTokens),
			}),
		})}))
	}
	m = append(m, e("oauth2-proxy", render.Map{
		e("config", render.Map{e("existingSecret", kagentOAuth2ProxySecret)}),
		e("extraArgs", render.Map{e("oidc-extra-audience", strings.Join(in.audiences(), ","))}),
	}))
	var controller render.Map
	if in.SessionIdleTTL != "" {
		controller = append(controller, e("sessionIdleTTL", in.SessionIdleTTL))
	}
	controller = append(controller, e("auth", render.Map{e("audiences", in.controllerAudiences())}))
	return append(m, e("controller", controller))
}

// controllerAudiences are the clients whose people's tokens the kagent
// controller accepts, which the meta chart also gives its route's JWT policy:
// muster's clients (musterClientIDs), the authenticator (a portal calls every installation but
// its host with a token muster's exchange broker mints for it) and the
// portals' (portalAudiences), each once. The kagent UI's client is not
// among them: nothing calls the controller through the UI. The list replaces
// the shared defaults' whole, so it repeats their entries.
func (in *Input) controllerAudiences() []string {
	a := append(in.musterClientIDs(), authenticatorClient)
	for _, id := range in.portalAudiences() {
		if !slices.Contains(a, id) {
			a = append(a, id)
		}
	}
	return a
}

// musterClientIDs are the Dex client ids muster signs people in through: the
// record's, and the readable muster that every installation's record moves
// to, each once. A list that trusts muster's tokens trusts both, so the
// record's id changes without a window in which the new id's tokens are
// refused.
func (in *Input) musterClientIDs() []string {
	if in.Installation.MusterClientID == componentMuster {
		return []string{componentMuster}
	}
	return []string{in.Installation.MusterClientID, componentMuster}
}

// postLoginRedirectAllowlist is where muster may send the browser after a
// connector sign-in, where the gateway's on-behalf-of connectors run: the
// agentgateway completion landing and every portal that signs people in here.
func (in *Input) postLoginRedirectAllowlist() []string {
	list := []string{"https://" + in.host("agentgateway") + "/connectors/complete"}
	for _, p := range in.Installation.Portals {
		list = append(list, "https://"+p.Domain+"/")
	}
	return list
}

func (in *Input) musterValues() render.Map {
	server := render.Map{
		e("existingSecret", musterOAuthSecret),
		e("storage", render.Map{e("valkey", render.Map{e("existingSecret", valkeySecret)})}),
	}
	dex := render.Map{}
	if in.IdentityCheckConnectors != nil {
		dex = append(dex, e("identityCheckConnectors", in.IdentityCheckConnectors))
	}
	if in.Installation.Private && in.klausGateway() {
		base := "https://" + in.host("agentgateway")
		client := render.ClientMetadata{ClientID: base + "/auth/slack/client.json", ClientName: "klaus-gateway", ClientURI: "https://github.com/giantswarm/klaus-gateway", RedirectURIs: []string{base + "/auth/slack/callback"}}
		server = append(server, e("preRegisteredClientMetadata", []render.Map{client.Map()}))
	}
	if len(dex) > 0 {
		server = append(server, e("dex", dex))
	}
	if in.Installation.Private {
		server = append(server,
			e("allowPrivateIPClientMetadataHosts", []string{in.host("agentgateway")}),
			e("allowPrivateIPRedirectURIs", true))
	}
	server = append(server, e("trustedAudiences", in.musterAudiences()))
	if in.portalGitHub() || in.hasManagerGrantExchange() {
		server = append(server, e("trustedIssuers", in.trustedIssuers()))
	}
	if uris := in.clientRedirectURIs(); len(uris) > 0 {
		server = append(server, e("trustedPublicRegistrationRedirectURIs", uris))
	}
	if in.brokers() {
		server = append(server, e("tokenExchangeBroker", in.brokerValues()))
	}
	oauth := render.Map{}
	mcpClient := render.Map{}
	if in.hasManagerGrantExchange() {
		mcpClient = append(mcpClient, e("enabled", true))
	}
	if in.klausGateway() && in.Gateway.OBO.Connectors {
		mcpClient = append(mcpClient, e("postLoginRedirectAllowlist", in.postLoginRedirectAllowlist()))
	}
	if in.registeredExchange() {
		mcpClient = append(mcpClient, e("tokenExchange", render.Map{e("allowPrivateIP", true)}))
	}
	if len(mcpClient) > 0 {
		oauth = append(oauth, e("mcpClient", mcpClient))
	}
	oauth = append(oauth, e("server", server))
	muster := render.Map{}
	var providerApps []render.Map
	if in.AgentManagerTokenExchange {
		providerApps = append(providerApps, agentManagerProviderApp())
	}
	for _, grant := range in.additionalManagerGrants() {
		providerApps = append(providerApps, grant.providerApp())
	}
	if len(providerApps) > 0 {
		muster = append(muster, e("providerApps", providerApps))
	}
	if in.hasPrivateTarget() {
		muster = append(muster, e("extraCaFile", extraCaFile()))
	}
	if in.inlineApproval() {
		muster = append(muster, e("approval", in.musterApproval()))
	}
	if outbound := in.privateHostsValues(); outbound != nil {
		muster = append(muster, e("outbound", outbound))
	}
	if in.MusterSessionCatalogueTTL != "" {
		muster = append(muster, e("aggregator", render.Map{e("sessionCatalogueTTL", in.MusterSessionCatalogueTTL)}))
	}
	out := render.Map{e("muster", append(muster, e("oauth", oauth)))}
	rbac := in.connectorAdmins()
	comment := "Giant Swarm's connector admins and workflow editors: the admin groups\nbound to muster's mcpserver-editor and workflow-editor Roles (the meta chart\nappends the platform team)."
	if in.inlineApproval() {
		rbac = append(rbac, e("approvalDecider", in.approvalDecider()))
		comment += "\nThe portal's ServiceAccount, bound to muster-approval-decider: muster takes\na person's inline approval decision only with its token beside theirs."
	}
	if rbac != nil {
		out = append(out, render.Entry{Key: "rbac", Value: rbac, Comment: comment})
	}
	return out
}

// dexClientRef is the referenced-Secret form of a Dex client secret.
func dexClientRef(component string) render.Map { return render.DexClientSecretRef(component) }

// generated is a SecretKey whose value the commit step generates for this
// installation alone: the name carries the installation, because the commit
// step draws one value per name across every file of a pull request and a
// wave commits several installations of one organisation into one — no client
// secret is ever shared between installations.
func (in *Input) generated(key, base string, kind render.GeneratedKind, length int) render.SecretKey {
	return render.GeneratedKey(key, in.generatedName(base), kind, length)
}

// generatedName names a generated value of this installation.
func (in *Input) generatedName(base string) string { return in.Installation.Name + "-" + base }

// exchange is the Dex side of the token exchange on this installation: the
// hubs that broker into it and the registry's hub by name
// (installation.federation.registryHub), the same shape the
// cluster-mcp-servers definition renders it from on an installation without
// the platform (render.ExchangeTarget).
func (in *Input) exchange() render.ExchangeTarget {
	fed := in.Installation.Federation
	return render.ExchangeTarget{Installation: in.Installation.Name, Hubs: fed.Hubs, RegistryHub: fed.RegistryHub, Connectors: fed.Connectors}
}

// targetClient is the id of the token-exchange client hub uses in this
// installation's Dex (tokenExchangeClient): the fleet's plain id for the
// registry's hub, installation.federation.registryHub, the hub's name in it
// for every other hub.
func (in *Input) targetClient(hub string) string { return in.exchange().Client(hub) }

// portalDexClient is the one Dex client every portal signs in through: the
// customer-portal definition's client, with a redirect URI per portal. Its
// Secret in Dex's namespace, dex-client-backstage, is the portal's: the
// customer-portal definition renders it into the portal's directory, a
// hand-kept portal keeps it by hand. This definition references it by name
// and renders no file for it, so no Secret is declared by two definitions.
func (in *Input) portalDexClient() render.Map {
	uris := make([]string, 0, len(in.Installation.Portals))
	for _, p := range in.Installation.Portals {
		uris = append(uris, render.PortalRedirectURI(p.Domain, in.Installation.Name))
	}
	return render.Map{e("id", render.PortalDexClientID), e("name", render.PortalDexClientName),
		e("redirectURIs", uris), e("secretRef", dexClientRef(render.PortalDexClientID))}
}

// dexPatch is installations/<name>/apps/dex-app/configmap-values.yaml.patch:
// the platform's clients in plaintext, every secret a reference to a Secret
// in Dex's namespace, and the connectors of the hubs that broker into the
// installation (render.FederatedConnectors) under their owner, among the
// installation's own connectors there, which the plan keeps. Clients and
// connectors are maps keyed by id, so other values sources' entries merge
// with them.
// It never touches the encrypted secret patch. The patch is one file with
// one owner: on an installation with the platform enabled this definition
// owns it, so the portals' client is carried here, the entry the
// customer-portal definition renders on an installation without the
// platform, with every portal's redirect URI. The platform's client, the
// chart's built-in muster, carries the one redirect URI the template sets.
func (in *Input) dexPatch() render.Map {
	static := render.Map{e("muster", render.Map{e("clientSecretRef", dexClientRef("muster"))})}
	for _, s := range servers {
		if s.DexSecretRef {
			static = append(static, e(s.DexClient, s.DexClientRef()))
		}
	}
	// The portals' clients are trusted peers of the authenticator: a portal
	// asks Dex for the cluster tokens (audience:server:client_id) through the
	// client it signed in with, so the peer is that client's id.
	peers := append(in.portalAudiences(), in.exchange().TrustedPeers()...)
	if in.credentialAPI() {
		// credential-api asks for the person's Kubernetes token in its own sign-in.
		peers = append(peers, componentCredentialAPI)
	}
	if in.ModelManagerOAuthSignIn {
		peers = append(peers, componentModelManager)
	}
	if len(peers) > 0 {
		static = append(static, e("dexK8SAuthenticator", render.Map{e("trustedPeers", peers)}))
	}
	var extra []render.Map
	if in.kagent() {
		extra = append(extra, render.Map{e("id", "kagent"), e("name", "kagent-ui"),
			e("secretRef", dexClientRef("kagent")),
			e("redirectURIs", []string{in.kagentRedirectURI()})})
	}
	if in.portalClient() {
		extra = append(extra, in.portalDexClient())
	}
	if in.skillManager() {
		extra = append(extra, in.skillManagerDexClientEntry())
	}
	if in.ModelManagerOAuthSignIn {
		issuer := "https://" + in.host(componentModelManager)
		redirectURIs := []string{issuer + "/oauth/callback"}
		if in.modelManagerGitHubClient.ClientID != "" {
			redirectURIs = append(redirectURIs, issuer+"/connect/github")
		}
		extra = append(extra, render.Map{
			e("id", componentModelManager), e("name", componentModelManager),
			e("secretRef", dexClientRef(componentModelManager)),
			e("redirectURIs", redirectURIs),
		})
	}
	if in.workspaceGitHubEnabled() {
		extra = append(extra, in.workspaceDexClientEntry())
	}
	if in.credentialAPI() {
		extra = append(extra, render.Map{e("id", componentCredentialAPI), e("name", componentCredentialAPI),
			e("secretRef", dexClientRef(componentCredentialAPI)),
			e("redirectURIs", []string{in.credentialAPIRedirectURI()}),
			e("grantTypes", credentialAPIGrants())})
	}
	extra = append(extra, in.exchange().DexClients()...)
	for _, t := range in.federationLogins() {
		extra = append(extra, render.HubFederationClient(t.Installation, t.BaseDomain))
	}
	for _, c := range in.confidentialClients() {
		extra = append(extra, confidentialDexClient(c))
	}
	oidc := render.Map{e("staticClients", static)}
	if len(extra) > 0 {
		oidc = append(oidc, e("extraStaticClients", render.ClientsByID(extra)))
	}
	oidc = append(oidc, render.ConnectorsByOwner(in.HubConnectors, in.Installation.Name, in.Installation.BaseDomain)...)
	patch := render.Map{e("oidc", oidc)}
	if in.A2AEntry.Enabled {
		in.a2aDexPatch(&patch)
	}
	if mounts := render.TunnelDexValues(in.HubConnectors); mounts != nil {
		patch = append(patch, e("dex", mounts))
	}
	return patch
}

// musterRevision says whether the installation's meta chart hands muster's
// credentials consumers the credentials revision: the 4 line renders a
// child's valuesFromRefs, the 3 line has no such knob, so there the Secrets
// stay as they are (no revision key, no revision Secret) and a rotation still
// needs a hand-run restart of every consumer (musterConsumers).
func (in *Input) musterRevision() bool { return in.Installation.ChartLine != lineThree }

// musterConsumer is a child of the meta chart whose pods read a value of
// muster's credentials Secrets (musterOAuthSecret, valkeySecret) once,
// at container start: its component in the meta chart, the Deployment its
// pods run under in the platform's namespace or, for a Deployment whose name
// differs between meta chart releases, the label selector of its pods, the
// chart values its
// HelmRelease reads the credentials revision into, and whether it runs on the
// installation. A rotation restarts every consumer that runs, and the runtime
// feature reads each one's Deployment Available, or, for a consumer with pods,
// that every pod the label selector matches runs.
type musterConsumer struct {
	component  string
	deployment string
	pods       string
	revision   []string
	runs       func(*Input) bool
}

// valkeyPods selects the platform Valkey's pods by the labels its chart gives
// them, which stay when the meta chart renames its Deployment from
// muster-valkey to valkey (giantswarm/giantswarm#39636).
const valkeyPods = "app.kubernetes.io/name=valkey,app.kubernetes.io/instance=valkey"

// musterConsumers are the workloads that read muster's credentials: muster
// (the OAuth Secret and the Valkey password), its Valkey (the password its
// default user authenticates with), the chat gateway where it runs (its
// routing store is muster's Valkey, KLAUS_GATEWAY_VALKEY_PASSWORD), and the
// managers, whose OAuth resource servers take the platform client's secret
// from the Secret global.identity names (DEX_CLIENT_SECRET): the agent-manager
// and the cluster-manager where the policy runs them, the model-manager
// wherever the 4 line runs (the meta chart's default), and the skill-manager
// wherever the meta chart runs it (beside the agent-manager, from
// skillManagerChart on). TestRenderConsumption holds the list to the
// charts: every pod that reads either Secret is a consumer's, and the
// revision changes its pod template.
var musterConsumers = []musterConsumer{
	{component: componentMuster, deployment: componentMuster, revision: musterChecksumValues, runs: always},
	{component: componentValkey, pods: valkeyPods, revision: []string{valkeyChecksumValue}, runs: always},
	{component: componentKlausGateway, deployment: componentKlausGateway, revision: []string{podRevisionAnnotation}, runs: (*Input).klausGateway},
	{component: componentAgentManager, deployment: componentAgentManager, revision: []string{podRevisionAnnotation}, runs: (*Input).agentManager},
	{component: componentClusterManager, deployment: componentClusterManager, revision: []string{podRevisionAnnotation}, runs: (*Input).clusterManager},
	{component: componentModelManager, deployment: componentModelManager, revision: []string{podRevisionAnnotation}, runs: (*Input).modelManager},
	{component: componentSkillManager, deployment: componentSkillManager, revision: []string{podRevisionAnnotation}, runs: (*Input).skillManager},
}

func always(*Input) bool { return true }

// runningMusterConsumers are the consumers that run on the installation.
func (in *Input) runningMusterConsumers() []musterConsumer {
	var out []musterConsumer
	for _, c := range musterConsumers {
		if c.runs(in) {
			out = append(out, c)
		}
	}
	return out
}

// musterChecksumValues are the muster chart's values the muster HelmRelease
// takes the credentials revision into: the OAuth credentials Secret's mark and
// the Valkey Secret's, each a pod-template checksum annotation (muster 5.32.0
// and later render them; the chart's schema is closed, so an older muster
// refuses the keys — the meta chart's range floats every installation to the
// newest release).
var musterChecksumValues = []string{"muster.oauth.server.existingSecretChecksum", "muster.oauth.server.storage.valkey.existingSecretChecksum"}

// podRevisionAnnotation is where a chart without a checksum value of its own
// takes the revision: an entry of its podAnnotations, which the chart renders
// onto the pod template, so the pods restart when the revision changes. The
// key carries no dot: Flux reads a targetPath as a Helm --set path, where a
// dot separates keys.
const podRevisionAnnotation = "podAnnotations.muster-credentials-revision"

// musterRevisionRefs hands the credentials revision to every running
// consumer's HelmRelease (components.<name>.valuesFromRefs), in the
// component's entry where the patch already carries one (its toggle), in a
// new entry otherwise.
func (in *Input) musterRevisionRefs(components render.Map) render.Map {
	for _, c := range in.runningMusterConsumers() {
		components = withValuesFromRefs(components, c.component, revisionRefs(musterRevisionSecret, c.revision...))
	}
	return components
}

// kagentRevisionAnnotation is where the kagent chart's oauth2-proxy
// subchart takes kagent's credentials revision: an entry of its
// podAnnotations, rendered onto the proxy's pod template.
const kagentRevisionAnnotation = "oauth2-proxy.podAnnotations.kagent-credentials-revision"

// kagentRevisionRefs hands kagent's credentials revision to the kagent
// HelmRelease, whose oauth2-proxy reads the client and cookie secrets of
// kagentOAuth2ProxySecret into its environment once, at container start.
func kagentRevisionRefs(components render.Map) render.Map {
	return withValuesFromRefs(components, componentKagent, revisionRefs(kagentRevisionSecret, kagentRevisionAnnotation))
}

// withValuesFromRefs adds refs to component's valuesFromRefs in components:
// after the ones its entry already carries, in the component's entry where
// the patch already carries one (its toggle), in a new entry otherwise.
func withValuesFromRefs(components render.Map, component string, refs []render.Map) render.Map {
	i := slices.IndexFunc(components, func(en render.Entry) bool { return en.Key == component })
	if i < 0 {
		return append(components, e(component, render.Map{e("valuesFromRefs", refs)}))
	}
	body := slices.Clone(components[i].Value.(render.Map))
	if j := slices.IndexFunc(body, func(en render.Entry) bool { return en.Key == "valuesFromRefs" }); j >= 0 {
		body[j].Value = append(slices.Clone(body[j].Value.([]render.Map)), refs...)
	} else {
		body = append(body, e("valuesFromRefs", refs))
	}
	components[i].Value = body
	return components
}

// componentHolds sets every held component's versionRange in components, after
// its toggle where the patch carries one, in a new entry otherwise, with its
// reason as the comment, or the one naming the input that keeps it.
func (in *Input) componentHolds(components render.Map) render.Map {
	names := slices.Sorted(maps.Keys(in.Versions.Components))
	for _, component := range names {
		hold := in.Versions.Components[component]
		if hold == "" {
			continue
		}
		// Quoted, as a hold is written by hand: a version never reads as a number.
		value := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: hold, Style: yaml.DoubleQuotedStyle}
		entry := render.Entry{Key: "versionRange", Value: value, Comment: holdComment("components."+component, in.Versions.Reasons.Components[component])}
		i := slices.IndexFunc(components, func(en render.Entry) bool { return en.Key == component })
		if i < 0 {
			components = append(components, e(component, render.Map{entry}))
			continue
		}
		body := slices.Clone(components[i].Value.(render.Map))
		at := 0
		if len(body) > 0 && body[0].Key == "enabled" {
			at = 1
		}
		components[i].Value = slices.Insert(body, at, entry)
	}
	return components
}

// revisionRefs are the Flux valuesFrom entries the meta chart renders into a
// child HelmRelease (components.<name>.valuesFromRefs): the revision Secret's
// key into each of the chart's checksum values.
func revisionRefs(secret string, targetPaths ...string) []render.Map {
	refs := make([]render.Map, 0, len(targetPaths))
	for _, path := range targetPaths {
		refs = append(refs, render.Map{e("kind", "Secret"), e("name", secret), e("valuesKey", revisionKey), e("targetPath", path)})
	}
	return refs
}

// platformExtras is management-clusters/<name>/extras/agent-platform/: the
// kustomization over the fleet base and the Secrets the platform reads — the
// platform's own Dex clients' among them, never the portal's (portalDexClient);
// muster's credentials revision is held by its two credentials Secrets and by
// the revision Secret in the Flux namespace its consumers' HelmReleases read,
// so a rotation of muster's credentials rolls every workload that reads them;
// every value of the two Secrets names the revision as its own
// (render.Result.Revisions), so a rotation asked for by name draws it too.
// kagent's oauth2-proxy credentials take the same shape with kagent's own
// revision (kagentRevisionSecret), which rolls only the proxy.
func (in *Input) platformExtras(r *render.Result, repo render.Repository, dir string, secrets map[string]string) []string {
	type patch struct {
		Patch  string     `yaml:"patch"`
		Target render.Map `yaml:"target"`
	}
	type kustomizationWithPatches struct {
		APIVersion string   `yaml:"apiVersion"`
		Kind       string   `yaml:"kind"`
		Resources  []string `yaml:"resources"`
		Patches    []patch  `yaml:"patches,omitempty"`
	}
	k := kustomizationWithPatches{APIVersion: kustomizationAPIVersion, Kind: kustomizationKind,
		Resources: []string{basesRepository + "agent-platform?ref=main", "./secrets", "./federation-kustomization.yaml"}}
	if in.hasPrivateTarget() && !in.Installation.StandaloneTunnelport {
		k.Resources = append(k.Resources, "./tunnelport")
	}
	// Flux watches muster's revision Secret, so the HelmReleases that read it
	// reconcile the moment it changes; the patch comes first, so the chart
	// line's coming and going never shifts it.
	if in.musterRevision() {
		watched := []string{musterRevisionSecret}
		if in.kagent() {
			watched = append(watched, kagentRevisionSecret)
		}
		if in.credentialAPI() {
			watched = append(watched, credentialAPIValkeySecret, credentialAPIRevisionSecret)
		}
		if in.skillManager() {
			watched = append(watched, skillManagerValkeySecret)
		}
		if in.ModelManagerOAuthSignIn {
			watched = append(watched, modelManagerValkeySecret)
		}
		if in.workspaceGitHubEnabled() {
			watched = append(watched, workspaceValkeySecret)
		}
		for _, name := range watched {
			k.Patches = append(k.Patches, patch{
				Patch:  strings.TrimRight(render.WatchPatch(name), "\n"),
				Target: render.Map{e("kind", "Secret"), e("name", name)},
			})
		}
	}
	semver, comment := in.chartSemver(), ""
	if hold := in.Versions.Chart; hold != "" {
		semver, comment = hold, commentLines(holdComment("chart", in.Versions.Reasons.Chart))
	}
	if semver != "" {
		ops := comment + "- op: replace\n  path: /spec/ref/semver\n  value: " + fmt.Sprintf("%q", semver)
		// The filter goes beside a range or a held release; a held development
		// build is a tag the filter excludes, and the pin stands alone.
		if in.ReleaseCandidates && releaseFilterAdmits(semver) {
			ops += "\n- op: add\n  path: /spec/ref/semverFilter\n  value: " + fmt.Sprintf("%q", render.ReleaseTagFilter)
		}
		k.Patches = append(k.Patches, patch{
			Patch:  ops,
			Target: render.Map{e("kind", "OCIRepository"), e("name", "agent-platform")},
		})
	}
	platformKustomization := yamlFile(k)
	if in.Installation.StandaloneTunnelport {
		platformKustomization.MovedResources = []string{"tunnelport"}
	}
	r.Add(repo, dir+"/kustomization.yaml", platformKustomization)

	team := teamLabels
	files := render.Map{}
	add := func(file string, f render.File) {
		files = append(files, e(file, nil))
		r.Add(repo, dir+"/secrets/"+file, f)
	}
	var federationSecrets []string
	addFederation := func(file string, f render.File) {
		federationSecrets = append(federationSecrets, file)
		r.Add(repo, render.FederationSecretsPath(in.Installation.Name, file, in.Installation.NestedFederationSecrets), f)
	}
	oauthKeys := []render.SecretKey{
		render.DexClientSecretKey("dex-client-secret", in.generatedName("muster-dex-client-secret")),
		in.generated("registration-token", "muster-registration-token", render.Base64, 32),
		in.generated("oauth-encryption-key", "muster-oauth-encryption-key", render.Base64, 32),
	}
	valkeyKeys := []render.SecretKey{in.generated("valkey-password", "muster-valkey-password", render.Alphanumeric, 32)}
	revision := in.generatedName("muster-credentials-revision")
	if in.musterRevision() {
		oauthKeys = append(oauthKeys, render.GeneratedKey("credentials-revision", revision, render.Alphanumeric, revisionLength))
		valkeyKeys = append(valkeyKeys, render.GeneratedKey(revisionKey, revision, render.Alphanumeric, revisionLength))
		r.Revision(revision, oauthKeys...)
		r.Revision(revision, valkeyKeys...)
	}
	add(musterOAuthSecret+".yaml", render.Secret(musterOAuthSecret, platformNamespace, team, oauthKeys...))
	add(valkeySecret+".yaml", render.Secret(valkeySecret, platformNamespace, team, valkeyKeys...))
	if in.musterRevision() {
		add(musterRevisionSecret+".yaml", render.Secret(musterRevisionSecret, fluxNamespace, team,
			render.GeneratedKey(revisionKey, revision, render.Alphanumeric, revisionLength)))
	}
	add(dexClientSecretFile("muster"), dexClientSecret("muster", in.generatedName("muster-dex-client-secret")))
	in.skillManagerSecrets(r, add)
	if in.ModelManagerOAuthSignIn {
		valueName := in.generatedName("model-manager-dex-client-secret")
		add("model-manager-dex-client.yaml", render.Secret("model-manager-dex-client", platformNamespace, team,
			render.DexClientSecretKey("dex-client-secret", valueName)))
		add(dexClientSecretFile(componentModelManager), dexClientSecret(componentModelManager, valueName))
		in.managerValkeySecrets(r, add, modelManagerValkeySecret)
	}
	if in.workspaceGitHubEnabled() {
		in.workspaceGitHubSecrets(add)
	}
	if in.kagent() {
		proxyKeys := []render.SecretKey{
			render.ValueKey("client-id", "kagent"),
			render.DexClientSecretKey("client-secret", in.generatedName("kagent-dex-client-secret")),
			in.generated("cookie-secret", "kagent-cookie-secret", render.Alphanumeric, 32),
		}
		kagentRevision := in.generatedName(kagentRevisionSecret)
		if in.musterRevision() {
			proxyKeys = append(proxyKeys, render.GeneratedKey("credentials-revision", kagentRevision, render.Alphanumeric, revisionLength))
			// Both secrets roll the oauth2-proxy with kagent's revision.
			r.Revision(kagentRevision, proxyKeys...)
		}
		add(kagentOAuth2ProxySecret+".yaml", render.Secret(kagentOAuth2ProxySecret, kagentNamespace, team, proxyKeys...))
		if in.musterRevision() {
			add(kagentRevisionSecret+".yaml", render.Secret(kagentRevisionSecret, fluxNamespace, team,
				render.GeneratedKey(revisionKey, kagentRevision, render.Alphanumeric, revisionLength)))
		}
		add(dexClientSecretFile("kagent"), dexClientSecret("kagent", in.generatedName("kagent-dex-client-secret")))
	}
	for _, hub := range in.Installation.Federation.Hubs {
		// The hub's client in this Dex, peered with the hub's credentials Secret for this installation.
		add(in.exchange().Secret(hub))
	}
	for _, c := range in.HubConnectors {
		// The hub's login client for this Dex, peered with the hub's Dex-side Secret of the client.
		add(render.ConnectorSecret(c.ID, c.Hub, in.Installation.Name))
	}
	for _, t := range in.federationLogins() {
		// This hub's login client for t's Dex, peered with t's connector Secret.
		addFederation(render.HubFederationSecret(in.Installation.Name, t.Installation, in.connector(t)))
	}
	for _, c := range in.confidentialClients() {
		f := dexClientSecret(c.ClientID, in.generatedName(confidentialSecretName(c)))
		if c.SecretFile != "" {
			// Registered by hand: the Secret stays in its file, which its own kustomization lists, so its value stands.
			r.Add(repo, dir+"/"+c.SecretFile, f)
			continue
		}
		add(dexClientSecretFile(c.ClientID), f)
	}
	if in.federationBrokers() {
		in.hubSecrets(add, addFederation)
	}
	if in.AgentManagerTokenExchange {
		add(agentManagerBrokerSecret+".yaml", in.agentManagerBrokerCredentials())
		r.Revision(revision, in.agentManagerBrokerKey())
	}
	for _, grant := range in.additionalManagerGrants() {
		add(grant.brokerSecret()+".yaml", in.managerBrokerCredentials(grant))
		r.Revision(revision, in.managerBrokerKey(grant))
	}
	in.componentSecrets(add, secrets)
	in.credentialAPISecrets(r, add)
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Key)
	}
	r.Add(repo, dir+"/secrets/kustomization.yaml", render.File{
		Content: kustomization(names...), MovedResources: federationSecrets,
	})
	resources := make([]string, 0, len(federationSecrets)+1)
	if in.hasPrivateTarget() {
		if !in.Installation.StandaloneTunnelport {
			in.tunnelportRelease(r, repo, dir+"/tunnelport")
		}
		in.remoteApps(r, repo, dir+"/federation")
		resources = append(resources, "remoteapps.yaml")
	}
	if in.Installation.NestedFederationSecrets {
		r.Add(repo, dir+"/federation/secrets/kustomization.yaml", render.File{Content: kustomization(federationSecrets...)})
		resources = append(resources, "secrets")
	} else {
		for _, file := range federationSecrets {
			resources = append(resources, "../secrets/"+file)
		}
	}
	return resources
}
