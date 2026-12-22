package agentplatform

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	semverlib "github.com/Masterminds/semver/v3"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/definitions"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// Errors the render refuses with. Every refusal is a render.Refusal: one
// sentence naming the input (what the schema says it is, its key), what is
// wrong with it and what supplies it, unwrapping to one of these.
var (
	// ErrInput is an input the schema rejects (an unknown key, a missing
	// required one, a value of the wrong shape) or a record the definition
	// cannot render as it stands.
	ErrInput = errors.New("agent-platform: input")
	// ErrEmptySecret is a supplied secret value the render needs and did not
	// get, or got empty.
	ErrEmptySecret = errors.New("agent-platform: empty secret value")
	// ErrUnknownSecret is a supplied secret value no input asks for.
	ErrUnknownSecret = errors.New("agent-platform: unknown secret value")
	// ErrPolicy is a policy.yaml the renderer cannot apply.
	ErrPolicy = errors.New("agent-platform: fleet policy")
)

// The meta chart's components the definition names: muster and its Valkey,
// which every installation runs, and the components beside them.
const (
	componentMuster           = "muster"
	componentValkey           = "valkey"
	componentKagent           = "kagent"
	componentAgentManager     = "agent-manager"
	componentConnectorManager = "connector-manager"
	componentKlausGateway     = "klaus-gateway"
	componentClusterManager   = "cluster-manager"
	// componentDefaultAgent is the platform-shipped default agent,
	// a meta agent the meta chart runs by default.
	componentDefaultAgent = "default-agent"
	// componentModelManager is no choice of the policy's: the meta chart's 4
	// line runs it by default and the definition leaves it on.
	componentModelManager = "model-manager"
	// componentSkillManager is no choice of the policy's either: the meta
	// chart runs it wherever the agent-manager runs, from skillManagerChart
	// on.
	componentSkillManager = "skill-manager"
)

// organisationComponents are the components policy.yaml lists per
// organisation. The chat gateway is not among them: it follows the
// installation's Slack app (klausGateway.installations).
var organisationComponents = []string{componentKagent, componentAgentManager, componentClusterManager}

// lineFourComponents are the components the meta chart carries on its 4 line
// only: the 3 line's values schema has no key for them and refuses a patch
// that names them. A record on the 3 line whose policy grants one is refused
// at plan time instead (checkRecord).
var lineFourComponents = []string{componentClusterManager}

// The meta chart lines a record selects (installation.chartLine): the 4 line
// carries every component and the serving slice; the 3 line runs the base's
// range and the managers' own OAuth sections.
const (
	lineThree = "3"
	lineFour  = "4"
)

// The referenced Secrets every installation names alike.
const (
	musterOAuthSecret = "muster-oauth-credentials" // #nosec G101 -- a Secret name, not a value
	valkeySecret      = "valkey-credentials"       // #nosec G101 -- a Secret name, not a value
	// musterRevisionSecret carries muster's credentials revision in the Flux
	// namespace for its consumers' HelmReleases (valuesFrom); the
	// revision is also a key of the two credentials Secrets, so a rewrite of
	// either draws it anew (see servers.go: the same shape as a server's).
	musterRevisionSecret = "muster-credentials-revision" // #nosec G101 -- a Secret name, not a value
	// kagentOAuth2ProxySecret carries the kagent UI's oauth2-proxy client and
	// cookie secrets, read into its environment at container start.
	kagentOAuth2ProxySecret = "kagent-oauth2-proxy-credentials" // #nosec G101 -- a Secret name, not a value
	// kagentRevisionSecret carries kagent's credentials revision in the Flux
	// namespace for the kagent HelmRelease (valuesFrom), which rolls the
	// oauth2-proxy with it; the revision is also a key of
	// kagentOAuth2ProxySecret, the shape of muster's.
	kagentRevisionSecret = "kagent-credentials-revision" // #nosec G101 -- a Secret name, not a value
)

// Input is the resolved inputs of one installation: the record
// (definitions/agent-platform/schema.json's installation.*, read from the
// registry and the repositories), the fleet policy (policy.yaml) applied to
// it, and the choices a person makes. The renderer reads nothing else.
type Input struct {
	A2AEntry          A2AEntry
	WorkspaceGitHub   githubOAuthClient
	WorkspacesEnabled *bool
	// withoutLogins are the targets whose federation login pair a render
	// without deferred pairs leaves out (render.Result.WithoutPairs).
	withoutLogins []string
	Installation  Installation
	// ModelServing is the person's choice: the meta chart's serving slice.
	ModelServing bool
	// SingletonsCapacity is the person's choice: the Karpenter capacity the
	// stateful singletons run on (scheduling.singletons), any or on-demand.
	SingletonsCapacity string
	// MCPBackends is the person's choice of the in-cluster MCP backends the
	// platform's network policy fences (networkPolicy.mcpBackends), by key,
	// read back from the configmap patch on record.
	MCPBackends map[string]MCPBackend
	// LLMRateLimits are the person's choice of the LLM listener's rate limits
	// (llmRouting.rateLimits), in order, and LLMRateLimitsComment the comment
	// above the list, read back from the configmap patch on record.
	LLMRateLimits        []LLMRateLimit
	LLMRateLimitsComment string
	// SessionIdleTTL is the person's choice of how long an idle agent Session
	// and its workspace directory live (sessions.idleTTL, the meta chart's
	// kagent.controller.sessionIdleTTL), a Go duration; empty, the chart's
	// default.
	SessionIdleTTL            string
	MusterSessionCatalogueTTL string
	// AIChat is the person's other choice: the portal's AI chat, in the
	// platform's portal section (portal.go).
	AIChat AIChat
	// SkillRepositories are the repositories the portal's agent creation
	// discovers skills in (skills.repositories), in the platform's portal
	// section: the person's third choice, read back from the portal's files
	// on record.
	SkillRepositories []string
	// Hive is the person's choice of the portal's Hive section (hive.*), in
	// the platform's portal section (hive.go).
	Hive Hive
	// AgentManagerSkills is the person's choice of agent-manager's skill
	// catalog (agentManager.skills): the repositories list_skills discovers
	// and the Secrets private ones are read and booted with, read back from
	// the configmap patch on record.
	AgentManagerSkills AgentManagerSkills
	// AgentManagerTokenExchange, ClusterManagerTokenExchange,
	// ModelManagerTokenExchange and SkillManagerTokenExchange are the person's
	// choices of each manager's GitHub access with the person's grant fetched
	// from muster's broker per call (<manager>.github.tokenExchange.enabled),
	// read back from the configmap patch on record.
	AgentManagerTokenExchange   bool
	AgentManagerCredentialUI    string
	ClusterManagerTokenExchange bool
	ConnectorManager            ConnectorManager
	ModelManagerTokenExchange   bool
	ModelManagerOAuthSignIn     bool
	modelManagerGitHubClient    githubOAuthClient
	skillManagerGitHubClient    githubOAuthClient
	// toolchainManagerGitHubClient is the GitHub App OAuth client whose
	// grants toolchain-manager holds for each person
	// (toolchainManager.github.oauth.client), read back from the configmap
	// patch on record.
	toolchainManagerGitHubClient githubOAuthClient
	SkillManagerTokenExchange    bool
	// SkillManagerSources are the skill-manager's skill sources
	// (skillManager.sources) as the person wrote them, read back from the
	// configmap patch on record.
	SkillManagerSources []SkillSource
	// SkillManagerAppSecret is the Secret of the GitHub App the
	// skill-manager reads its sources with (skillManager.github.app.secretName),
	// read back from the configmap patch on record.
	SkillManagerAppSecret string
	// DefaultAgent is the person's choice of the platform-shipped
	// default agent (defaultAgent.*), read back from the configmap
	// patch on record.
	DefaultAgent DefaultAgent
	// Versions are the person's version holds (versions.*), read back from
	// the record so a reconcile keeps them.
	Versions Versions
	// ContextBots are the person's choice of the bots whose posts reach an
	// agent's thread context (klausGateway.slack.contextBotIDs), each with the
	// comment on its line, and ContextBotsComment the comment above the list,
	// read back from the configmap patch on record so a reconcile keeps them.
	ContextBots        []ContextBot
	ContextBotsComment string
	// ContextBotNames are the person's choice of the Slack profile name
	// patterns whose bots' posts reach an agent's thread context
	// (klausGateway.slack.contextBotNames), each with the comment on its line,
	// and ContextBotNamesComment the comment above the list, read back from
	// the configmap patch on record so a reconcile keeps them.
	ContextBotNames        []ContextBot
	ContextBotNamesComment string
	// SlashCommand is the person's choice of the slash command the
	// installation's Slack app declares (klausGateway.slack.slashCommand), and
	// SlashCommandComment the comment above it, read back from the configmap
	// patch on record so a reconcile keeps them.
	SlashCommand        string
	SlashCommandComment string
	// Organizations is the person's choice of the Agent Platform
	// organizations (organizations.*), read back from the record so a
	// reconcile keeps it, and organizationsPolicy where commit mode keeps
	// them in git (policy.yaml's organizations).
	Organizations       Organizations
	organizationsPolicy OrganizationsPolicy
	// PlatformPublicNamespace is the person's choice of the change-over to
	// the platform public namespace (platformPublicNamespace.changeOver) and
	// of the hosts its connectors may reach on a private address
	// (platformPublicNamespace.privateHosts), read back from the configmap
	// patch on record so a reconcile keeps them (changeover.go,
	// privatehosts.go).
	PlatformPublicNamespace PlatformPublicNamespace
	// CredentialAPI is the person's choice of credential-api
	// (credentialApi.*), read back from the configmap patch on record so a
	// reconcile keeps it (credentialapi.go).
	CredentialAPI CredentialAPI
	// PlatformTenant is the person's choice of the platform tenant's
	// bindings (tenants.*) and muster's MCP-server viewers
	// (musterMcpServerViewers), read back from the configmap patch on record
	// so a reconcile keeps them (tenants.go).
	PlatformTenant PlatformTenant
	// Governance is the person's choice of the platform's governance mode
	// and the servers muster governs (governance.*), read back from the
	// configmap patch on record so a reconcile keeps it (governance.go).
	Governance Governance
	// InlineApproval is the person's choice to wire the portal's inline
	// tool approval (inlineApproval.enabled, inlineapproval.go), read back
	// from the configmap patch on record.
	InlineApproval bool
	// Components are the components the policy gives the installation, by
	// name: its organisation's list and, where the policy names a Slack app
	// for the installation, the chat gateway.
	Components map[string]bool
	// Gateway is the chat gateway's shape for this installation, where the
	// policy runs it: the fleet's, with the installation's own default agent.
	Gateway GatewayPolicy
	// Connectors are the names of the connector a target's Dex registers
	// for this hub, rendered from the policy's templates over the record;
	// which one a target carries is connector's.
	Connectors Connectors
	// HubConnectors are the connectors this installation's Dex registers for
	// the hubs that broker into it (installation.federation.connectors), the
	// policy's names over each hub's record (render.FederatedConnectors);
	// none for a further hub whose connector is kept by hand.
	HubConnectors []render.FederatedConnector
	// HubExchangeConnectors are, by hub, the connector the hub's broker
	// exchanges tokens through at this installation's Dex.
	HubExchangeConnectors map[string]string
	// IdentityCheckConnectors is nil unless this installation's browser login
	// connectors are explicitly selected by the federation policy.
	IdentityCheckConnectors []string
	// Teleport is the Teleport cluster a tunnel joins.
	Teleport Teleport
	// SourceInterval is the poll interval of every OCIRepository the
	// definition renders: the policy's flux.sourceInterval.
	SourceInterval string
	// ReleaseCandidates says the installation runs the platform's release
	// candidates: its collection follows the policy's releaseCandidates.stage
	// and its organisation is among releaseCandidates.customers.
	ReleaseCandidates bool
	// selectsLine says the policy selected the 4 chart line over the
	// record's 3 (selectLine): the render writes the selection into the record
	// (recordSelection) and Selected answers it.
	selectsLine bool
}

