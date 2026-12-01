package render

// The developer portal as the two definitions that touch it agree on it. The
// customer-portal definition renders the portal; the agent-platform definition
// renders the platform's section of it as a kustomize Component and, when the
// platform is enabled, owns the installation's dex-app configmap patch and so
// carries the portal's Dex client in it; the client's Secret stays the
// customer-portal definition's file. Both build the entry and the Component's
// name here, so the two filesets agree byte for byte and no path or object is
// rendered by both.

const (
	// PortalDexClientID is the portal's Dex client id on every installation
	// that hosts a portal.
	PortalDexClientID = "backstage"
	// PortalDexClientSecretFile is the file the customer-portal definition
	// renders the portal client's Secret (dex-client-backstage, in Dex's
	// namespace) into, in the portal's directory; the agent-platform
	// definition references the Secret and renders the client only where it
	// is on record (installation.portalClientSecret).
	PortalDexClientSecretFile = "dex-client-backstage-secret.enc.yaml" // #nosec G101 -- a file name, not a value
	// PortalServiceAccount is the ServiceAccount a portal's pods run as
	// where its values set no other chart name: the backstage chart's
	// default name, which the customer-portal definition never overrides.
	PortalServiceAccount = "backstage"
	// PortalDexClientName is the client's display name in Dex.
	PortalDexClientName = "Dev Portal"
	// DexSecretKey is the key every Dex client Secret carries.
	DexSecretKey = "secret"
	// DexNamespace is where an installation's Dex runs and reads client Secrets.
	DexNamespace = "giantswarm"
	// PortalDir is the portal's own directory under its extras/backstage/:
	// the kustomization, the app-config and values ConfigMaps and the Secrets
	// the customer-portal definition renders, listed by the tree's
	// kustomization.
	PortalDir = "backstage"
	// PortalPlatformDir is the platform's directory under the portal's
	// extras/backstage/: the kustomize Component the agent-platform definition
	// renders and the portal's kustomization lists.
	PortalPlatformDir = "agent-platform"
	// PortalGrafanaProxy is the portal's proxy endpoint for its Grafana
	// plugin, the path the plugin's dashboards card reads Grafana's search
	// API through. The customer-portal definition renders the entry where
	// the plugin is wired; its presence on record is the fact the plugin
	// reads back as wired and the agent-platform definition reads for the
	// portal's extension list.
	PortalGrafanaProxy = "/grafana/api"
	// portalSharedConfig is the fleet base's shared config the portal's
	// app-config includes by anchor.
	portalSharedConfig = "shared-config.yaml#"
	// portalExtensions is the anchor of the fleet's baseline extension list;
	// the anchors of its supersets append one suffix per addition.
	portalExtensions                  = "extensions"
	portalExtensionsAgentPlatform     = "AgentPlatform"
	portalExtensionsAiChat            = "AiChat"
	portalExtensionsHive              = "Hive"
	portalExtensionsGrafanaDashboards = "GrafanaDashboards"
)

// PortalSharedInclude is the $include of one anchor of the fleet base's
// shared-config.yaml.
func PortalSharedInclude(anchor string) string { return portalSharedConfig + anchor }

// PortalExtensionsInclude is the $include of the portal's extension list.
// Backstage replaces app.extensions wholesale per app-config file and
// $include cannot append to a list, so the fleet's shared config carries one
// full list per combination, named by what it adds to the baseline: the
// agent platform's section where the platform runs, the AI chat's page and
// drawer where the platform's section carries the chat (the chat is the
// platform's, and the fleet carries no list with the chat without the
// platform's section, so the suffix follows the platform's), the Hive pages
// (Plans, Roadmap and the product magazine) where the platform's section
// carries them (they read GitHub and the board through the platform's
// muster, so their suffix follows the platform's too), the Grafana
// dashboards card where the portal's Grafana plugin is wired (the card reads
// through PortalGrafanaProxy and is disabled in the app until switched on).
// The customer-portal definition includes the list without the platform in
// the portal's app-config; the agent-platform definition's Component includes
// the one with it in its fragment, which wins.
func PortalExtensionsInclude(agentPlatform, aiChat, hive, grafanaWired bool) string {
	anchor := portalExtensions
	if agentPlatform {
		anchor += portalExtensionsAgentPlatform
		if aiChat {
			anchor += portalExtensionsAiChat
		}
		if hive {
			anchor += portalExtensionsHive
		}
	}
	if grafanaWired {
		anchor += portalExtensionsGrafanaDashboards
	}
	return PortalSharedInclude(anchor)
}

