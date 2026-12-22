package agentplatform

import (
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The klaus-gateway and cluster-manager components. The fleet policy
// (policy.yaml) runs the gateway on the installations with a Slack app and
// the cluster-manager where an organisation's list names it; where one runs,
// its values in the configmap patch and the Secrets its chart reads are data
// here. The gateway's shape is the policy's, its routes, URLs and Slack mode
// derive from the installation facts; its Slack credentials are supplied by
// the person, its OBO keys generated. The cluster-manager's egress derives
// from the provider, its commit mode is the person's choice.

const (
	// klausGatewayOBOSecret carries the gateway's HMAC keys for the
	// on-behalf-of links: state-key signs the login state, store-key encrypts
	// the link store. The chart mounts it as obo.existingSecret.
	klausGatewayOBOSecret = "klaus-gateway-obo-keys" // #nosec G101 -- a Secret name, not a value
	// klausGatewaySlackSecret carries the Slack app's credentials under the
	// keys the chart reads: bot-token, signing-secret and, in socket mode,
	// app-token.
	klausGatewaySlackSecret = "klaus-gateway-slack-credentials" // #nosec G101 -- a Secret name, not a value
	// slackDMMode is how the gateway treats direct messages: it serves them.
	slackDMMode = "serve"
	// slackSocketMode is the Slack mode in which the gateway connects out to
	// Slack with the app-level token and needs no route: a private
	// installation's, whose ingress Slack cannot reach.
	slackSocketMode = "socketmode"
	// slackEventsMode is the Slack mode in which Slack calls the gateway over
	// its public route: a public installation's.
	slackEventsMode = "events"
	// fieldSlack prefixes the supplied Slack credential fields.
	fieldSlack = "klausGateway.slack."
)

// teamLabels mark the platform team's Secrets.
var teamLabels = map[string]string{"application.giantswarm.io/team": "bumblebee"}

// slackMode is how the gateway talks to Slack, a fact of the record rather
// than a policy: socket mode where the installation is private (Slack cannot
// reach a private ingress with events), events mode over the public route
// elsewhere.
func (in *Input) slackMode() string {
	if in.Installation.Private {
		return slackSocketMode
	}
	return slackEventsMode
}

// slackSecretKeys are the keys of the Slack Secret, supplied by the person as
// klausGateway.slack.<key>: the app's bot token and signing secret, and in
// socket mode its app-level token.
func (in *Input) slackSecretKeys() []string {
	keys := []string{"bot-token", "signing-secret"}
	if in.slackMode() == slackSocketMode {
		keys = append(keys, "app-token")
	}
	return keys
}

// componentSecretFields are the supplied secret values the components need:
// the Slack app's credentials where the gateway runs.
func (in *Input) componentSecretFields() []string {
	if !in.slackGateway() {
		return nil
	}
	var fields []string
	for _, k := range in.slackSecretKeys() {
		fields = append(fields, fieldSlack+k)
	}
	return fields
}

// componentToggles adds the policy's components to the components map.
func (in *Input) componentToggles(components render.Map) render.Map {
	if in.klausGateway() {
		components = append(components, e(componentKlausGateway, render.Map{e("enabled", true)}))
	}
	if in.clusterManager() {
		components = append(components, e(componentClusterManager, render.Map{e("enabled", true)}))
	}
	if in.ConnectorManager.Enabled {
		components = append(components, e(componentConnectorManager, render.Map{e("enabled", true)}))
	}
	return components
}

// componentValues appends the enabled components' values to the configmap patch.
func (in *Input) componentValues(m render.Map) render.Map {
	if v := in.agentManagerValues(); len(v) > 0 {
		m = append(m, e(componentAgentManager, v))
	}
	if in.agentManagerRoute() {
		m = append(m, e("agentManager", in.agentManagerRouteValues()))
	}
	if in.klausGateway() {
		m = append(m, e("klausGateway", in.withA2AServerToken(in.klausGatewayValues())))
	}
	if in.clusterManager() {
		m = append(m, e(componentClusterManager, in.clusterManagerValues()))
		if np := in.clusterManagerNetworkPolicy(); len(np) > 0 {
			m = append(m, e("clusterManager", render.Map{e("networkPolicy", np)}))
		}
	}
	if in.modelManager() {
		var values render.Map
		if in.ModelManagerOAuthSignIn {
			authorizationServer := render.Map{e("openIDProvider", render.Map{
				e("client", render.Map{
					e("id", componentModelManager),
					e("secretKeyRef", render.Map{e("name", managerDexClientSecret(componentModelManager)), e("key", managerDexClientSecretKey)}),
				}),
			})}
			values = in.managerOAuthValues(authorizationServer, render.Map{e("requireResourceAccessTokens", true)})
		}
		if in.ModelManagerTokenExchange {
			values = append(values, e("github", in.managerGrantValues(componentModelManager)))
		}
		if app := in.modelManagerGitHubClient; app.ClientID != "" {
			values = append(values, e("github", render.Map{e("oauth", render.Map{e("client", app.values())})}))
		}
		if len(values) > 0 {
			m = append(m, e(componentModelManager, values))
		}
	}
	if values := in.connectorManagerValues(); len(values) > 0 {
		m = append(m, e(componentConnectorManager, values))
	}
	return m
}

// agentManagerValues is the agent-manager's section where it runs: on the 3
// line its OAuth section, and with the person's choice its commit mode. Its
// egress to GitHub's API is the connectivity chart's default (skill
// discovery), so commit mode adds none.
func (in *Input) agentManagerValues() render.Map {
	var m render.Map
	if !in.agentManager() {
		return m
	}
	if in.Installation.ChartLine == lineThree {
		m = append(m, e("oauth", in.managerOAuth(componentAgentManager)))
	}
	if skills := in.agentManagerSkills(); len(skills) > 0 {
		m = append(m, e("skills", skills))
	}
	m = append(m, in.organizationsAgentManager()...)
	if in.AgentManagerTokenExchange {
		m = append(m, e("github", render.Map{e("enabled", true), e("tokenExchange", render.Map{
			e("tokenEndpoint", "https://"+in.host("muster")+"/oauth/token"),
			e("audience", managerProviderAppName), e("existingSecret", agentManagerBrokerSecret),
		})}))
	}
	if ui := in.AgentManagerCredentialUI; ui != "" {
		m = append(m, e(keyCredentials, render.Map{e("uiURL", ui)}))
	}
	return m
}

// agentManagerSkills is the agent-manager's skill catalog: the repositories
// list_skills discovers, the skills GitHub App's Secret they are read with and
// the boot credential composed onto every agent with a git skill (named, or
// minted from the App) — each only where the person chose it.
func (in *Input) agentManagerSkills() render.Map {
	var m render.Map
	s := in.AgentManagerSkills
	if len(s.Repositories) > 0 {
		m = append(m, e("repositories", s.Repositories))
	}
	if s.GitHub.App.SecretName != "" {
		m = append(m, e("github", render.Map{e("app", render.Map{e("secretName", s.GitHub.App.SecretName)})}))
	}
	if s.GitAuthSecretName != "" {
		m = append(m, e("gitAuthSecretName", s.GitAuthSecretName))
	}
	if s.MintGitAuthSecret {
		m = append(m, e("mintGitAuthSecret", true))
	}
	return m
}

// klausGatewayValues is the gateway's section: its routing store, its public
// route where Slack calls in (events mode), the OBO links and Slack with their
// Secrets referenced, A2A with the installation's default agent and team
// reviews as the policy shapes them.
func (in *Input) klausGatewayValues() render.Map {
	if !in.slackGateway() {
		return render.Map{
			e("routing", render.Map{e("store", "valkey")}),
			e("slack", render.Map{e("enabled", false)}),
			e("obo", render.Map{e("enabled", false)}),
			e("agentgatewayRoute", render.Map{e("enabled", true), e("hostname", in.host("agentgateway")), e("a2aServer", in.a2aRoute())}),
		}
	}
	g := in.Gateway
	mode := in.slackMode()
	m := render.Map{e("routing", render.Map{e("store", "valkey")})}
	if mode == slackEventsMode {
		route := render.Map{e("enabled", true), e("hostname", in.host("agentgateway"))}
		if in.A2AEntry.Enabled {
			route = append(route, e("a2aServer", in.a2aRoute()))
		}
		m = append(m, e("agentgatewayRoute", route))
	} else if in.A2AEntry.Enabled {
		m = append(m, e("agentgatewayRoute", render.Map{e("enabled", true), e("hostname", in.host("agentgateway")), e("a2aServer", in.a2aRoute())}))
	}
	slack := render.Map{e("enabled", true), e("mode", mode), e("secretName", klausGatewaySlackSecret),
		e("dmMode", slackDMMode), e("channelMode", g.Slack.ChannelMode)}
	if bots := commentedList(in.ContextBots); bots != nil {
		slack = append(slack, render.Entry{Key: "contextBotIDs", Value: bots, Comment: orGeneric(in.ContextBotsComment, "The bots whose posts reach an agent's thread context: the input\nklausGateway.slack.contextBotIDs, read back so a reconcile keeps them.")})
	}
	if names := commentedList(in.ContextBotNames); names != nil {
		slack = append(slack, render.Entry{Key: "contextBotNames", Value: names, Comment: orGeneric(in.ContextBotNamesComment, "The bot names whose posts reach an agent's thread context: the input\nklausGateway.slack.contextBotNames, read back so a reconcile keeps them.")})
	}
	if in.SlashCommand != "" {
		slack = append(slack, render.Entry{Key: "slashCommand", Value: in.SlashCommand, Comment: orGeneric(in.SlashCommandComment, "The slash command the installation's Slack app declares: the input\nklausGateway.slack.slashCommand, read back so a reconcile keeps it.")})
	}
	m = append(m, e("slack", slack))
	m = append(m, e("obo", render.Map{e("enabled", true),
		e("connectors", render.Map{e("enabled", g.OBO.Connectors)}),
		e("existingSecret", klausGatewayOBOSecret),
		e("store", "secret"),
		e("musterUrl", "https://"+in.host("muster")),
		e("callbackBaseUrl", "https://"+in.host("agentgateway"))}))
	m = append(m, e("a2a", render.Map{e("enabled", g.A2A.Enabled), e("defaultAgent", g.A2A.DefaultAgent)}))
	reviews := render.Map{e("enabled", g.Reviews.Enabled)}
	if g.Reviews.Audience != "" {
		reviews = append(reviews, e("audience", g.Reviews.Audience))
	}
	if len(g.Reviews.AllowedCallers) > 0 {
		reviews = append(reviews, e("allowedCallers", g.Reviews.AllowedCallers))
	}
	return append(m, e("reviews", reviews))
}

// commentedList is a list of the person's entries, each with the comment on
// its line; nil where the person chose none.
func commentedList(entries []ContextBot) *yaml.Node {
	if len(entries) == 0 {
		return nil
	}
	list := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, b := range entries {
		entry := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: b.Value}
		if b.Comment != "" {
			entry.LineComment = "# " + b.Comment
		}
		list.Content = append(list.Content, entry)
	}
	return list
}