// AIChat is the portal's AI chat as the person chooses it: whether the
// platform's portal section carries it, the model it answers with, and the
// provider serving Claude — Anthropic's API, whose key is supplied at commit
// (fieldAnthropicKey), or Vertex AI with the Google project and location,
// whose service-account JSON is supplied at commit (fieldGoogleCredentials);
// no credential is part of the document.
type AIChat struct {
	Enabled  bool         `json:"enabled"`
	Model    string       `json:"model"`
	Provider string       `json:"provider"`
	Google   GoogleVertex `json:"google"`
}

// GoogleVertex is where a Vertex chat runs: the GCP project and the Vertex
// region.
type GoogleVertex struct {
	Project  string `json:"project"`
	Location string `json:"location"`
}

// Connectors are the names of the connector a target's Dex registers for
// this hub, policy.yaml's federation.connector templates rendered over the
// hub's record (render.ConnectorNames). A target's Dex registers one
// connector per hub that brokers into it, and only one of an organisation's
// hubs can carry the organisation's plain name.
type Connectors struct {
	// First is the connector of the target's first hub of the organisation
	// — the target's only hub, mostly.
	First string
	// Further is the connector of every further hub of the same
	// organisation, named after the hub.
	Further string
	// FurtherByHand says a target keeps Further by hand: no definition
	// renders it, so this hub renders no login client for it either.
	FurtherByHand bool
	// Exchange is the connector this hub's broker exchanges tokens through
	// at a target whose first hub of the organisation it is: First, unless
	// the policy's exchangeThrough names another one.
	Exchange string
	// ExchangeTargets selects a first hub's exchange connector per installation.
	ExchangeTargets map[string]string
}

// Installation is the record; see the schema for each field.
type Installation struct {
	GitHubProvider *struct {
		Name  string `json:"name"`
		AppID string `json:"appId"`
	} `json:"githubProvider,omitempty"`
	// APIServerClaimMappings is how the installation's API server maps a
	// person's ID token to a Kubernetes user; nil where the record does not say.
	APIServerClaimMappings *ClaimMappings `json:"apiServerClaimMappings,omitempty"`
	// APIServerClaimMappingsError is why the mapping is not known. Both are
	// absent from the stored inputs of an Action older than the fact.
	APIServerClaimMappingsError string `json:"apiServerClaimMappingsError,omitempty"`
	// AuditsSecretValues says the cluster's own audit rules log Secrets with
	// their content.
	AuditsSecretValues bool   `json:"auditsSecretValues,omitempty"`
	Name               string `json:"name"`
	BaseDomain         string `json:"baseDomain"`
	Customer           string `json:"customer"`
	Provider           string `json:"provider"`
	Private            bool   `json:"private"`
	ChartLine          string `json:"chartLine"`
	MCPServerMap       bool   `json:"mcpServerMap,omitempty"`
	MusterClientID     string `json:"musterClientId"`
	// ClusterIssuer is the cert-manager ClusterIssuer of the installation's
	// Gateway API hosts, where the record says: the serving slice's models
	// Gateway takes its certificate from it.
	ClusterIssuer string `json:"clusterIssuer,omitempty"`
	// Hub says this is the registry's hub: its broker releases the person's
	// GitHub grant to the Dev Portal (hub.go).
	Hub bool `json:"hub"`
	// Repositories are the installation's GitOps repositories as the
	// registry names them: commit mode of the organizations has agent-manager
	// open its pull requests in the management-clusters one. Every document
	// a plan merges carries them, empty where the registry names none. Nil
	// is any document without the key — an Action's inputs on record that a
	// manager before the fact stored, or a hand-written one — and gets the
	// name that manager wrote (managementClusters).
	Repositories *Repositories `json:"repositories,omitempty"`
	// AgentPlatform says the capability is on record for the installation:
	// its marker file exists, whoever put it there. False is a fresh enable;
	// either moves to the chart line the policy declares (selectLine).
	AgentPlatform           bool `json:"agentPlatform"`
	StandaloneTunnelport    bool `json:"standaloneTunnelport,omitempty"`
	NestedFederationSecrets bool `json:"nestedFederationSecrets,omitempty"`
	// PodCertificateRequest says the cluster serves certificates.k8s.io
	// PodCertificateRequest, which Agent Substrate needs on the 4 line: the
	// cluster on record (its App, or its Flux HelmRelease) enables the feature
	// gates, or its chart does by default (substrate.go).
	PodCertificateRequest bool `json:"podCertificateRequest"`
	// PortalClientSecret says the portal client's Secret (dex-client-backstage
	// in Dex's namespace) is on record: the customer-portal definition's file
	// in the installation's portal directory, or the portal client already in
	// its Dex patch. Only then does the render add the client, its audience
	// and its trusted peer: this definition renders no file for the Secret.
	PortalClientSecret bool `json:"portalClientSecret"`
	// DexAppVersion is the dex-app the installation runs, where the record
	// says: its own pin or the fleet's base. Renders nothing; the plan holds
	// the commit until it takes the referenced Dex client secrets.
	DexAppVersion string `json:"dexAppVersion,omitempty"`
	// CollectionsStage is the stage the installation's app collection
	// follows, where the record says; with the policy's releaseCandidates it
	// decides whether the installation runs release candidates.
	CollectionsStage string      `json:"collectionsStage,omitempty"`
	Portals          []PortalRef `json:"portals"`
	Federation       Federation  `json:"federation"`
	// MCPServers are the servers registered on the installation beyond the
	// platform's own three: the MCPServer objects under
	// extras/agent-platform/mcpservers/ on record (registered.go).
	MCPServers []RegisteredServer `json:"mcpServers"`
	// MCPClients are the clients registered on the installation with a
	// stable callback: the ConfigMaps under extras/agent-platform/mcpclients/
	// on record (registered.go).
	MCPClients []RegisteredClient `json:"mcpClients"`
}

// Repositories are the installation's GitOps repositories the render reads.
type Repositories struct {
	ManagementClusters string `json:"managementClusters"`
}

// PortalRef is a developer portal that signs people in on the installation:
// its host, the host's organisation, its hostname, where its host's Dex patch
// carries it the id of the Dex client it signs in through — the audience of
// the ID tokens it forwards — whether it is hand-kept: its app-config on
// record carries a literal extension list of its own, so the portal owns its
// lists and the Component sets none (portal.go) — whether its Grafana plugin
// is wired: its app-config carries the plugin's proxy endpoint, so the
// extension list the Component includes carries the dashboards card —
// whether its AI chat is hand-kept: its app-config carries the aiChat block
// by hand, so its environment supplies the chat's key and the Component
// renders the chat's blocks without a credentials Secret — and the chart
// line it follows: the ref its directory kustomization patches onto the
// fleet base's backstage OCIRepository, empty when it patches none — and,
// on a portal the customer-portal definition renders, the installations it
// shows that run the platform on record, which the platform's portal
// section lists with this installation (portalInstallations).
type PortalRef struct {
	Installation  string                               `json:"installation"`
	Customer      string                               `json:"customer"`
	Domain        string                               `json:"domain"`
	ClientID      string                               `json:"clientId,omitempty"`
	ChartLine     string                               `json:"chartLine,omitempty"`
	HandKept      bool                                 `json:"handKept,omitempty"`
	GrafanaWired  bool                                 `json:"grafanaWired,omitempty"`
	HandKeptChat  bool                                 `json:"handKeptChat,omitempty"`
	Installations []PortalInstallation                 `json:"installations,omitempty"`
	AgentPlatform map[string]PortalInstallationRouting `json:"agentPlatform,omitempty"`
	// ServiceAccount is the ServiceAccount the portal's pods run as, where
	// its values on record name the chart other than its default.
	ServiceAccount string `json:"serviceAccount,omitempty"`
}

// PortalInstallationRouting describes the platform routes a portal can derive for an installation.
type PortalInstallationRouting struct {
	MusterEnabled         bool `json:"musterEnabled"`
	KagentEnabled         bool `json:"kagentEnabled"`
	UseAgentgatewayTunnel bool `json:"useAgentgatewayTunnel,omitempty"`
	// CredentialAPIOrigin is the origin of the installation's credential-api
	// page (CredentialAPIOrigin) where it runs credential-api on record;
	// empty elsewhere.
	CredentialAPIOrigin string `json:"credentialApiOrigin,omitempty"`
}

// PortalInstallation is an installation a portal shows that runs the agent
// platform on record: its name and its base domain, which its muster's URL
// derives from.
type PortalInstallation struct {
	Name       string `json:"name"`
	BaseDomain string `json:"baseDomain"`
}

