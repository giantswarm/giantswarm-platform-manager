// Package installations is the installations registry and what the manager
// reads about each installation at call time, as the person: the registry
// entries, the facts on record in the installation's
// config.yaml.patch and the enabled markers of the capabilities. Every
// answer is what the repositories say now: each repository's listing is
// validated with GitHub as the person once per call, the files come by
// content (gh.Files).
package installations

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// Location is a file in a repository, read on its default branch.
type Location struct {
	Repository string `json:"repository"`
	Path       string `json:"path"`
}

// DefaultCatalog is the installations catalog the manager reads unless
// configured otherwise, and platformctl --local with --hub.
var DefaultCatalog = Location{Repository: "giantswarm/github", Path: "catalog/installations.yaml"}

func (l Location) String() string { return l.Repository + ":" + l.Path }

// Sources are the two registry sources: the installations catalog (a
// Backstage catalog file: one Resource of type installation per installation,
// with its customer, provider, pipeline, region, base domain, account engineer
// and the links to its two GitOps repositories) and the hub's Dev Portal
// app-config, whose gs.installations block carries the base domain, providers
// and auth provider. The portal config's location derives from the hub's
// management-clusters repository as the catalog names it.
type Sources struct {
	Catalog Location
	// Hub is the installation the manager runs on — its management-clusters
	// repository holds the portal's app-config, and its repositories are
	// where the hub side of every capability lands.
	Hub string
}

// PortalConfigPath is where the hub's management-clusters repository keeps the
// Dev Portal's app-config.
func PortalConfigPath(hub string) string {
	return "management-clusters/" + hub + "/extras/backstage/backstage/app-config.yaml"
}

// PortalKustomizationPath is where a portal host's management-clusters
// repository keeps the portal directory's kustomization: the fleet's backstage
// base, the portal's files, and the patch that sets the chart's release range
// on the base's OCIRepository — where the portal's chart line is read from.
func PortalKustomizationPath(host string) string {
	return "management-clusters/" + host + "/extras/backstage/backstage/kustomization.yaml"
}