// DexClientSecretName is the Secret in Dex's namespace that carries a
// component's client secret.
func DexClientSecretName(component string) string { return "dex-client-" + component }

// DexClientSecretFile is that Secret's file name; it matches the fleet's
// .sops.yaml rules (.*(secret|credential).*) and the commit step's secret-file test.
func DexClientSecretFile(component string) string {
	return DexClientSecretName(component) + "-secret.yaml"
}

// DexClientSecretKind and DexClientSecretLength are the shape of every Dex
// client secret: [A-Za-z0-9] reads the same whether or not a client
// form-encodes it for client_secret_basic, which Dex decodes (RFC 6749
// §2.3.1); 43 characters carry about 256 bits.
const (
	DexClientSecretKind   = Alphanumeric
	DexClientSecretLength = 43
)

// DexClientSecretKey is the key of a Secret that carries the Dex client
// secret valueName, on the Dex side or the workload's.
func DexClientSecretKey(key, valueName string) SecretKey {
	return GeneratedKey(key, valueName, DexClientSecretKind, DexClientSecretLength)
}

// DexClientSecret renders the Dex-side Secret of a client whose secret is the
// generated value valueName, shared with the workload's own Secret.
func DexClientSecret(component, valueName string) File {
	return Secret(DexClientSecretName(component), DexNamespace, nil, DexClientSecretKey(DexSecretKey, valueName))
}

// DexClientSecretRef is a client's secret reference in the dex-app configmap
// patch: the Secret in Dex's namespace that carries it and the key.
func DexClientSecretRef(component string) Map {
	return Map{{Key: keyName, Value: DexClientSecretName(component)}, {Key: keyKey, Value: DexSecretKey}}
}

// PortalAuthProvider is the portal's sign-in provider on an installation's
// Dex, named as every installation-hosted portal names it.
func PortalAuthProvider(installation string) string { return "oidc-" + installation }

// PortalRedirectURI is where Dex sends the portal's login back to: the
// provider's handler frame.
func PortalRedirectURI(domain, installation string) string {
	return "https://" + domain + "/api/auth/" + PortalAuthProvider(installation) + "/handler/frame"
}

// PortalDexClient is the portal's entry in the dex-app configmap patch's
// oidc.extraStaticClients: the client id, its redirect URI on the portal's
// domain and a reference to the Secret the customer-portal definition renders
// in Dex's namespace.
func PortalDexClient(domain, installation string) Map {
	return ExtraStaticClient(PortalDexClientID, PortalDexClientName,
		Entry{Key: "redirectURIs", Value: []string{PortalRedirectURI(domain, installation)}},
		Entry{Key: keySecretRef, Value: DexClientSecretRef(PortalDexClientID)})
}

// ExtraStaticClient is an entry of the dex-app configmap patch's
// oidc.extraStaticClients: the client's id and name, then what the client
// carries beside them (its redirect URIs, its secret reference).
func ExtraStaticClient(id, name string, rest ...Entry) Map {
	return append(Map{{Key: "id", Value: id}, {Key: keyName, Value: name}}, rest...)
}

// ClientsByID is the dex-app values' oidc.extraStaticClients map of clients:
// each entry keyed by its id, without the id, so the entries of several
// values sources merge by client id. Entries come in the given order.
func ClientsByID(clients []Map) Map {
	out := make(Map, 0, len(clients))
	for _, c := range clients {
		var id string
		body := make(Map, 0, len(c))
		for _, e := range c {
			if e.Key == "id" {
				id, _ = e.Value.(string)
				continue
			}
			body = append(body, e)
		}
		out = append(out, Entry{Key: id, Value: body})
	}
	return out
}

// PortalPlatformComponent is the entry the portal's extras/backstage/kustomization.yaml
// lists under components for the platform's directory.
func PortalPlatformComponent() string { return "./" + PortalPlatformDir + "/" }

// TunnelServiceHost is the in-cluster host of a tunnelled app's Service on a
// hub, the way the agent-platform definition names it and a portal's
// kubernetes plugin reaches a private installation's API through it:
// <app>-<installation>.agent-platform.svc.cluster.local:8443.
func TunnelServiceHost(app, installation string) string {
	return TunnelHost(app+"-"+installation, "agent-platform")
}