// Federation is the installation's place in the fleet's token exchange.
type Federation struct {
	Hubs    []string `json:"hubs"`
	Targets []Target `json:"targets"`
	// Connectors are the hubs among Hubs with the facts the connector this
	// installation's Dex registers for each is rendered from: the hub's
	// organisation and base domain, and whether it is the first of its
	// organisation's hubs into this installation (render.HubConnector).
	Connectors []render.HubConnector `json:"connectors"`
	// RegistryHub is the registry's hub by name (the installation with
	// installation.hub), among Hubs or not: its token-exchange client in this
	// installation's Dex carries the fleet's plain id, every other hub's the
	// hub's name too (tokenExchangeClient).
	RegistryHub    string `json:"registryHub"`
	BrokerClientID string `json:"brokerClientId"`
}

// Target is an installation a hub brokers for.
type Target struct {
	Installation string `json:"installation"`
	BaseDomain   string `json:"baseDomain"`
	Private      bool   `json:"private"`
	// Hubs are the hubs of this hub's organisation that broker into the
	// target, this hub among them, in the registry's order: the first
	// carries the organisation's plain connector on the target's Dex, every
	// further hub its own (connector). Empty: this hub alone brokers into it.
	Hubs []string `json:"hubs"`
	// Servers are the groups of the MCP servers the target runs: the servers
	// whose extras directory its management-clusters repository carries.
	Servers []string `json:"servers"`
	// AgentPlatform says the target runs the agent platform, which renders
	// the Dex side of this hub's client there: the pair's two files name each
	// other (exchangeSecretName). ClusterMCPServers says the target runs its
	// MCP servers under cluster-mcp-servers without the platform, whose
	// render holds the Dex side in the same file (Target.rendersDexSide).
	// With neither the target keeps the client by hand.
	AgentPlatform     bool `json:"agentPlatform"`
	ClusterMCPServers bool `json:"clusterMcpServers"`
	// BrowseOnly says the policy keeps the target to browsing
	// (federation.browseOnly): the hub's portal still lists its clusters
	// through the broker, and the hub federates none of its MCP servers,
	// registers no identity provider at its Dex and tunnels nothing beyond
	// its Dex and its API server. The policy's, never the record's.
	BrowseOnly bool `json:"-"`
}

// groups are the target's federated MCP server groups: the servers it runs,
// in the order the shared template registers them.
func (t Target) groups() []string {
	groups := make([]string, 0, len(servers))
	for _, s := range servers {
		if slices.Contains(t.Servers, s.Group) {
			groups = append(groups, s.Group)
		}
	}
	return groups
}

// Teleport is the Teleport cluster the tunnel joins.
type Teleport struct {
	ClusterName string `yaml:"clusterName"`
	ProxyAddr   string `yaml:"proxyAddr"`
}

// GatewayPolicy is policy.yaml's klausGateway block: the installations with a
// Slack app, where the gateway runs, each with what is its own, and the shape
// one for all of them. Slack's mode is no policy: it follows the record
// (slackMode).
type GatewayPolicy struct {
	// Installations are the installations a Slack app exists for, by name —
	// the one entry of the policy keyed by installation, a fact of each rather
	// than a tuning — with the installation's own values. The gateway renders
	// there and nowhere else.
	Installations map[string]InstallationGateway `yaml:"installations"`
	Slack         struct {
		ChannelMode string `yaml:"channelMode"`
	} `yaml:"slack"`
	OBO struct {
		Connectors bool `yaml:"connectors"`
	} `yaml:"obo"`
	A2A struct {
		Enabled      bool   `yaml:"enabled"`
		DefaultAgent string `yaml:"defaultAgent"`
	} `yaml:"a2a"`
	Reviews struct {
		Enabled        bool     `yaml:"enabled"`
		Audience       string   `yaml:"audience"`
		AllowedCallers []string `yaml:"allowedCallers"`
	} `yaml:"reviews"`
}

// InstallationGateway is what the gateway's shape carries per installation:
// the agent agent-to-agent calls by default, one of the installation's own
// agents; empty, the policy's a2a.defaultAgent.
type InstallationGateway struct {
	DefaultAgent string `yaml:"defaultAgent"`
}

// MCPServer is one server registered with muster, in the mcps chart's shape.
type MCPServer struct {
	Name       string  `json:"name" yaml:"name,omitempty"`
	Cluster    string  `json:"cluster" yaml:"cluster"`
	Group      string  `json:"group" yaml:"group"`
	URL        string  `json:"url" yaml:"url"`
	Timeout    int     `json:"timeout" yaml:"timeout,omitempty"`
	ToolPrefix string  `json:"toolPrefix" yaml:"toolPrefix,omitempty"`
	Auth       MCPAuth `json:"auth" yaml:"auth"`
}

// MCPAuth is how muster authenticates to a server.
type MCPAuth struct {
	Mode     string `json:"mode" yaml:"mode"`
	Provider string `json:"provider" yaml:"provider,omitempty"`
}

// policy is definitions/agent-platform/policy.yaml.
type policy struct {
	Components struct {
		Default   []string            `yaml:"default"`
		Customers map[string][]string `yaml:"customers"`
	} `yaml:"components"`
	KlausGateway      GatewayPolicy `yaml:"klausGateway"`
	ReleaseCandidates struct {
		Stage     string   `yaml:"stage"`
		Customers []string `yaml:"customers"`
	} `yaml:"releaseCandidates"`
	Federation struct {
		Connector               render.ConnectorNames `yaml:"connector"`
		Teleport                Teleport              `yaml:"teleport"`
		BrowseOnly              []string              `yaml:"browseOnly"`
		IdentityCheckConnectors map[string][]string   `yaml:"identityCheckConnectors"`
	} `yaml:"federation"`
	Flux struct {
		SourceInterval string `yaml:"sourceInterval"`
	} `yaml:"flux"`
	Organizations OrganizationsPolicy `yaml:"organizations"`
	ChartLine     struct {
		Default   string            `yaml:"default"`
		Customers map[string]string `yaml:"customers"`
	} `yaml:"chartLine"`
}

func loadPolicy() (*policy, error) {
	raw, err := definitions.FS.ReadFile("agent-platform/policy.yaml")
	if err != nil {
		return nil, err
	}
	return parsePolicy(raw)
}

// parsePolicy decodes policy.yaml and refuses a policy the definition cannot
// apply: an interval Flux does not read, a line the meta chart has not, an
// organisation running release candidates — the 4 line's
// (gitops.prereleases) — whose installations the policy does not run on 4.
func parsePolicy(raw []byte) (*policy, error) {
	var pol policy
	if err := yaml.Unmarshal(raw, &pol); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPolicy, err)
	}
	if _, err := time.ParseDuration(pol.Flux.SourceInterval); err != nil {
		return nil, fmt.Errorf("%w: flux.sourceInterval: %w", ErrPolicy, err)
	}
	if t := pol.ChartLine.Default; t != "" && !metaChartLine(t) {
		return nil, fmt.Errorf("%w: chartLine.default: %q is not a line of the meta chart (%s or %s)", ErrPolicy, t, lineThree, lineFour)
	}
	for customer, t := range pol.ChartLine.Customers {
		if !metaChartLine(t) {
			return nil, fmt.Errorf("%w: chartLine.customers.%s: %q is not a line of the meta chart (%s or %s)", ErrPolicy, customer, t, lineThree, lineFour)
		}
	}
	if err := pol.Organizations.check(); err != nil {
		return nil, err
	}
	if err := checkDefaultAgent("klausGateway.a2a.defaultAgent", pol.KlausGateway.A2A.DefaultAgent); err != nil {
		return nil, err
	}
	for name, own := range pol.KlausGateway.Installations {
		if err := checkDefaultAgent("klausGateway.installations."+name+".defaultAgent", own.DefaultAgent); err != nil {
			return nil, err
		}
	}
	for _, customer := range pol.ReleaseCandidates.Customers {
		if pol.targetLine(Installation{Customer: customer}) != lineFour {
			return nil, fmt.Errorf("%w: releaseCandidates.customers: %s runs release candidates, which are the 4 chart line's (gitops.prereleases), and chartLine runs its installations on the %q line", ErrPolicy, customer, pol.targetLine(Installation{Customer: customer}))
		}
	}
	return &pol, nil
}

func metaChartLine(line string) bool { return line == lineThree || line == lineFour }

// targetLine is the meta chart line the policy declares for an installation:
// its organisation's under chartLine.customers, else chartLine.default; none
// where neither says, and the record's line stands.
func (p *policy) targetLine(inst Installation) string {
	if line, listed := p.ChartLine.Customers[inst.Customer]; listed {
		return line
	}
	return p.ChartLine.Default
}

// releaseCandidates says the policy runs the platform's release candidates on
// an installation: its collection follows the policy's releaseCandidates.stage
// and its organisation is among releaseCandidates.customers.
func (p *policy) releaseCandidates(inst Installation) bool {
	rc := p.ReleaseCandidates
	return rc.Stage != "" && inst.CollectionsStage == rc.Stage && slices.Contains(rc.Customers, inst.Customer)
}

// components are the components the policy gives an installation: its
// organisation's list and, where klausGateway.installations names the
// installation, the chat gateway. An organisation's list naming the gateway is
// refused: the gateway follows a Slack app, which an installation has or not.
func (p *policy) components(inst Installation) (map[string]bool, error) {
	list, listed := p.Components.Customers[inst.Customer]
	if !listed {
		list = p.Components.Default
	}
	out := map[string]bool{}
	for _, c := range list {
		if c == componentKlausGateway {
			return nil, fmt.Errorf("%w: components: the chat gateway follows the installation's Slack app; an installation with one is named under klausGateway.installations", ErrPolicy)
		}
		if !slices.Contains(organisationComponents, c) {
			return nil, fmt.Errorf("%w: components: %q is not a component the definition renders", ErrPolicy, c)
		}
		out[c] = true
	}
	if _, slackApp := p.KlausGateway.Installations[inst.Name]; slackApp {
		out[componentKlausGateway] = true
	}
	return out, nil
}

// gateway is the chat gateway's shape for an installation: the policy's, with
// the installation's own default agent where its entry names one.
func (p *policy) gateway(inst Installation) GatewayPolicy {
	g := p.KlausGateway
	if own := g.Installations[inst.Name]; own.DefaultAgent != "" {
		g.A2A.DefaultAgent = own.DefaultAgent
	}
	return g
}

