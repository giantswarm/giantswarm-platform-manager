package installations

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/render"
	"github.com/giantswarm/giantswarm-platform-manager/render/agentplatform"
	"github.com/giantswarm/giantswarm-platform-manager/render/mcpservers"
)

// The facts a definition derives from the portals' app-configs — which portals
// sign people in on an installation, whose broker exchanges tokens into it,
// and which installations its own muster brokers for — are read here, once per
// inspection, and land on the Report as installation facts (Facts): a
// definition names them under installation in its schema and never asks a
// person for them.

// Portal is a developer portal on record: the installation hosting it and its
// organisation, its hostname, the id of the Dex client it signs in through
// (empty when the host's dex-app configmap patch carries no client with the
// portal's redirect URI), the chart line it follows (the ref its directory
// kustomization patches onto the fleet base's backstage OCIRepository; empty
// when it patches none), the installations it lists, the installation whose
// muster brokers its cluster tokens (empty when it brokers none), the
// installations whose Kubernetes APIs it reaches through a tunnel on its
// host, whether it is hand-kept: its
// app-config carries a literal app.extensions list of its own where a portal
// the customer-portal definition renders includes the shared list — and
// whether its Grafana plugin is wired: its app-config carries the plugin's
// proxy endpoint.
type Portal struct {
	Host      string
	Customer  string
	Domain    string
	ClientID  string
	ChartLine string
	// ServiceAccount is the ServiceAccount the portal's pods run as: the
	// chart's name where the portal's values on record set one, else empty
	// (the chart's default, render.PortalServiceAccount).
	ServiceAccount string
	Broker         string
	Installations  []string
	Tunnelled      []string
	HandKept       bool
	GrafanaWired   bool
	HandKeptChat   bool
	// Entries are the record's gs.installations entries by name: the facts
	// the portal lists for each installation it shows.
	Entries map[string]portalEntry
}

// HostedPortal is the portal hosted on an installation, as the
// customer-portal definition's federation input names it: every installation
// its record lists but the host, by name, each with its facts. Unknown names
// the entries the installations registry does not know; a definition that
// takes the set refuses the comparison naming them.
type HostedPortal struct {
	Installations []FederatedInstallation `json:"installations"`
	Unknown       []string                `json:"unknown,omitempty"`
}

// FederatedInstallation is one installation a hosted portal shows besides its
// own, with the facts the definition's schema names for it: the registry's
// base domain, region and pipeline (the record's where the registry has
// none), the providers the record lists (the registry knows one; its own
// alone when the record lists none), and whether the agent platform is on
// record there.
type FederatedInstallation struct {
	Name          string   `json:"name"`
	BaseDomain    string   `json:"baseDomain"`
	Providers     []string `json:"providers"`
	Region        string   `json:"region,omitempty"`
	Pipeline      string   `json:"pipeline,omitempty"`
	AgentPlatform bool     `json:"agentPlatform"`
	// Private is the installation's record's managementCluster.private: the
	// portal reaches it through the hub's tunnel.
	Private bool `json:"private"`
}

// PortalRef is a portal that signs people in on an installation, as the
// definitions' installation.portals[*] names it. HandKept says the portal's
// app-config on record carries its own extension list: the agent-platform
// Component then sets none of the portal's lists. GrafanaWired says it
// carries the Grafana plugin's proxy endpoint: the extension list the
// Component includes is then the one with the dashboards card. HandKeptChat
// says it carries the AI chat's block by hand: the portal's environment
// supplies the chat's key and the Component renders no credentials Secret.
// Installations are the installations the portal shows that run the agent
// platform on record, the host among them, on a portal the customer-portal
// definition renders: the Component lists every one of them, whichever
// installation's plan renders it. A hand-kept portal carries its own section
// for the installations it proxies. AgentPlatform holds the routing settings
// for all installations the portal lists.
type PortalRef struct {
	Installation   string                                             `json:"installation"`
	Customer       string                                             `json:"customer"`
	Domain         string                                             `json:"domain"`
	ClientID       string                                             `json:"clientId,omitempty"`
	HandKept       bool                                               `json:"handKept,omitempty"`
	GrafanaWired   bool                                               `json:"grafanaWired,omitempty"`
	HandKeptChat   bool                                               `json:"handKeptChat,omitempty"`
	ChartLine      string                                             `json:"chartLine,omitempty"`
	ServiceAccount string                                             `json:"serviceAccount,omitempty"`
	Installations  []PortalInstallation                               `json:"installations,omitempty"`
	AgentPlatform  map[string]agentplatform.PortalInstallationRouting `json:"agentPlatform,omitempty"`
}

// PortalInstallation is an installation a portal shows that runs the agent
// platform on record, as the definitions' installation.portals[*].installations[*]
// names it: its name and its base domain, which its muster's URL derives from.
type PortalInstallation struct {
	Name       string `json:"name"`
	BaseDomain string `json:"baseDomain"`
}

