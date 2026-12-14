package agentplatform

import (
	"fmt"
	"slices"
	"strings"

	semverlib "github.com/Masterminds/semver/v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// What the installation registers with muster beyond the platform's own: its
// servers, as MCPServer objects under extras/agent-platform/mcpservers/, and
// its clients with a stable callback, as ConfigMaps under
// extras/agent-platform/mcpclients/. Both are facts of the record
// (installation.mcpServers, installation.mcpClients): the definition renders
// nothing per server, reads each server's state live, and renders the muster
// values the registrations decide; a confidential client it renders whole:
// its Dex client, the client's Secret and muster's audience (confidential).

// authExchange is the auth mode of a registered server muster exchanges the
// person's token for, in the agent-platform-mcps chart's words (the others:
// none, forward, oauth).
const authExchange = "exchange"

// RegisteredServer is an MCP server registered on the installation beyond
// the platform's own three: an MCPServer object on record.
type RegisteredServer struct {
	Name string `json:"name"`
	// Namespace is the object's namespace (metadata.namespace) as written;
	// empty, muster's own (platformNamespace).
	Namespace string `json:"namespace,omitempty"`
	URL       string `json:"url"`
	// Auth is how muster authenticates to it: none, forward, exchange or oauth.
	Auth string `json:"auth"`
	// DexTokenEndpoint is, for exchange, the Dex the exchange runs at.
	DexTokenEndpoint string `json:"dexTokenEndpoint,omitempty"`
	// GitHubGrant says, for oauth, that the server holds the person's own
	// GitHub grant: GitHub's authorization server, grants scoped to the
	// person (github.go).
	GitHubGrant bool `json:"githubGrant,omitempty"`
	// ToolPrefix is the prefix muster exposes the server's tools under
	// (spec.toolPrefix); empty, the server's name.
	ToolPrefix string `json:"toolPrefix,omitempty"`
	// Board says the server serves the roadmap board: pro, by muster's type
	// label (hive.go).
	Board bool `json:"board,omitempty"`
}

// namespace is the namespace the server's MCPServer object is in: its own,
// or muster's where the object names none.
func (s RegisteredServer) namespace() string {
	if s.Namespace == "" {
		return platformNamespace
	}
	return s.Namespace
}

// outsideMuster says whether the server's object is outside muster's
// namespace (public-agents, once its connectors move there, or an
// organization's): muster keys such a server <namespace>/<name>, and names
// its tools x_<namespace>_<prefix>_<tool>, or x_<prefix>_<tool> for a server
// of public-agents where muster takes it as a platform namespace
// (exposesPlainPublicAgents).
func (s RegisteredServer) outsideMuster() bool { return s.namespace() != platformNamespace }

// The releases from which muster exposes the servers of public-agents
// without the namespace segment, as the meta chart derives it
// (agent-platform.muster.organizations, giantswarm/agent-platform#1679):
//   - platformNamespacesChart, the first meta chart that derives
//     muster.platformNamespaces, its first release candidate with it; its
//     release, 4.202.0, is also the first whose default muster range starts
//     at 5.78.0 (">=5.78.0 <6.0.0");
//   - platformNamespacesMuster, the first muster of the 5.x line that takes
//     muster.platformNamespaces (giantswarm/muster#2143), read with its
//     pre-release ignored, as the chart does;
//   - platformNamespacesMuster6, the first of the 6.x line
//     (giantswarm/muster#2142), read with its release candidate number: the
//     6.0.0 release candidates before it refuse the key.
const (
	platformNamespacesChart   = "4.202.0-rc.3"
	platformNamespacesMuster  = "5.78.0-rc.1"
	platformNamespacesMuster6 = "6.0.0-rc.76"
)

// exposesPlainPublicAgents says whether this installation's muster exposes
// the servers of public-agents without the namespace segment, x_<prefix>_<tool>
// in place of x_public-agents_<prefix>_<tool>, as the meta chart decides it
// (agent-platform.muster.organizations derives muster.platformNamespaces
// [public-agents]): the organizations on, a meta chart at or above
// platformNamespacesChart, and muster's range taking the key — the
// versions.components.muster hold (musterTakesPlatformNamespaces), else the
// meta chart's default, which starts at 5.78.0 from that chart on.
func (in *Input) exposesPlainPublicAgents() bool {
	if !in.Organizations.Enabled || !holdAdmits(in.Versions.Chart, platformNamespacesChart) {
		return false
	}
	if hold := in.Versions.Components[componentMuster]; hold != "" {
		return musterTakesPlatformNamespaces(hold, in.ReleaseCandidates)
	}
	return true
}

// musterTakesPlatformNamespaces says whether a muster hold takes
// muster.platformNamespaces, as the meta chart reads it
// (agent-platform.muster.takesPlatformNamespaces): the floor of each
// alternative (split on "||") at or above the release of its line, an
// alternative without a floor never holding. On the 5.x line the floor's
// pre-release is ignored; on the 6.x line it counts, and with release
// candidates (gitops.prereleases, widened) a floor without one is read as
// its -0, below platformNamespacesMuster6.
func musterTakesPlatformNamespaces(hold string, widened bool) bool {
	floor5, _ := semverlib.MustParse(platformNamespacesMuster).SetPrerelease("")
	floor6 := semverlib.MustParse(platformNamespacesMuster6)
	for _, alt := range strings.Split(hold, "||") {
		floor := alternativeFloor(alt)
		if floor == nil {
			return false
		}
		if floor.Major() < 6 {
			release, _ := floor.SetPrerelease("")
			if release.LessThan(&floor5) {
				return false
			}
			continue
		}
		if widened && floor.Prerelease() == "" {
			w, _ := floor.SetPrerelease("0")
			floor = &w
		}
		if floor.LessThan(floor6) {
			return false
		}
	}
	return true
}

// RegisteredClient is an MCP client registered on the installation with a
// stable HTTPS callback: a ConfigMap on record naming its redirect URIs. A
// client with a ClientID is confidential: a Dex client with a secret of its
// own, which the client's operator configures it with, in place of a public
// registration with muster.
type RegisteredClient struct {
	Name         string   `json:"name"`
	RedirectURIs []string `json:"redirectURIs"`
	// ClientID is a confidential client's Dex client id; empty, the client
	// is public.
	ClientID string `json:"clientId,omitempty"`
	// SecretFile is, for a confidential client registered by hand, the file
	// under extras/agent-platform/ that declares its Secret on record: the
	// render adopts it there, so its value stands.
	SecretFile string `json:"secretFile,omitempty"`
}

func (c RegisteredClient) confidential() bool { return c.ClientID != "" }

// confidentialClients are the registered confidential clients, in the
// registrations' order.
func (in *Input) confidentialClients() []RegisteredClient {
	var out []RegisteredClient
	for _, c := range in.Installation.MCPClients {
		if c.confidential() {
			out = append(out, c)
		}
	}
	return out
}

// confidentialDexClient is a confidential client's entry of the dex-app
// patch's oidc.extraStaticClients: its id, the registration's name and
// redirect URIs, and its secret referenced from dex-client-<id>.
func confidentialDexClient(c RegisteredClient) render.Map {
	return render.Map{e("id", c.ClientID), e("name", c.Name), e("redirectURIs", c.RedirectURIs), e("secretRef", dexClientRef(c.ClientID))}
}

// confidentialSecretName is the generated value of a confidential client's
// secret, drawn once and read by the client's operator from the cluster.
func confidentialSecretName(c RegisteredClient) string { return c.ClientID + "-dex-client-secret" }

func (in *Input) registeredExchange() bool {
	for _, s := range in.Installation.MCPServers {
		if s.Auth == authExchange {
			return true
		}
	}
	return false
}

// clientRedirectURIs are the redirect URIs of every registered public
// client, in the registrations' order: muster's allowlist for dynamic
// registration of a client with a stable callback
// (muster.muster.oauth.server.trustedPublicRegistrationRedirectURIs). A
// confidential client registers with Dex, not with muster.
func (in *Input) clientRedirectURIs() []string {
	var uris []string
	for _, c := range in.Installation.MCPClients {
		if !c.confidential() {
			uris = append(uris, c.RedirectURIs...)
		}
	}
	return uris
}

// checkConfidentialClients refuses a confidential client whose id is a Dex
// client the definition renders for the platform: the registration would
// take over that client's entry, its Secret and its generated value.
func (in *Input) checkConfidentialClients() error {
	platform := []string{in.Installation.MusterClientID, componentMuster, authenticatorClient, componentKagent, render.PortalDexClientID}
	for _, hub := range in.Installation.Federation.Hubs {
		platform = append(platform, in.targetClient(hub))
	}
	for _, c := range in.confidentialClients() {
		if slices.Contains(platform, c.ClientID) {
			return refuse(fmt.Sprintf("%s registers the confidential client %q under the id %s, a Dex client the platform renders itself; give the registration a data.clientId of its own", describe("installation.mcpClients"), c.Name, c.ClientID))
		}
	}
	return nil
}

// alternativeFloor is the floor of one alternative of a version hold, as the
// meta chart reads it (agent-platform.semverRangeFloor): the version of its
// first term that is no upper bound and reads as a version, its >=, >, ^, ~
// or = taken off, its pre-release kept; a version with build metadata does
// not read as one there. nil without one.
func alternativeFloor(alt string) *semverlib.Version {
	for _, term := range strings.Fields(strings.ReplaceAll(alt, ",", " ")) {
		if strings.HasPrefix(term, "<") {
			continue
		}
		v := strings.TrimPrefix(term, ">=")
		for _, p := range []string{">", "^", "~", "=", "v"} {
			v = strings.TrimPrefix(v, p)
		}
		if floor, err := semverlib.StrictNewVersion(v); err == nil && floor.Metadata() == "" {
			return floor
		}
	}
	return nil
}