// browseOnly keeps the targets the policy names under federation.browseOnly
// to browsing: no MCP server group and no proxied agent platform, so the hub
// renders for them only what the portal's browsing needs (Target.BrowseOnly).
func (p *policy) browseOnly(targets []Target) {
	for i := range targets {
		if slices.Contains(p.Federation.BrowseOnly, targets[i].Installation) {
			targets[i].BrowseOnly, targets[i].Servers = true, nil
		}
	}
}

// BrowseOnly says whether the policy keeps installation to browsing
// (federation.browseOnly): the hub registers none of its MCP servers in
// muster, so nothing reads it through them. False when the policy does not
// load, which refuses every render as well.
func BrowseOnly(installation string) bool {
	p, err := loadPolicy()
	return err == nil && slices.Contains(p.Federation.BrowseOnly, installation)
}

// connectors renders the hub's connector names from the record: what a
// target's Dex registers for this hub as its first, and as a further, hub of
// the organisation. A template that cannot name one is ErrPolicy.
func (p *policy) connectors(inst Installation) (Connectors, error) {
	first, err := p.Federation.Connector.Name(true, inst.Customer, inst.Name)
	if err != nil {
		return Connectors{}, fmt.Errorf("%w: %w", ErrPolicy, err)
	}
	further, err := p.Federation.Connector.Name(false, inst.Customer, inst.Name)
	if err != nil {
		return Connectors{}, fmt.Errorf("%w: %w", ErrPolicy, err)
	}
	exchange, err := p.Federation.Connector.Exchange(true, inst.Customer, inst.Name, "")
	if err != nil {
		return Connectors{}, fmt.Errorf("%w: %w", ErrPolicy, err)
	}
	targets := make(map[string]string, len(inst.Federation.Targets))
	for _, target := range inst.Federation.Targets {
		connector, err := p.Federation.Connector.Exchange(true, inst.Customer, inst.Name, target.Installation)
		if err != nil {
			return Connectors{}, fmt.Errorf("%w: %w", ErrPolicy, err)
		}
		targets[target.Installation] = connector
	}
	return Connectors{First: first, Further: further, FurtherByHand: !p.Federation.Connector.Rendered(inst.Customer, false), Exchange: exchange, ExchangeTargets: targets}, nil
}

// hubConnectors renders the connectors this installation's Dex registers
// for the hubs that broker into it, the policy's names over each hub's
// record. A template that cannot name one is ErrPolicy.
func (p *policy) hubConnectors(inst Installation) ([]render.FederatedConnector, error) {
	list, err := render.FederatedConnectors(p.Federation.Connector, inst.Federation.Connectors)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPolicy, err)
	}
	return list, nil
}

// hubExchangeConnectors are, by hub, the connector each hub's broker
// exchanges tokens through at this installation's Dex: the id the hub renders
// as its MCPServers' connectorId (render.ConnectorNames.Exchange).
func (p *policy) hubExchangeConnectors(inst Installation) (map[string]string, error) {
	connectors := make(map[string]string, len(inst.Federation.Connectors))
	for _, h := range inst.Federation.Connectors {
		id, err := p.Federation.Connector.Exchange(h.First, h.Customer, h.Hub, inst.Name)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrPolicy, err)
		}
		connectors[h.Hub] = id
	}
	return connectors, nil
}

// document is the input document as the schema shapes it.
type document struct {
	Installation Installation `json:"installation"`
	Workspaces   struct {
		Enabled *bool `json:"enabled"`
	} `json:"workspaces"`
	WorkspaceManager struct {
		GitHub struct {
			OAuth struct {
				Client githubOAuthClient `json:"client"`
			} `json:"oauth"`
		} `json:"github"`
	} `json:"workspaceManager"`
	ModelServing struct {
		Enabled bool `json:"enabled"`
	} `json:"modelServing"`
	Scheduling struct {
		SingletonsCapacity string `json:"singletonsCapacity"`
	} `json:"scheduling"`
	NetworkPolicy struct {
		MCPBackends map[string]MCPBackend `json:"mcpBackends"`
	} `json:"networkPolicy"`
	LLMRouting struct {
		RateLimits        []LLMRateLimit `json:"rateLimits"`
		RateLimitsComment string         `json:"rateLimitsComment"`
	} `json:"llmRouting"`
	Sessions struct {
		IdleTTL string `json:"idleTTL"`
	} `json:"sessions"`
	Muster struct {
		SessionCatalogueTTL string `json:"sessionCatalogueTTL"`
	} `json:"muster"`
	AIChat AIChat `json:"aiChat"`
	Skills struct {
		Repositories []string `json:"repositories"`
	} `json:"skills"`
	Hive             Hive             `json:"hive"`
	ClusterManager   commitChoice     `json:"clusterManager"`
	ConnectorManager ConnectorManager `json:"connectorManager"`
	ModelManager     struct {
		commitChoice
		OAuth struct {
			DexClient struct {
				Enabled bool `json:"enabled"`
			} `json:"dexClient"`
		} `json:"oauth"`
	} `json:"modelManager"`
	AgentManager struct {
		GitHub struct {
			TokenExchange struct {
				Enabled bool `json:"enabled"`
			} `json:"tokenExchange"`
		} `json:"github"`
		Skills      AgentManagerSkills `json:"skills"`
		Credentials struct {
			UIURL string `json:"uiURL"`
		} `json:"credentials"`
	} `json:"agentManager"`
	DefaultAgent DefaultAgent `json:"defaultAgent"`
	SkillManager struct {
		Sources []SkillSource       `json:"sources"`
		GitHub  managerGitHubChoice `json:"github"`
	} `json:"skillManager"`
	ToolchainManager struct {
		GitHub struct {
			OAuth struct {
				Client githubOAuthClient `json:"client"`
			} `json:"oauth"`
		} `json:"github"`
	} `json:"toolchainManager"`
	KlausGateway struct {
		A2AServer A2AEntry `json:"a2aServer"`
		Slack     struct {
			ContextBotIDs          []ContextBot `json:"contextBotIDs"`
			ContextBotIDsComment   string       `json:"contextBotIDsComment"`
			ContextBotNames        []ContextBot `json:"contextBotNames"`
			ContextBotNamesComment string       `json:"contextBotNamesComment"`
			SlashCommand           string       `json:"slashCommand"`
			SlashCommandComment    string       `json:"slashCommandComment"`
		} `json:"slack"`
	} `json:"klausGateway"`
	Organizations           Organizations           `json:"organizations"`
	PlatformPublicNamespace PlatformPublicNamespace `json:"platformPublicNamespace"`
	CredentialAPI           CredentialAPI           `json:"credentialApi"`
	MusterMcpServerViewers  *[]Subject              `json:"musterMcpServerViewers"`
	Tenants                 struct {
		Platform struct {
			Users   *[]Subject `json:"users"`
			Editors *[]Subject `json:"editors"`
		} `json:"platform"`
		PlatformTeam *[]Subject `json:"platformTeam"`
	} `json:"tenants"`
	Governance     Governance `json:"governance"`
	InlineApproval struct {
		Enabled bool `json:"enabled"`
	} `json:"inlineApproval"`
	Versions Versions `json:"versions"`
}

// MCPBackend is one in-cluster MCP backend the meta chart's network policy
// fences, in the chart's shape (networkPolicy.mcpBackends.<key>).
type MCPBackend struct {
	Namespace       string            `json:"namespace"`
	Ports           []int             `json:"ports"`
	PodSelector     map[string]string `json:"podSelector,omitempty"`
	Metrics         *bool             `json:"metrics,omitempty"`
	AdditionalPeers []MCPBackendPeer  `json:"additionalPeers,omitempty"`
}

// MCPBackendPeer is a peer an MCP backend admits on its ports besides muster.
type MCPBackendPeer struct {
	Namespace   string            `json:"namespace"`
	MatchLabels map[string]string `json:"matchLabels"`
}

// LLMRateLimit is one bucket of the LLM listener's rate limits, in the
// chart's shape (llmRouting.rateLimits[*]): tokens or requests per unit.
type LLMRateLimit struct {
	Tokens   *int   `json:"tokens,omitempty"`
	Requests *int   `json:"requests,omitempty"`
	Unit     string `json:"unit"`
	Burst    *int   `json:"burst,omitempty"`
	Key      string `json:"key,omitempty"`
}

// ContextBot is one entry of the bots whose posts reach an agent's thread
// context: a bot's Slack user ID (contextBotIDs) or a pattern of bots' Slack
// profile names (contextBotNames), and the comment on its entry's line.
type ContextBot struct {
	Value   string `json:"value"`
	Comment string `json:"comment"`
}

// Versions are the version holds on record — the meta chart's version or
// range in place of the chart line's, and a component's in place of the meta
// chart's, by component; empty is no hold — and each hold's reason, the
// comment a person wrote above it, by the same keys; empty, the hold
// carries the generic comment naming its input.
type Versions struct {
	Holds
	Reasons Holds `json:"reasons"`
}

// Holds is one value per hold: the meta chart's and the components', by
// component.
type Holds struct {
	Chart      string            `json:"chart"`
	Components map[string]string `json:"components"`
}

// AgentManagerSkills is agent-manager's skill catalog: the repositories
// list_skills discovers skills in, the Secret of the skills GitHub App they
// are read with, and the Secret agents with a git skill boot with — provisioned
// and named, or minted from the App by agent-manager.
type AgentManagerSkills struct {
	Repositories      []string  `json:"repositories"`
	GitHub            githubApp `json:"github"`
	GitAuthSecretName string    `json:"gitAuthSecretName"`
	MintGitAuthSecret bool      `json:"mintGitAuthSecret"`
}

// githubApp names the Secret of a GitHub App a component reads with, under
// the chart's own path (github.app.secretName).
type githubApp struct {
	App struct {
		SecretName string `json:"secretName"`
	} `json:"app"`
}

// DefaultAgent is the meta chart's platform-shipped default agent
// (component default-agent): whether it runs, nil the chart's
// default (on), and the ModelConfig it answers with, empty the chart's.
type DefaultAgent struct {
	Enabled     *bool  `json:"enabled"`
	ModelConfig string `json:"modelConfig"`
}