// PortalHost is the installation hosting the portal the agent platform's
// portal section is written into, as the definition's render picks it among
// the installation's portals: the portal hosted on the installation itself;
// else the organisation's portal on a sibling that is not hand-kept (a
// customer aggregator's); else none. A read-back of the section reads the
// host's file, whichever installation's plan rendered it; a hand-kept
// sibling portal and another organisation's take no section of this
// installation's.
func (r *Report) PortalHost() string {
	for _, p := range r.Portals {
		if p.Installation == r.Name {
			return p.Installation
		}
	}
	for _, p := range r.Portals {
		if p.Customer == r.Customer && !p.HandKept {
			return p.Installation
		}
	}
	return ""
}

// Federation is an installation's place in the fleet's token exchange, as the
// definitions' installation.federation names it.
type Federation struct {
	Hubs    []string          `json:"hubs"`
	Targets []FederatedTarget `json:"targets"`
	// RegistryHub is the registry's hub by name: the hub whose token-exchange
	// client in the installation's Dex carries the fleet's plain id.
	RegistryHub    string `json:"registryHub"`
	BrokerClientID string `json:"brokerClientId,omitempty"`
	// Connectors are the hubs among Hubs with the facts the token-exchange
	// connector the installation's Dex registers for each is rendered from:
	// the hub's organisation, its record's base domain and whether it is the
	// first of its organisation's hubs into the installation (hubConnector).
	Connectors []render.HubConnector `json:"connectors"`
}

// FederatedTarget is an installation a hub brokers for.
type FederatedTarget struct {
	Installation string `json:"installation"`
	BaseDomain   string `json:"baseDomain"`
	Private      bool   `json:"private"`
	// Hubs are the installations of the hub's organisation whose muster
	// brokers into the target, the hub among them, in the order the
	// connectors the target's Dex registers for them are named: the
	// registry's hub first where it is one, then by name. The target's Dex
	// registers one connector per hub, and only one of an organisation's can
	// carry the organisation's plain name — the first's; every further hub's
	// carries the hub's name (organisationHubs).
	Hubs []string `json:"hubs"`
	// Servers are the groups of the MCP servers the target runs: those whose
	// extras directory (its kustomization) the target's management-clusters
	// repository carries. The hub federates these alone.
	Servers []string `json:"servers"`
	// AgentPlatform says the target runs the agent platform: its enabled
	// marker is on record. Its render holds the Dex side of the hub's
	// token-exchange client, one value with the hub's credentials Secret.
	// ClusterMCPServers says the target runs its MCP servers under
	// cluster-mcp-servers without the platform: that capability's marker,
	// mcp-kubernetes's kustomization, is on record among Servers. Its render
	// holds the Dex side in the same file.
	AgentPlatform     bool `json:"agentPlatform"`
	ClusterMCPServers bool `json:"clusterMcpServers"`
}

// AgentPlatformPatchPath is where the installation's configs repository keeps
// the platform's values patch — the agent-platform capability's marker, and
// where a hub's broker client id is read back from.
func AgentPlatformPatchPath(name string) string {
	return "installations/" + name + "/apps/agent-platform/configmap-values.yaml.patch"
}

// DexPatchPath is where the installation's configs repository keeps the
// dex-app configmap patch: the clients in plaintext, every secret a
// reference — where a portal's client id is read from.
func DexPatchPath(name string) string {
	return "installations/" + name + "/apps/dex-app/configmap-values.yaml.patch"
}

// portalHosts are the installations whose portal may list one of insts: the
// hub's, and every installation of the same organisations.
func (r *Registry) portalHosts(insts []Installation) []Installation {
	customers := map[string]bool{}
	for _, inst := range insts {
		customers[inst.Customer] = true
	}
	var hosts []Installation
	for _, inst := range r.Installations {
		if (inst.Hub || customers[inst.Customer]) && inst.Repositories.ManagementClusters != "" {
			hosts = append(hosts, inst)
		}
	}
	return hosts
}