// orGeneric is the comment above a list: the person's on record or typed,
// else the generic one naming the input.
func orGeneric(person, generic string) string {
	if person != "" {
		return person
	}
	return generic
}

// managerOAuth is a manager's OAuth section on the 3 chart line, where the
// template carries no global identity block: the resource server's public base
// URL under the gateway, the platform's Dex client and its Secret, the
// platform's client ids as the trusted audiences (musterClientIDs).
func (in *Input) managerOAuth(path string) render.Map {
	return render.Map{
		e("baseURL", "https://"+in.host("agentgateway")+"/"+path),
		e("dex", render.Map{e("issuerURL", "https://"+in.host("dex")), e("clientID", in.Installation.MusterClientID)}),
		e("existingSecret", musterOAuthSecret),
		e("trustedAudiences", in.musterClientIDs()),
	}
}

// clusterManagerValues names the installation the manager runs on, on the 3
// line its OAuth section — the 4 line derives issuer, client and secret from
// global.identity where set, else from muster's login, and the base URL from
// the domain — and with the person's choice its commit mode: the person's
// grant of its GitHub App fetched per commit from muster's broker, the node
// pool's pull request opened as the person.
func (in *Input) clusterManagerValues() render.Map {
	m := render.Map{e("installation", render.Map{e("name", in.Installation.Name)})}
	if in.Installation.ChartLine == lineThree {
		m = append(m, e("oauth", in.managerOAuth(componentClusterManager)))
	}
	if in.ClusterManagerTokenExchange {
		m = append(m, e("github", in.managerGrantValues(componentClusterManager)))
	}
	return m
}