// disabled is whether the person turned the default agent off.
func (a DefaultAgent) disabled() bool { return a.Enabled != nil && !*a.Enabled }

// SkillSource is one of the skill-manager's skill sources, in the form the
// person wrote it: a URL alone, or the URL with the ref and the directory
// scanned and the read-only mark.
type SkillSource struct {
	URL string `json:"url"`
	// Ref, Path and ReadOnly are nil where the entry does not carry them,
	// so an entry is written back with the keys it was read with.
	Ref      *string `json:"ref,omitempty"`
	Path     *string `json:"path,omitempty"`
	ReadOnly *bool   `json:"readOnly,omitempty"`
	// object is whether the person wrote the entry as an object.
	object bool
}

// UnmarshalJSON reads a URL or an object; the schema has checked the shape.
func (s *SkillSource) UnmarshalJSON(raw []byte) error {
	var url string
	if err := json.Unmarshal(raw, &url); err == nil {
		*s = SkillSource{URL: url}
		return nil
	}
	type plain SkillSource
	var p plain
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	*s = SkillSource(p)
	s.object = true
	return nil
}

// MarshalYAML writes the entry in the form it was read in.
func (s SkillSource) MarshalYAML() (any, error) {
	if !s.object {
		return s.URL, nil
	}
	m := render.Map{e("url", s.URL)}
	if s.Ref != nil {
		m = append(m, e("ref", *s.Ref))
	}
	if s.Path != nil {
		m = append(m, e("path", *s.Path))
	}
	if s.ReadOnly != nil {
		m = append(m, e("readOnly", *s.ReadOnly))
	}
	return m, nil
}

// set is whether the person chose anything for the catalog.
func (s AgentManagerSkills) set() bool {
	return len(s.Repositories) > 0 || s.GitHub.App.SecretName != "" || s.GitAuthSecretName != "" || s.MintGitAuthSecret
}

type commitChoice struct {
	GitHub managerGitHubChoice `json:"github"`
}

type managerGitHubChoice struct {
	githubApp
	OAuth struct {
		Client        githubOAuthClient `json:"client"`
		TokenExchange struct {
			Enabled bool `json:"enabled"`
		} `json:"tokenExchange"`
	} `json:"oauth"`
	TokenExchange struct {
		Enabled bool `json:"enabled"`
	} `json:"tokenExchange"`
}

// Parse validates raw against the schema and resolves the inputs: the record
// as given, the policy applied to its organisation, the choices as made. raw
// is the decoded document (from YAML or JSON): map[string]any at the top. A
// key the schema does not know, a missing required key or a wrong shape is
// ErrInput naming the location; a record the definition cannot render as it
// stands (a hub without its broker client, a private target on a hub without a
// published service-account issuer, the serving slice or a component of the 4
// chart line on a record that selects the 3 line, kagent on the 4 line where
// the cluster does not serve PodCertificateRequest, the chat or skill
// repositories on an installation whose organisation hosts no portal for
// them, the chat without a model, or on Vertex without its Google project or
// location, the Hive where the installation cannot serve it, the MCP backends' network policy or the LLM listener's rate limits on the 3 line, the rate limits or the session idle TTL where no kagent runs, the session idle TTL on the 3 line, the default agent turned off or its model override on the 3 line, where kagent and the agent-manager do not both run or with a chart hold below the release that ships it, the skill-manager's sources or GitHub App on the 3 line, where no agent-manager runs or with a chart hold below the release with the skill-manager, a source naming the platform's own skill repository, the agent-manager's skill repositories where it may take its skills from the skill-manager or beside the skill-manager's sources, the cluster-manager's commit mode where no cluster-manager runs, context bots where no chat gateway runs, the governance where it cannot be enforced as chosen: checkGovernance, the change-over to the platform public namespace off the 4 chart line or below the meta chart that carries it out: checkChangeOver, the private hosts of the platform public namespace without the organizations or below the muster that takes them: checkPrivateHosts)
// is ErrInput too.
func Parse(raw any) (*Input, error) {
	schema, err := render.DefinitionSchema("agent-platform/schema.json")
	if err != nil {
		return nil, fmt.Errorf("agent-platform: schema: %w", err)
	}
	// One JSON round trip normalises the numbers and maps a YAML decoder
	// produces into what the validator and encoding/json expect.
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInput, err)
	}
	if encoded, err = renameInputs(encoded); err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInput, err)
	}
	if err := schema.Validate(doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInput, err)
	}
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.DisallowUnknownFields()
	var d document
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInput, err)
	}
	pol, err := loadPolicy()
	if err != nil {
		return nil, err
	}
	in := &Input{Installation: d.Installation, ModelServing: d.ModelServing.Enabled, SingletonsCapacity: d.Scheduling.SingletonsCapacity, MCPBackends: d.NetworkPolicy.MCPBackends, LLMRateLimits: d.LLMRouting.RateLimits, LLMRateLimitsComment: d.LLMRouting.RateLimitsComment, SessionIdleTTL: d.Sessions.IdleTTL, AIChat: d.AIChat, SkillRepositories: d.Skills.Repositories, Hive: d.Hive,
		AgentManagerSkills: d.AgentManager.Skills, SkillManagerSources: d.SkillManager.Sources, SkillManagerAppSecret: d.SkillManager.GitHub.App.SecretName, DefaultAgent: d.DefaultAgent, AgentManagerTokenExchange: d.AgentManager.GitHub.TokenExchange.Enabled, AgentManagerCredentialUI: d.AgentManager.Credentials.UIURL, Versions: d.Versions, ContextBots: d.KlausGateway.Slack.ContextBotIDs, ContextBotsComment: d.KlausGateway.Slack.ContextBotIDsComment, ContextBotNames: d.KlausGateway.Slack.ContextBotNames, ContextBotNamesComment: d.KlausGateway.Slack.ContextBotNamesComment, SlashCommand: d.KlausGateway.Slack.SlashCommand, SlashCommandComment: d.KlausGateway.Slack.SlashCommandComment, Gateway: pol.gateway(d.Installation), Teleport: pol.Federation.Teleport, SourceInterval: pol.Flux.SourceInterval,
		ReleaseCandidates: pol.releaseCandidates(d.Installation)}
	in.ClusterManagerTokenExchange = d.ClusterManager.GitHub.TokenExchange.Enabled
	in.WorkspaceGitHub = d.WorkspaceManager.GitHub.OAuth.Client
	in.WorkspacesEnabled = d.Workspaces.Enabled
	in.ConnectorManager = d.ConnectorManager
	in.MusterSessionCatalogueTTL = d.Muster.SessionCatalogueTTL
	in.A2AEntry = d.KlausGateway.A2AServer
	slices.SortFunc(in.A2AEntry.Applications, func(left, right A2AApplication) int { return strings.Compare(left.ID, right.ID) })
	in.ModelManagerTokenExchange = d.ModelManager.GitHub.OAuth.TokenExchange.Enabled
	in.ModelManagerOAuthSignIn = d.ModelManager.OAuth.DexClient.Enabled
	in.modelManagerGitHubClient = d.ModelManager.GitHub.OAuth.Client
	if in.ModelManagerOAuthSignIn && !in.modelManager() {
		return nil, fmt.Errorf("%w: modelManager.oauth.dexClient.enabled requires Agent Platform chart line 4", ErrInput)
	}
	if in.ModelManagerOAuthSignIn && in.ModelManagerTokenExchange {
		return nil, fmt.Errorf("%w: modelManager.oauth.dexClient.enabled requires modelManager.github.oauth.tokenExchange.enabled=false", ErrInput)
	}
	if err := in.validateModelManagerGitHubClient(); err != nil {
		return nil, err
	}
	in.SkillManagerTokenExchange = d.SkillManager.GitHub.OAuth.TokenExchange.Enabled
	in.skillManagerGitHubClient = d.SkillManager.GitHub.OAuth.Client
	in.toolchainManagerGitHubClient = d.ToolchainManager.GitHub.OAuth.Client
	if in.Components, err = pol.components(in.Installation); err != nil {
		return nil, err
	}
	if in.Connectors, err = pol.connectors(in.Installation); err != nil {
		return nil, err
	}
	if in.IdentityCheckConnectors, err = pol.identityCheckConnectors(in.Installation); err != nil {
		return nil, err
	}
	if in.HubConnectors, err = pol.hubConnectors(in.Installation); err != nil {
		return nil, err
	}
	if in.HubExchangeConnectors, err = pol.hubExchangeConnectors(in.Installation); err != nil {
		return nil, err
	}
	pol.browseOnly(in.Installation.Federation.Targets)
	in.Organizations, in.organizationsPolicy = d.Organizations, pol.Organizations
	in.PlatformPublicNamespace = d.PlatformPublicNamespace
	in.PlatformTenant = PlatformTenant{Users: d.Tenants.Platform.Users, Editors: d.Tenants.Platform.Editors, PlatformTeam: d.Tenants.PlatformTeam, Viewers: d.MusterMcpServerViewers}
	in.Governance = d.Governance
	in.Governance.withoutPlatformServers()
	in.InlineApproval = d.InlineApproval.Enabled
	in.CredentialAPI = d.CredentialAPI
	if err := in.checkMCPServerMap(); err != nil {
		return nil, err
	}
	in.selectLine(pol.targetLine(in.Installation))
	if err := in.checkRecord(); err != nil {
		return nil, err
	}
	return in, nil
}

// selectLine moves the installation to the meta chart line it runs. The
// record selects the line (installation.chartLine: agentPlatform.kagentApiV2
// in config.yaml.patch selects 4, its absence 3); the fleet policy declares
// the line an organisation's installations run (targetLine), and an organisation the
// policy grants a component the 4 line alone carries (lineFourComponents) has
// no line to run on but 4. Where the record selects 3 and either asks for 4,
// the input runs the 4 line and the render writes the selection into the
// record as one more file of the configs pull request (recordSelection) — a
// fresh enable and a reconcile of an installation on record alike, so the dry
// run shows the move, the commit applies it, and verify compares the record
// against it (the chart-line-on-record dimension). A line never moves down: a
// record on the 4 line keeps it.
func (in *Input) selectLine(target string) {
	if in.Installation.ChartLine == lineFour {
		return
	}
	if target == lineFour || len(in.lineFourGrants()) > 0 {
		in.Installation.ChartLine = lineFour
		in.selectsLine = true
	}
}