// Installation is one registry entry: the facts the two sources hold about it.
type Installation struct {
	Name     string `json:"name"`
	Customer string `json:"customer,omitempty"`
	Provider string `json:"provider,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
	Region   string `json:"region,omitempty"`
	// BaseDomain is the installation's own base domain: <name>.<base> from
	// the catalog, or the portal's baseDomain when the catalog has none.
	BaseDomain      string `json:"baseDomain,omitempty"`
	AccountEngineer string `json:"accountEngineer,omitempty"`
	// AuthProvider is how the portal signs a person in to the installation
	// (the portal source only).
	AuthProvider string `json:"authProvider,omitempty"`
	// Hub marks the installation the manager runs on.
	Hub bool `json:"hub"`
	// Test marks one of Giant Swarm's own test installations
	// (TestInstallation): the hub's organisation's, not the hub.
	Test bool `json:"test"`
	// Repositories are the installation's two GitOps repositories, from the
	// catalog's links (types CCR and CMC). Empty when the catalog does not
	// name them: the installation is then listed, but nothing of it is read.
	Repositories Repositories `json:"repositories"`
	// Sources names the registry sources the entry came from.
	Sources []string `json:"sources"`
}

// TestInstallation says whether the installation name of customer is one of
// Giant Swarm's own test installations: the hub's organisation's, not the
// hub. The hub and every customer's installation are production. A wave
// rolls the test installations first, an action on them alone needs no Team
// review, and the customer-portal definition admits an exact chart version
// on them alone.
func TestInstallation(name, customer string, hub Installation) bool {
	return name != hub.Name && customer == hub.Customer
}

// Repositories are the installation's GitOps repositories, owner/repo.
type Repositories struct {
	// Configs is the <customer>-configs repository: installations/<name>/.
	Configs string `json:"configs,omitempty"`
	// ManagementClusters is the <customer>-management-clusters repository:
	// management-clusters/<name>/.
	ManagementClusters string `json:"managementClusters,omitempty"`
}

// Known says whether both repositories are on record.
func (r Repositories) Known() bool { return r.Configs != "" && r.ManagementClusters != "" }

// Registry source names.
const (
	SourceCatalog = "catalog"
	SourcePortal  = "portal"
)

// Registry is the merged registry as read now.
type Registry struct {
	Hub           string
	Catalog       Location
	Portal        Location
	Installations []Installation
	// shared holds the owners' shared default configs for the call the
	// registry was loaded for: read once, however many installations ask.
	shared sharedDefaults
}

// Load reads both sources as the person and merges them by installation
// name. The catalog is required: without it there is no registry. The portal
// config is read from the hub's management-clusters repository; a hub the
// catalog does not know is an error, as is a portal config that cannot be
// read — the registry is complete or it is not.
func Load(ctx context.Context, c *gh.Client, s Sources) (*Registry, error) {
	if s.Hub == "" {
		return nil, errors.New("registry: the hub installation is not configured (--hub / HUB_INSTALLATION)")
	}
	owner, repo, err := gh.SplitRepo(s.Catalog.Repository)
	if err != nil {
		return nil, fmt.Errorf("registry: catalog: %w", err)
	}
	catalogYAML, err := gh.ReadFile(ctx, c, owner, repo, s.Catalog.Path)
	if err != nil {
		return nil, fmt.Errorf("registry: read the catalog %s as the caller: %w", s.Catalog, err)
	}
	entries, err := parseCatalog(catalogYAML)
	if err != nil {
		return nil, fmt.Errorf("registry: catalog %s: %w", s.Catalog, err)
	}
	h := slices.IndexFunc(entries, func(inst Installation) bool { return inst.Name == s.Hub })
	if h < 0 {
		return nil, fmt.Errorf("registry: the hub %q is not in the catalog %s", s.Hub, s.Catalog)
	}
	hub := &entries[h]
	if hub.Repositories.ManagementClusters == "" {
		return nil, fmt.Errorf("registry: the catalog names no management-clusters repository for the hub %q", s.Hub)
	}
	hub.Hub = true
	portal := Location{Repository: hub.Repositories.ManagementClusters, Path: PortalConfigPath(s.Hub)}
	owner, repo, err = gh.SplitRepo(portal.Repository)
	if err != nil {
		return nil, fmt.Errorf("registry: portal config: %w", err)
	}
	portalYAML, err := gh.ReadFile(ctx, c, owner, repo, portal.Path)
	if err != nil {
		return nil, fmt.Errorf("registry: read the portal config %s as the caller: %w", portal, err)
	}
	portalConfig, err := parsePortalConfig(portalYAML)
	if err != nil {
		return nil, fmt.Errorf("registry: portal config %s: %w", portal, err)
	}
	entries = merge(entries, s.Hub, portalConfig.Installations)
	return &Registry{Hub: s.Hub, Catalog: s.Catalog, Portal: portal, Installations: entries}, nil
}

// merge lays the portal's installations over the catalog's entries, which
// name the hub: an installation only the portal lists becomes an entry of its
// own, the portal's facts fill what the catalog leaves empty. The entries come
// back sorted by name, each marked whether it is a test installation. The
// portal-only entries are appended before any pointer into the slice is
// taken: an append that grows the slice would leave such pointers on the old
// array, and the facts written through them would be lost.
func merge(entries []Installation, hub string, portal map[string]portalEntry) []Installation {
	catalog := make(map[string]bool, len(entries))
	for _, inst := range entries {
		catalog[inst.Name] = true
	}
	for name := range portal {
		if !catalog[name] {
			entries = append(entries, Installation{Name: name})
		}
	}
	byName := make(map[string]*Installation, len(entries))
	for i := range entries {
		byName[entries[i].Name] = &entries[i]
	}
	for name, p := range portal {
		inst := byName[name]
		inst.Sources = append(inst.Sources, SourcePortal)
		inst.AuthProvider = p.AuthProvider
		if inst.BaseDomain == "" {
			inst.BaseDomain = p.BaseDomain
		}
		if inst.Provider == "" && len(p.Providers) == 1 {
			inst.Provider = p.Providers[0]
		}
		if inst.Pipeline == "" {
			inst.Pipeline = p.Pipeline
		}
		if inst.Region == "" {
			inst.Region = p.Region
		}
	}
	h := *byName[hub]
	for i := range entries {
		entries[i].Test = TestInstallation(entries[i].Name, entries[i].Customer, h)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries
}

// The catalog's shape: Backstage entities, one document each.
type catalogEntity struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name        string            `yaml:"name"`
		Labels      map[string]string `yaml:"labels"`
		Annotations map[string]string `yaml:"annotations"`
		Links       []struct {
			URL  string `yaml:"url"`
			Type string `yaml:"type"`
		} `yaml:"links"`
	} `yaml:"metadata"`
	Spec struct {
		Type  string `yaml:"type"`
		Owner string `yaml:"owner"`
	} `yaml:"spec"`
}

const (
	labelCustomer   = "giantswarm.io/customer"
	labelPipeline   = "giantswarm.io/pipeline"
	labelProvider   = "giantswarm.io/provider"
	labelRegion     = "giantswarm.io/region"
	annotationBase  = "giantswarm.io/base"
	annotationAE    = "giantswarm.io/account-engineer"
	linkTypeConfigs = "CCR"
	linkTypeMCs     = "CMC"
)

// parseCatalog reads the installation Resources out of the catalog.
func parseCatalog(data string) ([]Installation, error) {
	dec := yaml.NewDecoder(strings.NewReader(data))
	var out []Installation
	for {
		var e catalogEntity
		if err := dec.Decode(&e); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("decode: %w", err)
		}
		if e.Kind != "Resource" || e.Spec.Type != "installation" || e.Metadata.Name == "" {
			continue
		}
		inst := Installation{
			Name:            e.Metadata.Name,
			Customer:        e.Metadata.Labels[labelCustomer],
			Provider:        e.Metadata.Labels[labelProvider],
			Pipeline:        e.Metadata.Labels[labelPipeline],
			Region:          e.Metadata.Labels[labelRegion],
			AccountEngineer: e.Metadata.Annotations[annotationAE],
			Sources:         []string{SourceCatalog},
		}
		if inst.Customer == "" {
			inst.Customer = e.Spec.Owner
		}
		if base := e.Metadata.Annotations[annotationBase]; base != "" {
			inst.BaseDomain = inst.Name + "." + base
		}
		for _, l := range e.Metadata.Links {
			switch l.Type {
			case linkTypeConfigs:
				inst.Repositories.Configs = repoFromURL(l.URL)
			case linkTypeMCs:
				inst.Repositories.ManagementClusters = repoFromURL(l.URL)
			}
		}
		out = append(out, inst)
	}
	if len(out) == 0 {
		return nil, errors.New("no Resource of type installation")
	}
	return out, nil
}

// repoFromURL is owner/repo of a github.com repository URL, or "".
func repoFromURL(u string) string {
	u = strings.TrimSuffix(strings.TrimSpace(u), "/")
	for _, prefix := range []string{"https://github.com/", "http://github.com/"} {
		if rest, ok := strings.CutPrefix(u, prefix); ok {
			if _, _, err := gh.SplitRepo(rest); err == nil {
				return rest
			}
		}
	}
	return ""
}

// tunnelServiceSuffix is the DNS suffix of the tunnel's Services on a host:
// a portal that reaches an installation's Kubernetes API at
// kubernetes-<name>.agent-platform.svc.cluster.local reaches it through the
// tunnel, not at its API — the installation is private.
const tunnelServiceSuffix = ".agent-platform.svc.cluster.local"

// tunnelKubernetesHost is the tunnel Service a portal reaches a private
// installation's Kubernetes API through.
func tunnelKubernetesHost(name string) string { return "kubernetes-" + name + tunnelServiceSuffix }

// portalEntry is one installation of the portal's gs.installations block.
type portalEntry struct {
	AuthProvider string   `yaml:"authProvider"`
	BaseDomain   string   `yaml:"baseDomain"`
	Pipeline     string   `yaml:"pipeline"`
	Providers    []string `yaml:"providers"`
	Region       string   `yaml:"region"`
}

// parsePortal reads gs.installations out of the hub's app-config: a ConfigMap
// whose data.values is the chart's values as YAML text, whose
// backstage.appConfig is the app-config as YAML text.
// portalConfig is what the registry reads of a portal's app-config: the
// installations it lists, its base URL, its cluster-token broker, the
// installations whose Kubernetes API it reaches through the tunnel on its host,
// the installations whose agent platform it proxies
// (agentPlatform.kagent.installations), whether the portal is hand-kept:
// its app.extensions is a literal list of its own rather than the shared
// include the customer-portal definition renders — whether its Grafana
// plugin is wired: its proxy carries the plugin's endpoint, the presence
// plugins.grafana.enabled reads back from — and whether its AI chat is
// hand-kept: its own app-config carries the aiChat block, so its environment
// supplies the chat's key and the agent-platform Component renders no
// credentials Secret for it.
type portalConfig struct {
	Installations   map[string]portalEntry
	BaseURL         string
	BrokerTokenURL  string
	Tunnelled       map[string]bool
	PlatformProxied map[string]bool
	HandKept        bool
	GrafanaWired    bool
	HandKeptChat    bool
	// Name is the portal chart's name the values set, the ServiceAccount
	// its pods run as; empty for the chart's default.
	Name string
}

func parsePortalConfig(data string) (*portalConfig, error) {
	var cm struct {
		Data struct {
			Values string `yaml:"values"`
		} `yaml:"data"`
	}
	if err := yaml.Unmarshal([]byte(data), &cm); err != nil {
		return nil, fmt.Errorf("decode the ConfigMap: %w", err)
	}
	if cm.Data.Values == "" {
		return nil, errors.New("the ConfigMap has no data.values")
	}
	var values struct {
		Name      string `yaml:"name"`
		Backstage struct {
			AppConfig string `yaml:"appConfig"`
		} `yaml:"backstage"`
	}
	if err := yaml.Unmarshal([]byte(cm.Data.Values), &values); err != nil {
		return nil, fmt.Errorf("decode data.values: %w", err)
	}
	if values.Backstage.AppConfig == "" {
		return nil, errors.New("data.values has no backstage.appConfig")
	}
	var appConfig struct {
		App struct {
			BaseURL    string    `yaml:"baseUrl"`
			Extensions yaml.Node `yaml:"extensions"`
		} `yaml:"app"`
		GS struct {
			Installations      map[string]portalEntry `yaml:"installations"`
			ClusterTokenBroker struct {
				TokenURL string `yaml:"tokenUrl"`
			} `yaml:"clusterTokenBroker"`
		} `yaml:"gs"`
		Kubernetes struct {
			ClusterLocatorMethods []struct {
				Clusters []struct {
					Name string `yaml:"name"`
					URL  string `yaml:"url"`
				} `yaml:"clusters"`
			} `yaml:"clusterLocatorMethods"`
		} `yaml:"kubernetes"`
		AgentPlatform struct {
			Kagent struct {
				Installations map[string]struct{} `yaml:"installations"`
			} `yaml:"kagent"`
		} `yaml:"agentPlatform"`
		Proxy struct {
			Endpoints map[string]yaml.Node `yaml:"endpoints"`
		} `yaml:"proxy"`
		AIChat yaml.Node `yaml:"aiChat"`
	}
	if err := yaml.Unmarshal([]byte(values.Backstage.AppConfig), &appConfig); err != nil {
		return nil, fmt.Errorf("decode backstage.appConfig: %w", err)
	}
	if len(appConfig.GS.Installations) == 0 {
		return nil, errors.New("backstage.appConfig has no gs.installations")
	}
	_, grafanaWired := appConfig.Proxy.Endpoints[render.PortalGrafanaProxy]
	cfg := &portalConfig{Installations: appConfig.GS.Installations, BaseURL: appConfig.App.BaseURL, BrokerTokenURL: appConfig.GS.ClusterTokenBroker.TokenURL,
		Tunnelled: map[string]bool{}, PlatformProxied: map[string]bool{}, HandKept: appConfig.App.Extensions.Kind == yaml.SequenceNode, GrafanaWired: grafanaWired, HandKeptChat: !appConfig.AIChat.IsZero(), Name: values.Name}
	for _, m := range appConfig.Kubernetes.ClusterLocatorMethods {
		for _, cluster := range m.Clusters {
			if hostOf(cluster.URL) == tunnelKubernetesHost(cluster.Name) {
				cfg.Tunnelled[cluster.Name] = true
			}
		}
	}
	for name := range appConfig.AgentPlatform.Kagent.Installations {
		cfg.PlatformProxied[name] = true
	}
	return cfg, nil
}

// Find answers the installation called name.
func (r *Registry) Find(name string) (Installation, bool) {
	for _, inst := range r.Installations {
		if inst.Name == name {
			return inst, true
		}
	}
	return Installation{}, false
}

// Select narrows the registry to the names wanted (empty: every
// installation) and, when customer is set, to that customer's; a wanted name
// the registry does not have is an error naming the sources.
func (r *Registry) Select(wanted []string, customer string) ([]Installation, error) {
	for _, w := range wanted {
		if _, ok := r.Find(w); !ok {
			return nil, fmt.Errorf("installation %q is not in the registry (%s, %s)", w, r.Catalog, r.Portal)
		}
	}
	selected := make([]Installation, 0, len(r.Installations))
	for _, inst := range r.Installations {
		if len(wanted) > 0 && !slices.Contains(wanted, inst.Name) {
			continue
		}
		if customer != "" && inst.Customer != customer {
			continue
		}
		selected = append(selected, inst)
	}
	return selected, nil
}