// The cluster-manager's egress. The workload clusters' API servers by the
// connectivity chart's provider preset (aws: the CAPA clusters' API server
// load balancers, *.*.elb.amazonaws.com); a provider without a preset opens
// none, as the chart's empty default does. The registry and the Azure blob
// endpoints (release assets, model caches) are the same everywhere; GitHub's
// API (GET /user, the pull request) is commit mode's.
var (
	workloadClusterPresets = map[string]string{providerCAPA: "aws"}
	clusterManagerEgress   = []render.Map{{e("matchName", "gsoci.azurecr.io")}, {e("matchPattern", "*.blob.core.windows.net")}}
	clusterManagerGitHub   = render.Map{e("matchName", "api.github.com")}
)

// clusterManagerNetworkPolicy is the manager's egress as the connectivity
// chart reads it: the provider's preset for the workload clusters' API
// servers, and Cilium FQDN selectors for other egress.
func (in *Input) clusterManagerNetworkPolicy() render.Map {
	m := render.Map{}
	if preset := workloadClusterPresets[in.Installation.Provider]; preset != "" {
		m = append(m, e("workloadClusters", render.Map{e("provider", preset)}))
	}
	egress := slices.Clone(clusterManagerEgress)
	if in.ClusterManagerTokenExchange {
		egress = append(egress, clusterManagerGitHub)
	}
	return append(m, e("egress", render.Map{e("fqdns", egress)}))
}

// componentSecrets adds the enabled components' Secrets to the platform
// extras: the gateway's generated OBO keys and its supplied Slack credentials.
func (in *Input) componentSecrets(add func(file string, f render.File), secrets map[string]string) {
	if !in.slackGateway() {
		return
	}
	add(klausGatewayOBOSecret+".yaml", render.Secret(klausGatewayOBOSecret, platformNamespace, teamLabels,
		in.generated("state-key", "klaus-gateway-obo-state-key", render.Base64, 32),
		in.generated("store-key", "klaus-gateway-obo-store-key", render.Base64, 32)))
	var keys []render.SecretKey
	for _, k := range in.slackSecretKeys() {
		keys = append(keys, render.ValueKey(k, secrets[fieldSlack+k]))
	}
	add(klausGatewaySlackSecret+".yaml", render.Secret(klausGatewaySlackSecret, platformNamespace, teamLabels, keys...))
}