// lineFourGrants are the components the policy grants the installation that
// the 4 line alone carries.
func (in *Input) lineFourGrants() []string {
	var granted []string
	for _, c := range lineFourComponents {
		if in.Components[c] {
			granted = append(granted, c)
		}
	}
	return granted
}

// Selected is the chart line the policy selected over the record's, in the
// document's shape; nil where the record's line stands.
func (in *Input) Selected() map[string]any {
	if !in.selectsLine {
		return nil
	}
	return map[string]any{"installation": map[string]any{"chartLine": lineFour}}
}

// recordSelection is the fragment of the record the line's move writes: the
// key that selects the 4 line, with why. The plan edits it into
// installations/<name>/config.yaml.patch and keeps every other key.
func (in *Input) recordSelection() string {
	why := "the fleet policy runs " + in.Installation.Customer + "'s installations on the 4 line (chartLine)"
	if granted := in.lineFourGrants(); len(granted) > 0 {
		why = "the fleet policy grants " + in.Installation.Customer + "'s installations the " + strings.Join(granted, " and the ") +
			", which the 4 line alone carries"
	}
	by := "the reconcile"
	if !in.Installation.AgentPlatform {
		by = "the enable"
	}
	return "# The agent-platform meta chart line, selected by " + by + " through giantswarm-platform-manager:\n" +
		"# " + why + ".\n" +
		"agentPlatform:\n  kagentApiV2: true\n"
}

// refuse is the definition's refusal of an input, as a person reads it.
func refuse(sentence string) error { return &render.Refusal{Kind: ErrInput, Sentence: sentence} }

// describe names an input for a refusal: what the schema says it is and its
// key.
func describe(field string) string { return render.Describe("agent-platform", field) }

// checkRecord refuses a record the definition cannot render as it stands:
// one sentence naming the fact, what is wrong with it and what supplies it.
func (in *Input) checkRecord() error {
	if err := in.checkA2AEntry(); err != nil {
		return err
	}
	if !readableHold(in.Versions.Chart) {
		return refuse(fmt.Sprintf("%s is %q, which is neither a version nor a semver range; Flux cannot resolve the meta chart from it", describe("versions.chart"), in.Versions.Chart))
	}
	fed := in.Installation.Federation
	if len(fed.Targets) > 0 && fed.BrokerClientID == "" {
		return refuse(describe("installation.federation.brokerClientId") + " is not on record; a hub's broker client is registered once and read back from its patch")
	}
	if in.hasPrivateTarget() && in.serviceAccountIssuer() == "" {
		return refuse(fmt.Sprintf("%s include a private one, whose tunnel joins Teleport by this hub's published service-account issuer, and a %s installation publishes none the definition knows", describe("installation.federation.targets"), in.Installation.Provider))
	}
	for i, t := range fed.Targets {
		if len(t.Hubs) > 0 && !slices.Contains(t.Hubs, in.Installation.Name) {
			return refuse(fmt.Sprintf("installation.federation.targets[%d].hubs names the hubs of this organisation that broker into %s as %s, and %s is not among them; the record supplies them", i, t.Installation, strings.Join(t.Hubs, ", "), in.Installation.Name))
		}
	}
	for i, c := range fed.Connectors {
		if !slices.Contains(fed.Hubs, c.Hub) {
			return refuse(fmt.Sprintf("installation.federation.connectors[%d] names %s, which is not among the hubs that broker into %s (installation.federation.hubs: %s); the record supplies both", i, c.Hub, in.Installation.Name, strings.Join(fed.Hubs, ", ")))
		}
	}
	if in.ModelServing && in.Installation.ChartLine != lineFour {
		return refuse(fmt.Sprintf("%s is the 4 chart line's serving slice, and this installation runs the %s line; the record's chart line decides", describe("modelServing.enabled"), in.Installation.ChartLine))
	}
	if in.ModelServing && in.Installation.ClusterIssuer == "" {
		return refuse(fmt.Sprintf("%s serves the models Gateway with a certificate from %s, and the record names none; gatewayApi.clusterIssuer in installations/%s/config.yaml.patch or the shared default supplies it", describe("modelServing.enabled"), describe("installation.clusterIssuer"), in.Installation.Name))
	}
	if in.singletonsOnDemand() && in.Installation.Provider != providerCAPA {
		return refuse(fmt.Sprintf("%s is on-demand, Karpenter's capacity type, and a %s installation runs no Karpenter the definition knows; the pods would stay Pending", describe("scheduling.singletonsCapacity"), in.Installation.Provider))
	}
	if err := in.checkConfidentialClients(); err != nil {
		return err
	}
	if len(in.MCPBackends) > 0 && in.Installation.ChartLine != lineFour {
		return refuse(fmt.Sprintf("%s is the 4 chart line's network policy, and this installation runs the %s line; the record's chart line decides", describe("networkPolicy.mcpBackends"), in.Installation.ChartLine))
	}
	if len(in.LLMRateLimits) > 0 && in.Installation.ChartLine != lineFour {
		return refuse(fmt.Sprintf("%s are the 4 chart line's, and this installation runs the %s line; the record's chart line decides", describe("llmRouting.rateLimits"), in.Installation.ChartLine))
	}
	if p := in.hostedPortal(); p != nil && in.kagent() {
		if p.ChartLine == "" {
			return refuse(fmt.Sprintf("the hosted portal's chart line (installation.portals[%s].chartLine) is not on record: management-clusters/%s/extras/backstage/backstage/kustomization.yaml patches no ref onto the fleet base's backstage OCIRepository, and the portal section names the agents' Flux identity for a portal before backstage %s only", p.Installation, p.Installation, portalPluginRemoval))
		}
		if _, err := rangeFloor(p.ChartLine); err != nil {
			return refuse(fmt.Sprintf("the hosted portal's chart line (installation.portals[%s].chartLine) is not one the definition reads: %v", p.Installation, err))
		}
	}
	if in.AIChat.Enabled && in.hostedPortal() == nil {
		return refuse(describe("aiChat.enabled") + " asks for the chat in the developer portal's agent-platform section, and no portal carries one for this installation: the record lists no portal hosted on it, nor its organisation's on a sibling that is not hand-kept")
	}
	if len(in.SkillRepositories) > 0 && in.hostedPortal() == nil {
		return refuse(describe("skills.repositories") + " lists the skill repositories of the developer portal's agent-platform section, and no portal carries one for this installation: the record lists no portal hosted on it, nor its organisation's on a sibling that is not hand-kept")
	}
	if err := in.checkHive(); err != nil {
		return err
	}
	if err := in.validateAgentManagerCredentials(); err != nil {
		return err
	}
	if err := in.validateAdditionalManagerGrants(); err != nil {
		return err
	}
	if err := in.validateSkillManagerGitHubClient(); err != nil {
		return err
	}
	if err := in.checkToolchainManagerGitHub(); err != nil {
		return err
	}
	if err := in.validateWorkspaceGitHub(); err != nil {
		return err
	}
	if in.SessionIdleTTL != "" && in.Installation.ChartLine != lineFour {
		return in.refuseOffLineFour("sessions.idleTTL")
	}
	if in.SessionIdleTTL != "" && !in.kagent() {
		return refuse(fmt.Sprintf("%s bounds how long kagent keeps an idle Session, and the fleet policy runs no kagent on %s's installations", describe("sessions.idleTTL"), in.Installation.Customer))
	}
	if err := in.validateMusterSessionCatalogueTTL(); err != nil {
		return err
	}
	if err := in.checkSkillManagerChart("kagent with the agent-manager", in.kagent() && in.agentManager(),
		skillManagerChartChoice{in.DefaultAgent.disabled(), "defaultAgent.enabled", "turns off the default agent in kagent", true},
		skillManagerChartChoice{in.DefaultAgent.ModelConfig != "", "defaultAgent.modelConfig", "names the default agent's ModelConfig in kagent", false}); err != nil {
		return err
	}
	if err := in.checkSkillManagerChart(componentAgentManager, in.agentManager(),
		skillManagerChartChoice{len(in.SkillManagerSources) > 0, "skillManager.sources", "lists the sources of the skill-manager, which runs with the agent-manager", false},
		skillManagerChartChoice{in.SkillManagerAppSecret != "", "skillManager.github.app.secretName", "names the GitHub App of the skill-manager, which runs with the agent-manager", false}); err != nil {
		return err
	}
	if err := in.checkSkillSourceConflicts(); err != nil {
		return err
	}
	if len(in.LLMRateLimits) > 0 && !in.kagent() {
		return refuse(fmt.Sprintf("%s bound the LLM listener, and the fleet policy runs no kagent on %s's installations, so no listener is rendered", describe("llmRouting.rateLimits"), in.Installation.Customer))
	}
	if len(in.ContextBots) > 0 && !in.slackGateway() {
		return refuse(fmt.Sprintf("%s names the bots whose posts reach the chat gateway's thread context, and the fleet policy names no Slack app for %s, so no gateway runs there", describe("klausGateway.slack.contextBotIDs"), in.Installation.Name))
	}
	if len(in.ContextBotNames) > 0 && !in.slackGateway() {
		return refuse(fmt.Sprintf("%s names the bots whose posts reach the chat gateway's thread context, and the fleet policy names no Slack app for %s, so no gateway runs there", describe("klausGateway.slack.contextBotNames"), in.Installation.Name))
	}
	if in.SlashCommand != "" && !in.slackGateway() {
		return refuse(fmt.Sprintf("%s names the slash command of the chat gateway's Slack app, and the fleet policy names no Slack app for %s, so no gateway runs there", describe("klausGateway.slack.slashCommand"), in.Installation.Name))
	}
	if in.AgentManagerSkills.set() && !in.agentManager() {
		return refuse(fmt.Sprintf("%s asks for the agent-manager's skill catalog, and the fleet policy runs no agent-manager on %s's installations", describe("agentManager.skills"), in.Installation.Customer))
	}
	if skills := in.AgentManagerSkills; skills.MintGitAuthSecret {
		if skills.GitAuthSecretName != "" {
			return refuse(describe("agentManager.skills.mintGitAuthSecret") + " and " + describe("agentManager.skills.gitAuthSecretName") + " both name the agents' boot Secret; the minted one replaces the provisioned one")
		}
		if skills.GitHub.App.SecretName == "" {
			return refuse(describe("agentManager.skills.mintGitAuthSecret") + " mints the skills GitHub App's installation token, and " + describe("agentManager.skills.github.app.secretName") + " names no App")
		}
	}
	if in.AIChat.Enabled && in.AIChat.Model == "" {
		return refuse(describe("aiChat.model") + " is empty; the chat answers with one model, and the schema's default stands where none is typed")
	}
	if in.aiChatVertex() {
		for field, value := range map[string]string{"aiChat.google.project": in.AIChat.Google.Project, "aiChat.google.location": in.AIChat.Google.Location} {
			if value == "" {
				return refuse(describe(field) + " is empty, and a chat on Vertex AI (aiChat.provider: vertex) runs in one Google project and region; the person names them")
			}
		}
	}
	if in.kagent() && in.Installation.ChartLine == lineFour && !in.Installation.PodCertificateRequest {
		return refuse(fmt.Sprintf("%s does not say this cluster serves %s/%s %s, which kagent's Agent Substrate on the 4 chart line needs; enable the feature gates %s under cluster.internal.advancedConfiguration.{%s}.featureGates in the cluster's values (management-clusters/%s/cluster-app-manifests.yaml), or run a cluster chart that enables them by default (%s %s and later: %s and later)",
			describe("installation.podCertificateRequest"), apiGroup(PodCertificateRequestResource), strings.Join(PodCertificateRequestVersions, " or "), apiResource(PodCertificateRequestResource), strings.Join(PodCertificateRequestGates, ", "), strings.Join(PodCertificateRequestComponents, ","), in.Installation.Name, "giantswarm/"+ClusterSubchart, ClusterSubchartWithPodCertificateRequest, podCertificateRequestDefaults()))
	}
	if err := in.checkOrganizations(); err != nil {
		return err
	}
	if err := in.checkPlatformTenant(); err != nil {
		return err
	}
	if err := in.checkGovernance(); err != nil {
		return err
	}
	if err := in.checkInlineApproval(); err != nil {
		return err
	}
	if err := in.checkCredentialAPI(); err != nil {
		return err
	}
	if err := in.checkConnectorManager(); err != nil {
		return err
	}
	if err := in.checkChangeOver(); err != nil {
		return err
	}
	if err := in.checkPrivateHosts(); err != nil {
		return err
	}
	if in.Installation.Private && in.klausGateway() && !holdAdmits(in.Versions.Components[componentMuster], "5.64.0") {
		return refuse(describe("versions.components.muster") + " excludes Muster 5.64.0 or later, required for the pinned gateway client document; move or lift the hold before applying the pins")
	}
	return nil
}