// readPortal reads host's portal app-config as the person, and the chart line
// from the portal directory's kustomization: the portal, or nil when host has
// none.
func (r *Registry) readPortal(ctx context.Context, c *gh.Client, host Installation) (*Portal, error) {
	owner, repo, err := gh.SplitRepo(host.Repositories.ManagementClusters)
	if err != nil {
		return nil, err
	}
	data, err := gh.ReadFile(ctx, c, owner, repo, PortalConfigPath(host.Name))
	if errors.Is(err, gh.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cfg, err := parsePortalConfig(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", PortalConfigPath(host.Name), err)
	}
	p := &Portal{Host: host.Name, Customer: host.Customer, Domain: hostOf(cfg.BaseURL), HandKept: cfg.HandKept, GrafanaWired: cfg.GrafanaWired, HandKeptChat: cfg.HandKeptChat, ServiceAccount: cfg.Name, Entries: cfg.Installations}
	for name := range cfg.Installations {
		p.Installations = append(p.Installations, name)
	}
	sort.Strings(p.Installations)
	for name := range cfg.Tunnelled {
		p.Tunnelled = append(p.Tunnelled, name)
	}
	sort.Strings(p.Tunnelled)
	if broker := hostOf(cfg.BrokerTokenURL); broker != "" {
		for _, inst := range r.Installations {
			if inst.BaseDomain != "" && broker == "muster."+inst.BaseDomain {
				p.Broker = inst.Name
			}
		}
		if p.Broker == "" {
			return nil, fmt.Errorf("%s: the cluster-token broker %s is no installation's muster", PortalConfigPath(host.Name), broker)
		}
	}
	if p.ClientID, err = portalClientID(ctx, c, host, p.Domain); err != nil {
		return nil, err
	}
	kustomization, err := gh.ReadFile(ctx, c, owner, repo, PortalKustomizationPath(host.Name))
	if err != nil && !errors.Is(err, gh.ErrNotFound) {
		return nil, err
	}
	if err == nil {
		if p.ChartLine, err = portalChartLine(kustomization); err != nil {
			return nil, fmt.Errorf("%s: %w", PortalKustomizationPath(host.Name), err)
		}
	}
	return p, nil
}

// portalChartLine is the chart line a portal directory's kustomization sets:
// the ref a patch targeting the OCIRepository puts under spec.ref — the semver
// range or release candidates the customer-portal definition writes, or a
// tag — as a JSON patch's add operation on /spec/ref/semver or /spec/ref/tag,
// or a strategic-merge patch's spec.ref.semver or spec.ref.tag. Empty when no
// patch sets one: the portal then runs the base's placeholder tag and
// resolves nothing.
func portalChartLine(data string) (string, error) {
	var k struct {
		Patches []struct {
			Patch  string `yaml:"patch"`
			Target struct {
				Kind string `yaml:"kind"`
			} `yaml:"target"`
		} `yaml:"patches"`
	}
	if err := yaml.Unmarshal([]byte(data), &k); err != nil {
		return "", fmt.Errorf("decode the kustomization: %w", err)
	}
	for _, p := range k.Patches {
		if p.Target.Kind != "OCIRepository" {
			continue
		}
		var ops []struct {
			Op    string `yaml:"op"`
			Path  string `yaml:"path"`
			Value any    `yaml:"value"`
		}
		if yaml.Unmarshal([]byte(p.Patch), &ops) == nil {
			for _, op := range ops {
				if op.Op == "add" && (op.Path == "/spec/ref/semver" || op.Path == "/spec/ref/tag") && op.Value != nil {
					return fmt.Sprint(op.Value), nil
				}
			}
			continue
		}
		var merge struct {
			Spec struct {
				Ref struct {
					Semver string `yaml:"semver"`
					Tag    string `yaml:"tag"`
				} `yaml:"ref"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal([]byte(p.Patch), &merge); err != nil {
			return "", fmt.Errorf("decode the OCIRepository patch: %w", err)
		}
		if ref := merge.Spec.Ref; ref.Semver != "" || ref.Tag != "" {
			return ref.Semver + ref.Tag, nil
		}
	}
	return "", nil
}

// portalClientID reads the id of the Dex client the portal on domain signs in
// through: the entry of host's dex-app configmap patch whose redirect URIs
// carry the portal's. The app-config names the id only as a reference the
// chart resolves from the portal's encrypted user-secrets, so the patch is the
// id's one plaintext place on record. Empty when host has no configs
// repository or no patch, or the patch carries no such client.
func portalClientID(ctx context.Context, c *gh.Client, host Installation, domain string) (string, error) {
	if host.Repositories.Configs == "" {
		return "", nil
	}
	owner, repo, err := gh.SplitRepo(host.Repositories.Configs)
	if err != nil {
		return "", err
	}
	data, err := gh.ReadFile(ctx, c, owner, repo, DexPatchPath(host.Name))
	if errors.Is(err, gh.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	id, err := dexClientByRedirectURI(data, render.PortalRedirectURI(domain, host.Name))
	if err != nil {
		return "", fmt.Errorf("%s: %w", DexPatchPath(host.Name), err)
	}
	return id, nil
}

// dexClientByRedirectURI is the id of the extra static client of a dex-app
// configmap patch that redirects to uri, empty for none. A portal whose own
// client was registered by hand shares the uri with the definition's client
// (render.PortalDexClientID) once the definition renders that one beside
// it: the own client is the id, whatever order the patch lists the two in —
// a commit writes them in the definition's order, and an id that followed
// the list's order would move with every read-back.
func dexClientByRedirectURI(data, uri string) (string, error) {
	var patch struct {
		OIDC struct {
			ExtraStaticClients yaml.Node `yaml:"extraStaticClients"`
		} `yaml:"oidc"`
	}
	if err := yaml.Unmarshal([]byte(data), &patch); err != nil {
		return "", err
	}
	own, id := "", ""
	err := render.EachByID(&patch.OIDC.ExtraStaticClients, func(clientID string, n *yaml.Node) error {
		var client struct {
			RedirectURIs []string `yaml:"redirectURIs"`
		}
		if err := n.Decode(&client); err != nil || !slices.Contains(client.RedirectURIs, uri) {
			return err
		}
		if clientID != render.PortalDexClientID && own == "" {
			own = clientID
		}
		id = clientID
		return nil
	})
	if err != nil {
		return "", err
	}
	if own != "" {
		return own, nil
	}
	return id, nil
}

// hostOf is the hostname of a URL (no port), empty for none.
func hostOf(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// tunnelled says whether a portal on record reaches the installation's
// Kubernetes API through the tunnel on the portal's host.
func tunnelled(portals []Portal, name string) bool {
	return slices.ContainsFunc(portals, func(p Portal) bool { return slices.Contains(p.Tunnelled, name) })
}

// publicButTunnelled refuses a record that is not private while a portal
// reaches the installation through its tunnel: rendered as public, the hub
// would drop the tunnel the portal runs on.
func publicButTunnelled(portals []Portal, rec *Record) error {
	if rec.Private || !tunnelled(portals, rec.Name) {
		return nil
	}
	return fmt.Errorf("a portal on record reaches %s through its Teleport tunnel, but %s does not set managementCluster.private: true", rec.Name, ConfigPatchPath(rec.Name))
}

// Portals reads every portal that may list one of insts, in parallel. A host
// whose portal cannot be read as the person is returned by its organisation
// in failed: a customer's portal lists that customer's installations only, so
// their records are the incomplete ones; the hub's portal fails every record
// (key "").
func (r *Registry) Portals(ctx context.Context, c *gh.Client, insts []Installation) (portals []Portal, failed map[string]error) {
	hosts := r.portalHosts(insts)
	found := make([]*Portal, len(hosts))
	errs := make([]error, len(hosts))
	var wg sync.WaitGroup
	for i, host := range hosts {
		wg.Go(func() { found[i], errs[i] = r.readPortal(ctx, c, host) })
	}
	wg.Wait()
	failed = map[string]error{}
	for i, host := range hosts {
		switch {
		case errs[i] != nil && host.Hub:
			failed[""] = errs[i]
		case errs[i] != nil:
			failed[host.Customer] = errs[i]
		case found[i] != nil:
			portals = append(portals, *found[i])
		}
	}
	return portals, failed
}

type privateFlagRead struct {
	private bool
	err     error
}

// derive fills the report's portal and federation facts from the portals on
// record, and refuses a record whose private flag a portal's tunnel to the
// installation contradicts (publicButTunnelled). A target's private flag is
// its record's, refused alike, its hubs the installations of this
// organisation that broker into it; a target not among
// the reports has its record read for its base domain. A hub's broker client id is read back from
// its patch. A rendered portal that lists the installation gets the
// installations it shows that run the agent platform (portalInstallations),
// from their markers. The installation's own hubs are derived alike, each
// with the facts the connector its Dex registers for the hub is rendered
// from (hubConnector). What cannot be read is
// an error of the report: the record is then incomplete and the installation
// is not planned.
func (r *Registry) derive(ctx context.Context, c *gh.Client, reports []Report, portals []Portal) {
	byName := map[string]*Report{}
	for i := range reports {
		byName[reports[i].Name] = &reports[i]
	}
	// Every read at once — a hub brokers for a fleet's worth of targets —
	// and the reports written only once every read is in, in order.
	type derived struct {
		targets                 []string
		found                   []FederatedTarget
		errs                    []error
		broker                  string
		brkErr                  error
		standaloneTunnelport    bool
		tunnelportErr           error
		nestedFederationSecrets bool
		federationSecretsErr    error
		// connectors are the installation's hubs with their facts, in the
		// hubs' order; connErrs what could not be read of each.
		connectors []render.HubConnector
		connErrs   []error
		// tunnels are the tunnels through which the installation reaches
		// its hubs' Dex, keyed by hub (hubTunnels); tunErr what could not be
		// read of them.
		tunnels map[string]render.HubTunnel
		tunErr  error
		// hosted is the portal hosted on the installation; platform the
		// agent-platform marker of each of its entries.
		hosted   *HostedPortal
		platform []*markerRead
		private  []*privateFlagRead
	}
	platform, _ := FindCapability(AgentPlatform)
	// teleport-fleet's tunnels, read once and only where an installation
	// has hubs whose Dex it may reach through one.
	fleet := sync.OnceValues(func() (*fleetTunnels, error) { return readFleetTunnels(ctx, c) })
	secretLayouts := map[string]func() (bool, error){}
	secretLayout := func(name string) func() (bool, error) {
		if read, ok := secretLayouts[name]; ok {
			return read
		}
		inst, _ := r.Find(name)
		read := sync.OnceValues(func() (bool, error) { return readNestedFederationSecrets(ctx, inst, readAs(c)) })
		secretLayouts[name] = read
		return read
	}
	results := make([]derived, len(reports))
	var wg sync.WaitGroup
	// The agent-platform marker of every installation a portal's entries or
	// section may name, read once per name whatever names it: answered from
	// the installation's report where it was inspected, else read from its
	// configs repository; an installation without repositories on record
	// reads as not enabled.
	markers := map[string]*markerRead{}
	// The private flag of every installation a portal shows, read once per
	// name from its record: what decides whether the portal reaches it
	// through the hub's tunnels.
	privateFlags := map[string]*privateFlagRead{}
	readPrivateFlag := func(name string) *privateFlagRead {
		if p, ok := privateFlags[name]; ok {
			return p
		}
		p := &privateFlagRead{}
		privateFlags[name] = p
		inst, _ := r.Find(name)
		inspected := byName[name]
		wg.Go(func() {
			record, err := r.recordOf(ctx, c, inst, inspected)
			p.err = err
			p.private = err == nil && record.Private
		})
		return p
	}
	// Whether every installation a portal lists runs credential-api on
	// record, read once per name: answered from the installation's report
	// where it was inspected, off where its report has the platform off,
	// else read from its configs repository.
	credentialAPIs := map[string]*credentialAPIRead{}
	credentialAPI := func(name string) {
		if _, ok := credentialAPIs[name]; ok {
			return
		}
		read := &credentialAPIRead{}
		credentialAPIs[name] = read
		inst, _ := r.Find(name)
		inspected := byName[name]
		if inspected != nil && inspected.credentialAPI != nil {
			read.enabled = *inspected.credentialAPI
			return
		}
		if enabled, known := inspectedAgentPlatform(inspected); known && !enabled {
			return
		}
		wg.Go(func() { read.enabled, read.err = readCredentialAPI(ctx, readAs(c), inst) })
	}
	marker := func(name string) *markerRead {
		if m, ok := markers[name]; ok {
			return m
		}
		m := &markerRead{}
		markers[name] = m
		inst, _ := r.Find(name)
		inspected := byName[name]
		wg.Go(func() {
			if state, known := inspectedAgentPlatform(inspected); known {
				m.enabled = state
			} else if inst.Repositories.Known() {
				*m = readMarker(ctx, c, inst, platform)
			}
		})
		return m
	}
	for i := range reports {
		rep := &reports[i]
		if rep.Record == nil {
			continue
		}
		targets := rep.derivePortals(portals)
		rep.Federation.RegistryHub = r.Hub
		if err := publicButTunnelled(portals, rep.Record); err != nil {
			rep.fail(err.Error())
		}
		res := &results[i]
		res.targets, res.found, res.errs = targets, make([]FederatedTarget, len(targets)), make([]error, len(targets))
		for j, name := range targets {
			hubs := r.organisationHubs(hubsOf(portals, name), rep.Customer)
			wg.Go(func() {
				res.found[j], res.errs[j] = r.target(ctx, c, name, byName[name], portals, hubs)
			})
		}
		hubs := rep.Federation.Hubs
		res.connectors, res.connErrs = make([]render.HubConnector, len(hubs)), make([]error, len(hubs))
		for j, hub := range hubs {
			readLayout := secretLayout(hub)
			wg.Go(func() {
				connector, err := r.hubConnector(ctx, c, hub, byName[hub], hubs)
				if err == nil {
					connector.NestedFederationSecrets, err = readLayout()
				}
				res.connectors[j], res.connErrs[j] = connector, err
			})
		}
		if len(hubs) > 0 {
			inst := rep.Installation
			wg.Go(func() { res.tunnels, res.tunErr = hubTunnels(ctx, c, inst, hubs, fleet) })
		}
		if len(targets) > 0 {
			readLayout := secretLayout(rep.Name)
			wg.Go(func() { res.broker, res.brkErr = brokerClientID(ctx, c, *rep) })
			wg.Go(func() {
				res.standaloneTunnelport, res.tunnelportErr = readStandaloneTunnelport(ctx, rep.Installation, readAs(c))
			})
			wg.Go(func() { res.nestedFederationSecrets, res.federationSecretsErr = readLayout() })
		}
		res.hosted = r.hostedPortal(portals, rep.Name)
		if res.hosted != nil {
			res.platform = make([]*markerRead, len(res.hosted.Installations))
			res.private = make([]*privateFlagRead, len(res.hosted.Installations))
			for j, entry := range res.hosted.Installations {
				res.platform[j], res.private[j] = marker(entry.Name), readPrivateFlag(entry.Name)
			}
		}
		for _, p := range portals {
			if !slices.Contains(p.Installations, rep.Name) {
				continue
			}
			for _, name := range p.Installations {
				marker(name)
				credentialAPI(name)
				if p.Broker == p.Host && name != p.Host && !agentplatform.BrowseOnly(name) {
					readPrivateFlag(name)
				}
			}
		}
	}
	wg.Wait()
	for i := range reports {
		rep, res := &reports[i], results[i]
		if rep.Record == nil {
			continue
		}
		if res.hosted != nil {
			for j := range res.hosted.Installations {
				res.hosted.Installations[j].AgentPlatform = res.platform[j].enabled && res.platform[j].err == nil
				if res.private[j].err == nil {
					res.hosted.Installations[j].Private = res.private[j].private
				}
			}
			rep.Hosted = res.hosted
		}
		for j := range rep.Portals {
			for _, p := range portals {
				if p.Host != rep.Portals[j].Installation {
					continue
				}
				endpoints := make(map[string]agentplatform.PortalInstallationRouting, len(p.Installations))
				for _, name := range p.Installations {
					marker := markers[name]
					if marker == nil || marker.err != nil {
						continue
					}
					endpoint := agentplatform.PortalInstallationRouting{}
					if marker.enabled && (name == p.Host || !agentplatform.BrowseOnly(name)) {
						inst, _ := r.Find(name)
						kagent, err := agentplatform.KagentEnabled(inst.Customer)
						if err != nil {
							rep.fail(fmt.Sprintf("the portal on %s: read kagent policy for %s: %v", p.Host, name, err))
							continue
						}
						endpoint.MusterEnabled, endpoint.KagentEnabled = true, kagent
						credential := credentialAPIs[name]
						if credential.err != nil {
							rep.fail(fmt.Sprintf("the portal on %s: read credential-api for %s: %v", p.Host, name, credential.err))
							continue
						}
						if credential.enabled {
							domain := r.portalBaseDomain(p, name)
							if domain == "" {
								rep.fail(fmt.Sprintf("the portal on %s: %s runs credential-api and has no base domain on record", p.Host, name))
								continue
							}
							endpoint.CredentialAPIOrigin = agentplatform.CredentialAPIOrigin(domain)
						}
					}
					inspected := byName[name]
					recordRead := inspected != nil && inspected.Record != nil
					if target := privateFlags[name]; p.Broker == p.Host && name != p.Host && target != nil && (marker.enabled || recordRead) {
						if target.err != nil {
							rep.fail(fmt.Sprintf("the portal on %s: read private flag for %s: %v", p.Host, name, target.err))
							continue
						}
						endpoint.UseAgentgatewayTunnel = target.private
					}
					endpoints[name] = endpoint
				}
				rep.Portals[j].AgentPlatform = endpoints
				if !p.HandKept {
					list, err := r.portalInstallations(p, markers)
					if err != nil {
						rep.fail(fmt.Sprintf("the portal on %s: %v", p.Host, err))
						break
					}
					rep.Portals[j].Installations = list
				}
				break
			}
		}
		for j, name := range res.targets {
			if res.errs[j] != nil {
				rep.fail(fmt.Sprintf("federation target %s: %v", name, res.errs[j]))
				continue
			}
			rep.Federation.Targets = append(rep.Federation.Targets, res.found[j])
		}
		for j, hub := range rep.Federation.Hubs {
			if res.connErrs[j] != nil {
				rep.fail(fmt.Sprintf("federation hub %s: %v", hub, res.connErrs[j]))
				continue
			}
			connector := res.connectors[j]
			if t, ok := res.tunnels[hub]; ok {
				connector.Tunnel = &t
			}
			rep.Federation.Connectors = append(rep.Federation.Connectors, connector)
		}
		if res.tunErr != nil {
			rep.fail(fmt.Sprintf("the tunnels to the hubs' Dex: %v", res.tunErr))
		}
		if len(res.targets) > 0 {
			if res.brkErr != nil {
				rep.fail(fmt.Sprintf("the broker client id: %v", res.brkErr))
			}
			rep.Federation.BrokerClientID = res.broker
			if res.tunnelportErr != nil {
				rep.fail(fmt.Sprintf("standalone Tunnelport: %v", res.tunnelportErr))
			}
			rep.StandaloneTunnelport = res.standaloneTunnelport
			if res.federationSecretsErr != nil {
				rep.fail(fmt.Sprintf("federation Secret layout: %v", res.federationSecretsErr))
			}
			rep.NestedFederationSecrets = res.nestedFederationSecrets
		}
	}
}

// hostedPortal is the portal hosted on host as the customer-portal
// definition's federation input names it: every installation its record
// lists but the host, by name, each with the registry's facts, the record's
// where the registry has none and the providers the record lists; nil where
// host has no portal. The names the registry does not know are set apart: a
// definition that takes the set refuses the comparison naming them. The
// agent-platform fact of each entry is filled by derive from the markers. Its
// private flag is the portal's cluster entry on record here; derive replaces
// it with the installation's record's wherever that can be read.
func (r *Registry) hostedPortal(portals []Portal, host string) *HostedPortal {
	for _, p := range portals {
		if p.Host != host {
			continue
		}
		hosted := &HostedPortal{Installations: []FederatedInstallation{}}
		for _, name := range p.Installations {
			if name == host {
				continue
			}
			inst, ok := r.Find(name)
			if !ok {
				hosted.Unknown = append(hosted.Unknown, name)
				continue
			}
			entry := p.Entries[name]
			f := FederatedInstallation{Name: name, BaseDomain: inst.BaseDomain, Providers: entry.Providers, Region: inst.Region, Pipeline: inst.Pipeline}
			f.Private = slices.Contains(p.Tunnelled, name)
			if f.BaseDomain == "" {
				f.BaseDomain = entry.BaseDomain
			}
			if f.Region == "" {
				f.Region = entry.Region
			}
			if f.Pipeline == "" {
				f.Pipeline = entry.Pipeline
			}
			if len(f.Providers) == 0 && inst.Provider != "" {
				f.Providers = []string{inst.Provider}
			}
			hosted.Installations = append(hosted.Installations, f)
		}
		return hosted
	}
	return nil
}

// portalInstallations are the installations p shows that run the agent
// platform on record (markers, read for every name p lists), in the
// portal's order, each with its base domain: the registry's, the record's
// where the registry has none. A marker the caller cannot read reads as not
// enabled, as the hosted portal's entries do: an organisation's
// installations share one configs repository, so a reader of one of them
// reads them all. A platform installation without a base domain is an
// error naming it: its muster entry could not be written, and a list
// missing it would have the Component drop it from the portal.
func (r *Registry) portalInstallations(p Portal, markers map[string]*markerRead) ([]PortalInstallation, error) {
	var list []PortalInstallation
	for _, name := range p.Installations {
		m := markers[name]
		if m == nil {
			return nil, fmt.Errorf("%s's agent-platform marker was not read", name)
		}
		if !m.enabled || m.err != nil {
			continue
		}
		domain := r.portalBaseDomain(p, name)
		if domain == "" {
			return nil, fmt.Errorf("%s runs the agent platform and has no base domain on record", name)
		}
		list = append(list, PortalInstallation{Name: name, BaseDomain: domain})
	}
	return list, nil
}

// portalBaseDomain is name's base domain as portal p lists it: the
// registry's, else the portal's entry's.
func (r *Registry) portalBaseDomain(p Portal, name string) string {
	if inst, _ := r.Find(name); inst.BaseDomain != "" {
		return inst.BaseDomain
	}
	return p.Entries[name].BaseDomain
}

func inspectedAgentPlatform(report *Report) (enabled, known bool) {
	if report != nil {
		for _, capability := range report.Capabilities {
			if capability.Name == AgentPlatform {
				return capability.State == StateEnabled, capability.State == StateEnabled || capability.State == StateNotEnabled
			}
		}
	}
	return false, false
}

// enabled says whether the capability is on record in this report.
func (r *Report) enabled(capability string) bool {
	for _, cs := range r.Capabilities {
		if cs.Name == capability {
			return cs.Enabled
		}
	}
	return false
}

// derivePortals fills the report's portals and hubs from the portals on record
// and answers the names of the installations its own muster brokers for, in
// the portals' order, each once.
func (r *Report) derivePortals(portals []Portal) []string {
	r.Portals, r.Federation = []PortalRef{}, &Federation{Hubs: hubsOf(portals, r.Name), Targets: []FederatedTarget{}, Connectors: []render.HubConnector{}}
	var targets []string
	for _, p := range portals {
		if slices.Contains(p.Installations, r.Name) {
			r.Portals = append(r.Portals, PortalRef{Installation: p.Host, Customer: p.Customer, Domain: p.Domain, ClientID: p.ClientID, HandKept: p.HandKept, GrafanaWired: p.GrafanaWired, HandKeptChat: p.HandKeptChat, ChartLine: p.ChartLine, ServiceAccount: p.ServiceAccount})
		}
		if p.Broker != r.Name {
			continue
		}
		for _, name := range p.Installations {
			if name != r.Name && !slices.Contains(targets, name) {
				targets = append(targets, name)
			}
		}
	}
	return targets
}

// hubsOf are the installations whose muster brokers into name: the
// cluster-token broker of every portal that lists name, other than name
// itself, in the portals' order, each once. Never nil: a definition reads it
// as a list.
func hubsOf(portals []Portal, name string) []string {
	hubs := []string{}
	for _, p := range portals {
		if p.Broker != "" && p.Broker != name && slices.Contains(p.Installations, name) && !slices.Contains(hubs, p.Broker) {
			hubs = append(hubs, p.Broker)
		}
	}
	return hubs
}

// organisationHubs are the hubs of customer's among hubs, in the order the
// connectors a target's Dex registers for them are named: the registry's hub
// first where it is one, then by name. A target's Dex registers one
// connector per hub, and of an organisation's hubs only the first carries the
// organisation's plain name; the order is the registry's, not the portals',
// so that it does not change with the catalog. A broker is always a registry
// installation (readPortal resolves it to one).
func (r *Registry) organisationHubs(hubs []string, customer string) []string {
	own := []string{}
	for _, name := range hubs {
		if inst, ok := r.Find(name); ok && inst.Customer == customer {
			own = append(own, name)
		}
	}
	slices.SortFunc(own, func(a, b string) int {
		ia, _ := r.Find(a)
		ib, _ := r.Find(b)
		if ia.Hub != ib.Hub {
			if ia.Hub {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return own
}

// fail records what could not be read; the report is no longer a complete record.
func (r *Report) fail(msg string) {
	r.Errors = append(r.Errors, msg)
	r.Readable = false
}

// target is a federated target's facts: the registry's base domain (the
// record's, read where the target was not inspected), its record's private
// flag (refused by publicButTunnelled), the hubs of the hub's organisation
// that broker into it (organisationHubs), the MCP servers it runs, whether it
// runs the agent platform (its marker).
func (r *Registry) target(ctx context.Context, c *gh.Client, name string, inspected *Report, portals []Portal, hubs []string) (FederatedTarget, error) {
	inst, ok := r.Find(name)
	if !ok {
		return FederatedTarget{}, errors.New("not in the registry")
	}
	rec, err := r.recordOf(ctx, c, inst, inspected)
	if err != nil {
		return FederatedTarget{}, err
	}
	if err := publicButTunnelled(portals, rec); err != nil {
		return FederatedTarget{}, err
	}
	servers, err := targetServers(ctx, c, inst)
	if err != nil {
		return FederatedTarget{}, err
	}
	platform, _ := FindCapability(AgentPlatform)
	marker := readMarker(ctx, c, inst, platform)
	if marker.err != nil {
		return FederatedTarget{}, fmt.Errorf("%s: %w", platform.EnabledMarker(name), marker.err)
	}
	return FederatedTarget{Installation: name, BaseDomain: rec.BaseDomain, Private: rec.Private, Hubs: hubs, Servers: servers,
		AgentPlatform: marker.enabled, ClusterMCPServers: !marker.enabled && runsClusterMCPServers(servers)}, nil
}

// runsClusterMCPServers says whether an installation running the MCP server
// groups servers has the cluster-mcp-servers capability on record: its
// marker is mcp-kubernetes's kustomization (ClusterMCPServersMarker), the
// one targetServers read for the kubernetes group.
func runsClusterMCPServers(servers []string) bool {
	for _, s := range mcpservers.Servers {
		if s.Name == clusterMCPServersMarkerServer {
			return slices.Contains(servers, s.Group)
		}
	}
	return false
}

// hubConnector is the entry of hub among an installation's
// federation.connectors — the facts the token-exchange connector the
// installation's Dex registers for the hub is rendered from: the hub's
// organisation, its record's base domain (the inspected report's, read where
// the hub was not inspected) and whether it is the first of its
// organisation's hubs into the installation, among hubs — the
// installation's — in the order organisationHubs gives them, the one the hub
// side names its connector by.
func (r *Registry) hubConnector(ctx context.Context, c *gh.Client, hub string, inspected *Report, hubs []string) (render.HubConnector, error) {
	inst, ok := r.Find(hub)
	if !ok {
		return render.HubConnector{}, errors.New("not in the registry")
	}
	rec, err := r.recordOf(ctx, c, inst, inspected)
	if err != nil {
		return render.HubConnector{}, err
	}
	own := r.organisationHubs(hubs, inst.Customer)
	return render.HubConnector{Hub: hub, Customer: inst.Customer, BaseDomain: rec.BaseDomain, First: len(own) > 0 && own[0] == hub}, nil
}

// recordOf is an installation's record: the inspected report's where the
// inspection read it, else read from the installation's configs repository.
func (r *Registry) recordOf(ctx context.Context, c *gh.Client, inst Installation, inspected *Report) (*Record, error) {
	if inspected != nil && inspected.Record != nil {
		return inspected.Record, nil
	}
	if inst.Repositories.Configs == "" {
		return nil, errors.New("no configs repository on record")
	}
	owner, repo, err := gh.SplitRepo(inst.Repositories.Configs)
	if err != nil {
		return nil, err
	}
	return r.readRecord(ctx, c, owner, repo, inst)
}

// targetServers are the groups of the MCP servers a target runs: every server
// whose extras kustomization its management-clusters repository carries.
func targetServers(ctx context.Context, c *gh.Client, inst Installation) ([]string, error) {
	if inst.Repositories.ManagementClusters == "" {
		return nil, errors.New("no management-clusters repository on record")
	}
	owner, repo, err := gh.SplitRepo(inst.Repositories.ManagementClusters)
	if err != nil {
		return nil, err
	}
	servers := []string{}
	for _, s := range mcpservers.Servers {
		path := clusterMCPServerKustomization(inst.Name, s.Name)
		ok, err := gh.FileExists(ctx, c, owner, repo, path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if ok {
			servers = append(servers, s.Group)
		}
	}
	return servers, nil
}

// brokerClientID reads a hub's broker client id back from its patch
// (fleetBrokerClient). Empty when the hub carries no patch or no broker yet.
func brokerClientID(ctx context.Context, c *gh.Client, hub Report) (string, error) {
	owner, repo, err := gh.SplitRepo(hub.Repositories.Configs)
	if err != nil {
		return "", err
	}
	data, err := gh.ReadFile(ctx, c, owner, repo, AgentPlatformPatchPath(hub.Name))
	if errors.Is(err, gh.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return fleetBrokerClient(AgentPlatformPatchPath(hub.Name), data)
}

// fleetBrokerClient is the fleet's broker client id in a hub's values patch
// (path names it in errors): the one client under
// muster.muster.oauth.server.tokenExchangeBroker.brokerClients that is not a
// manager's own exchange client, which the render writes beside it under the
// manager's id with the manager's Secret (agentplatform.IsManagerBrokerClient;
// a fleet client of the same id carries the fleet's Secret). Empty when there is none; more than
// one is a record the definition did not render and is refused.
func fleetBrokerClient(path, data string) (string, error) {
	var patch struct {
		Muster struct {
			Muster struct {
				OAuth struct {
					Server struct {
						TokenExchangeBroker struct {
							BrokerClients map[string]any `yaml:"brokerClients"`
						} `yaml:"tokenExchangeBroker"`
					} `yaml:"server"`
				} `yaml:"oauth"`
			} `yaml:"muster"`
		} `yaml:"muster"`
	}
	if err := yaml.Unmarshal([]byte(data), &patch); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	ids := make([]string, 0, 1)
	for id, client := range patch.Muster.Muster.OAuth.Server.TokenExchangeBroker.BrokerClients {
		if !agentplatform.IsManagerBrokerClient(id, credentialsSecretRef(client)) {
			ids = append(ids, id)
		}
	}
	if len(ids) > 1 {
		sort.Strings(ids)
		return "", fmt.Errorf("%s: %d fleet broker clients (%s); the definition renders one, beside the managers' own exchange clients", path, len(ids), strings.Join(ids, ", "))
	}
	if len(ids) == 0 {
		return "", nil
	}
	return ids[0], nil
}

// credentialsSecretRef is the Secret a broker client entry's
// clientCredentialsSecretRef names, "" for an entry without one (a record
// from before the reference, with its secret inline).
func credentialsSecretRef(client any) string {
	entry, _ := client.(map[string]any)
	ref, _ := entry["clientCredentialsSecretRef"].(map[string]any)
	name, _ := ref["name"].(string)
	return name
}