// apiResource and apiGroup split a probe's resource.group.
func apiResource(resource string) string { r, _, _ := strings.Cut(resource, "."); return r }
func apiGroup(resource string) string    { _, g, _ := strings.Cut(resource, "."); return g }

// connector is the connector t's Dex registers for this hub. A target's Dex
// registers one connector per hub that brokers into it, and only one of an
// organisation's hubs carries the organisation's plain name: the target's
// first hub of the organisation (t.Hubs, in the registry's order), which a
// target this hub alone brokers into names none of. Every further hub of the
// same organisation carries its own name. The tunnel tokens follow the same
// rule (Target.tokenName).
func (in *Input) connector(t Target) string {
	if t.first(in.Installation.Name) {
		return in.Connectors.First
	}
	return in.Connectors.Further
}

// exchangeConnector is the connector this hub's broker and identity
// providers exchange tokens through at t's Dex: the one t registers for this
// hub (connector), or the target selection and default exchange connector
// where this is t's first hub of the organisation.
func (in *Input) exchangeConnector(t Target) string {
	if t.first(in.Installation.Name) {
		if connector, selected := in.Connectors.ExchangeTargets[t.Installation]; selected {
			return connector
		}
		return in.Connectors.Exchange
	}
	return in.Connectors.Further
}

// hasPrivateTarget says whether any federated target is reached through the tunnel.
func (in *Input) hasPrivateTarget() bool {
	return slices.ContainsFunc(in.Installation.Federation.Targets, func(t Target) bool { return t.Private })
}

// KagentEnabled reports whether the component policy deploys kagent for a customer.
func KagentEnabled(customer string) (bool, error) {
	policy, err := loadPolicy()
	if err != nil {
		return false, err
	}
	components, err := policy.components(Installation{Customer: customer})
	return components[componentKagent], err
}

func (in *Input) kagent() bool         { return in.Components[componentKagent] }
func (in *Input) agentManager() bool   { return in.Components[componentAgentManager] }
func (in *Input) klausGateway() bool   { return in.slackGateway() || in.A2AEntry.Enabled }
func (in *Input) slackGateway() bool   { return in.Components[componentKlausGateway] }
func (in *Input) clusterManager() bool { return in.Components[componentClusterManager] }
func (in *Input) modelManager() bool   { return in.Installation.ChartLine == lineFour }

// skillManager says whether the meta chart runs the skill-manager: with the
// agent-manager, on a chart from skillManagerChart on (a versions.chart hold
// below it runs a chart without the component).
func (in *Input) skillManager() bool { return in.agentManager() && in.reachesSkillManagerChart() }

// portalHost is the installation whose management-clusters tree hosts the
// portal the platform's portal section is written into (hostedPortal); empty
// when there is none.
func (in *Input) portalHost() string {
	if p := in.hostedPortal(); p != nil {
		return p.Installation
	}
	return ""
}

// hostedPortal is the portal the platform's portal section is written into:
// the portal hosted on this installation itself; else the organisation's
// portal on a sibling that is not hand-kept (a customer aggregator's); else
// none. A hand-kept sibling portal — the hub's Dev Portal — carries its own
// section for the installations it proxies and takes no other installation's
// Component; nor does another organisation's portal.
func (in *Input) hostedPortal() *PortalRef {
	for i := range in.Installation.Portals {
		if p := &in.Installation.Portals[i]; p.Installation == in.Installation.Name {
			return p
		}
	}
	for i := range in.Installation.Portals {
		if p := &in.Installation.Portals[i]; p.Customer == in.Installation.Customer && !p.HandKept {
			return p
		}
	}
	return nil
}

// chartSemver is the range patched onto the agent-platform OCIRepository: the 4
// line pins itself, its release candidates included where the installation
// runs them; the 3 line runs the base's range.
func (in *Input) chartSemver() string {
	if in.Installation.ChartLine != lineFour {
		return ""
	}
	if in.ReleaseCandidates {
		return ">=4.0.0-0 <5.0.0-0"
	}
	return ">=4.0.0 <5.0.0"
}

// releaseTag is render.ReleaseTagFilter compiled: the tags the filter admits.
var releaseTag = regexp.MustCompile(render.ReleaseTagFilter)

// releaseFilterAdmits says whether the release tag filter has anything to
// select beside the OCIRepository's semver: a range, or an exact version the
// filter admits (a stable release or a candidate). An exact hold on a
// development build (X.Y.Z-r<hash>t<time>h<sha>) is one the filter would
// exclude, so Flux would resolve no tag at all: the pin is written alone.
func releaseFilterAdmits(semver string) bool {
	if _, err := semverlib.StrictNewVersion(strings.TrimPrefix(semver, "v")); err != nil {
		return true
	}
	return releaseTag.MatchString(semver)
}

// refuseOffLineFour refuses input, a choice of the 4 chart line's, on an
// installation the record puts on another line.
func (in *Input) refuseOffLineFour(input string) error {
	return refuse(fmt.Sprintf("%s is the 4 chart line's, and this installation runs the %s line; the record's chart line decides", describe(input), in.Installation.ChartLine))
}

// skillManagerChartChoice is an input the person chose, or not, that the
// meta chart takes from skillManagerChart on; what says what the input does.
// anyChart marks an input every 4 chart takes (a components toggle, open in
// the values schema of every release), so no chart gates it.
type skillManagerChartChoice struct {
	chosen      bool
	input, what string
	anyChart    bool
}

// checkSkillManagerChart refuses each chosen input outside the 4 chart
// line, where the fleet policy does not run component (runs), and, unless
// any chart takes it, with a versions.chart hold below skillManagerChart.
func (in *Input) checkSkillManagerChart(component string, runs bool, choices ...skillManagerChartChoice) error {
	for _, c := range choices {
		if !c.chosen {
			continue
		}
		if in.Installation.ChartLine != lineFour {
			return in.refuseOffLineFour(c.input)
		}
		if !runs {
			return refuse(fmt.Sprintf("%s %s, and the fleet policy runs no %s on %s's installations", describe(c.input), c.what, component, in.Installation.Customer))
		}
		if c.anyChart {
			continue
		}
		if !holdAdmits(in.Versions.Chart, skillManagerChart) {
			return refuse(fmt.Sprintf("%s needs the meta chart %s or later, which runs the skill-manager and the default agent, and %s holds it at %s; move or lift the hold first", describe(c.input), skillManagerChart, describe("versions.chart"), in.Versions.Chart))
		}
	}
	return nil
}

// skillManagerChart is the first meta chart that runs the skill-manager and
// ships the default agent (giantswarm/agent-platform#1265), its first release
// candidate with the keys; its release, agent-platform 4.179.0, is stable.
// Its values schema refuses skillManager, skill-manager and defaultAgent
// below it.
const skillManagerChart = "4.179.0-rc.9"

// reachesSkillManagerChart says whether the meta chart the installation
// resolves to may be skillManagerChart or later: the 4 line and no
// versions.chart hold below it.
func (in *Input) reachesSkillManagerChart() bool {
	return in.Installation.ChartLine == lineFour && holdAdmits(in.Versions.Chart, skillManagerChart)
}

// agentManagerViaSkillManager is the first agent-manager release that takes
// its skills from the skill-manager (the meta chart's
// agent-platform.agentManager.skillManagerFloor, behind its viaSkillManager).
const agentManagerViaSkillManager = "2.24.0"

// platformSkillsRepository is the platform's own skill source, which the
// meta chart lists first (skills.platformSource, never turned off by this
// definition) and fails the render on a skill source naming it.
const platformSkillsRepository = "https://github.com/giantswarm/agent-platform"

// namesPlatformSkills says whether a skill source's URL names the platform's
// own repository, compared as the meta chart does (no trailing "/" or ".git").
func namesPlatformSkills(url string) bool {
	return strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(url, "/"), ".git"), "/") == platformSkillsRepository
}

// agentManagerViaSkillManagerChart is the first meta chart whose default
// components.agent-manager.versionRange starts at agentManagerViaSkillManager
// (giantswarm/agent-platform#1371), its first release candidate with it; its
// release is 4.180.0. The default ranges of the releases: 4.179.0
// ">=2.22.0 <3.0.0", 4.180.0 ">=2.24.0 <3.0.0", 4.181.0 ">=3.0.0 <4.0.0".
const agentManagerViaSkillManagerChart = "4.180.0-rc.2"

// agentManagerViaSkillManagerRelease is the release of
// agentManagerViaSkillManagerChart, the one a refusal names.
const agentManagerViaSkillManagerRelease = "4.180.0"

// takesSkillsFromSkillManager says whether the agent-manager takes its skills
// from the skill-manager, as the meta chart decides it
// (agent-platform.agentManager.viaSkillManager): on a chart with the
// skill-manager, the floor of components.agent-manager.versionRange at
// agentManagerViaSkillManager or later. A versions.components.agent-manager
// hold sets that range; without one the chart's default stands, which starts
// there from agentManagerViaSkillManagerChart on, so a meta chart the
// installation may resolve at or above it takes the skills from the
// skill-manager.
func (in *Input) takesSkillsFromSkillManager() bool {
	if !in.reachesSkillManagerChart() {
		return false
	}
	if hold := in.Versions.Components[componentAgentManager]; hold != "" {
		return componentFloorAtLeast(hold, agentManagerViaSkillManager)
	}
	return holdAdmits(in.Versions.Chart, agentManagerViaSkillManagerChart)
}

// checkSkillSourceConflicts refuses a skill source naming the platform's own
// repository where the meta chart lists it itself: a skillManager.sources
// entry, and an agentManager.skills.repositories entry on a chart with the
// skill-manager; agentManager.skills.repositories where the agent-manager
// takes its skills from the skill-manager, on which the meta chart fails;
// and agentManager.skills.repositories beside skillManager.sources. The
// meta chart takes both lists (an agent-manager below
// agentManagerViaSkillManager reads its own list in place of the sources, the
// skill-manager the sources); refusing the pair is this definition's choice,
// so one reconcile moves an installation and no state leaves the two
// consumers with lists that differ.
func (in *Input) checkSkillSourceConflicts() error {
	for i, s := range in.SkillManagerSources {
		if namesPlatformSkills(s.URL) {
			return refuse(fmt.Sprintf("%s entry %d (%s) names the platform's own skill repository, which the meta chart already lists read-only at its release; remove the entry", describe("skillManager.sources"), i, s.URL))
		}
	}
	if in.reachesSkillManagerChart() {
		for i, url := range in.AgentManagerSkills.Repositories {
			if namesPlatformSkills(url) {
				return refuse(fmt.Sprintf("%s entry %d (%s) names the platform's own skill repository, which the meta chart from %s on already lists read-only at its release; remove the entry", describe("agentManager.skills.repositories"), i, url, skillManagerChart))
			}
		}
	}
	if len(in.AgentManagerSkills.Repositories) > 0 && in.takesSkillsFromSkillManager() {
		if in.Versions.Components[componentAgentManager] != "" {
			return refuse(fmt.Sprintf("%s is set, and %s holds the agent-manager at %s or later, which takes its skills from the skill-manager, so the meta chart fails on the list; move it into skillManager.sources, or hold the agent-manager below %s", describe("agentManager.skills.repositories"), describe("versions.components.agent-manager"), agentManagerViaSkillManager, agentManagerViaSkillManager))
		}
		return refuse(fmt.Sprintf("%s is set, and the meta chart this installation gets is %s or later (from its candidate %s), whose default agent-manager range starts at %s, which takes its skills from the skill-manager, so the meta chart fails on the list; move the list to the skill-manager's sources, skillManager.sources, and empty %s in the same reconcile, or hold versions.chart below %s", describe("agentManager.skills.repositories"), agentManagerViaSkillManagerRelease, agentManagerViaSkillManagerChart, agentManagerViaSkillManager, describe("agentManager.skills.repositories"), agentManagerViaSkillManagerChart))
	}
	if len(in.SkillManagerSources) > 0 && len(in.AgentManagerSkills.Repositories) > 0 {
		return refuse(fmt.Sprintf("%s and %s are both set. The meta chart takes both, but an agent-manager below %s (a hold, or the meta chart's default range before %s) then reads its own list and the skill-manager the sources, two lists that can differ; this definition keeps one list: move the agent-manager's list into skillManager.sources and empty it in the same reconcile", describe("skillManager.sources"), describe("agentManager.skills.repositories"), agentManagerViaSkillManager, agentManagerViaSkillManagerRelease))
	}
	return nil
}

// componentFloorAtLeast says whether the floor of a component's version
// hold is version or later, its release candidates included, as the meta
// chart reads it (agent-platform.componentFloorAtLeast over
// agent-platform.semverRangeFloor): the version of the first term that is no
// upper bound and reads as a version, its >=, >, ^, ~ or = taken off, the
// pre-release stripped. No hold, or one without a floor, is false.
func componentFloorAtLeast(hold, version string) bool {
	for _, term := range strings.Fields(strings.ReplaceAll(hold, ",", " ")) {
		if strings.HasPrefix(term, "<") {
			continue
		}
		v := strings.TrimPrefix(term, ">=")
		for _, p := range []string{">", "^", "~", "=", "v"} {
			v = strings.TrimPrefix(v, p)
		}
		floor, err := semverlib.StrictNewVersion(v)
		if err != nil {
			continue
		}
		release, _ := floor.SetPrerelease("")
		return !release.LessThan(semverlib.MustParse(version))
	}
	return false
}

// modelFreeChart is the first meta chart that declares no model
// (giantswarm/agent-platform#1295): it refuses kagent.providers,
// kagent.defaultModelConfig and kagent.modelConfigs, and writes providers:
// false into the kagent release, so kagent renders no default-model-config.
// The release candidate counts: the installations that run the release
// candidates reach it first, the others with 4.175.0.
const modelFreeChart = "4.175.0-rc.21"

// declaresModels says whether the meta chart the installation resolves to
// still takes kagent's model provider from the patch: the 3 line, or a hold
// of the chart (versions.chart) that resolves below modelFreeChart. The 4
// line's range resolves to its newest release.
func (in *Input) declaresModels() bool {
	if in.Installation.ChartLine != lineFour {
		return true
	}
	return !holdAdmits(in.Versions.Chart, modelFreeChart)
}

// readableHold says whether hold is empty, a version, or a semver range.
func readableHold(hold string) bool {
	if hold == "" {
		return true
	}
	if _, err := semverlib.StrictNewVersion(strings.TrimPrefix(hold, "v")); err == nil {
		return true
	}
	_, err := semverlib.NewConstraint(hold)
	return err == nil
}

// holdAdmits says whether a version hold lets Flux resolve a release at or
// above floor: no hold, an exact version at or above it, or a constraint that
// admits a version at or above it on the floor's major line. Releases exist
// only on that line, so a constraint is checked at the floor, its release,
// the line's far end, and each version on the line it names and the patch
// after that one, so a range bounded above the floor admits too. A hold that
// is neither a version nor a constraint admits nothing.
func holdAdmits(hold, floor string) bool {
	if hold == "" {
		return true
	}
	min := semverlib.MustParse(floor)
	if v, err := semverlib.StrictNewVersion(strings.TrimPrefix(hold, "v")); err == nil {
		return !v.LessThan(min)
	}
	c, err := semverlib.NewConstraint(hold)
	if err != nil {
		return false
	}
	release, _ := min.SetPrerelease("")
	lineEnd := semverlib.New(min.Major(), 999999, 0, "", "")
	candidates := []*semverlib.Version{min, &release, lineEnd}
	for _, named := range constraintVersion.FindAllString(hold, -1) {
		v, err := semverlib.NewVersion(named)
		if err != nil {
			continue
		}
		next := v.IncPatch()
		candidates = append(candidates, v, &next)
	}
	for _, v := range candidates {
		if v.Major() == min.Major() && !v.LessThan(min) && c.Check(v) {
			return true
		}
	}
	return false
}

// constraintVersion matches the versions a semver constraint names, a
// wildcard's numeric part included (4.178 of 4.178.x).
var constraintVersion = regexp.MustCompile(`v?\d+(\.\d+){0,2}(-[0-9A-Za-z.-]+)?`)

// holdComment is the comment a held version carries in the file: the reason
// on record or typed for it (versions.reasons.*), else the generic one naming
// the input that keeps it and how it moves.
func holdComment(input, reason string) string {
	if reason != "" {
		return reason
	}
	return "Held by the input versions." + input + ": a reconcile keeps it; --input versions." + input + "=<version> moves it, an empty value lifts it."
}

// commentLines is text as YAML comment lines, one per line of text.
func commentLines(text string) string {
	var b strings.Builder
	for _, line := range strings.Split(text, "\n") {
		b.WriteString(strings.TrimRight("# "+line, " ") + "\n")
	}
	return b.String()
}

// check applies the rules the schema cannot express to the supplied secret
// values: what the policy has the person supply is there and nothing else is.
func (in *Input) check(secrets map[string]string) error {
	needed := in.suppliedSecretFields()
	for _, field := range needed {
		if secrets[field] == "" {
			return fmt.Errorf("%w: %s", ErrEmptySecret, field)
		}
	}
	for field, value := range secrets {
		if !slices.Contains(needed, field) {
			return fmt.Errorf("%w: %s", ErrUnknownSecret, field)
		}
		if value == "" {
			return fmt.Errorf("%w: %s", ErrEmptySecret, field)
		}
	}
	return nil
}

// suppliedSecretFields lists the secret values the person supplies for this
// installation, by field name: the Slack app's credentials where the gateway
// runs, the chat's Anthropic API key where the portal runs the chat, and
// nothing else — an installation without a Slack app or a chat commits with
// no supplied secret. Everything else the platform needs is generated by the
// commit step from the placeholders in the fileset; the model key is never
// supplied, its Secret is the installation's own (CustomerActions).
func (in *Input) suppliedSecretFields() []string {
	fields := append(in.componentSecretFields(), in.chatSecretFields()...)
	sort.Strings(fields)
	return fields
}
