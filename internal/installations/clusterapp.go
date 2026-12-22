package installations

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/render/agentplatform"
)

// ClusterAppManifestPath is where the installation's management-clusters
// repository keeps the cluster App the management cluster is created from
// and the ConfigMap with its values: the record of the cluster itself.
func ClusterAppManifestPath(name string) string {
	return "management-clusters/" + name + "/cluster-app-manifests.yaml"
}

// ReleasesRepository holds the fleet's releases: one directory per provider,
// one release.yaml per version naming the version of every component the
// release ships, the provider's cluster chart among them. A release-based
// cluster App — every CAPA and CAPZ management cluster — names its release in
// its values (global.release.version) and carries no chart version of its
// own, or a placeholder the bootstrap left; the chart's version is the
// release's.
const ReleasesRepository = "giantswarm/releases"

// releaseDirectories is, per provider cluster chart, the directory of
// ReleasesRepository that carries its releases.
var releaseDirectories = map[string]string{
	"cluster-aws":            "capa",
	"cluster-azure":          "azure",
	"cluster-cloud-director": "cloud-director",
	"cluster-vsphere":        "vsphere",
	"cluster-eks":            "eks",
	"cluster-proxmox":        "proxmox",
}

// ErrRelease is a release the cluster App on record names that could not be
// read as the person or does not list the App's chart. It is a fact's error,
// not a condition of reading the installation: the fact stays false with the
// reason on the report, and the comparison still runs.
var ErrRelease = errors.New("the release on record")

// ErrChart is the chart a Flux HelmRelease on record takes from its
// OCIRepository that could not be read: the OCIRepository is not on record,
// follows a semver range, or the registry does not answer. Like ErrRelease, it
// is a fact's error: the fact stays false with the reason on the report.
var ErrChart = errors.New("the chart on record")

// ReleasePath is the release.yaml of version in the releases directory of the
// chart's provider; false for a chart without one.
func ReleasePath(chart, version string) (string, bool) {
	dir, ok := releaseDirectories[chart]
	if !ok {
		return "", false
	}
	return dir + "/v" + strings.TrimPrefix(version, "v") + "/release.yaml", true
}

// readAs reads a repository's file on its default branch as the person c
// acts as.
func readAs(c *gh.Client) Reader {
	return func(ctx context.Context, repository, path string) (string, error) {
		owner, repo, err := gh.SplitRepo(repository)
		if err != nil {
			return "", err
		}
		return gh.ReadFile(ctx, c, owner, repo, path)
	}
}

// readPodCertificateRequest reads whether inst's cluster serves
// certificates.k8s.io/v1beta1 PodCertificateRequest, from the cluster on
// record as the person: false for an installation without the manifest (the
// record says nothing, so nothing says yes); a manifest that cannot be read
// or parsed is an error of the report. The cluster is a cluster App, or,
// without one, a Flux HelmRelease with its OCIRepository.
//
// Where the chart's default decides for an App and the values name a
// release, the version is the one the release lists for the chart
// (ReleasesRepository), whatever version the App carries (a release-based
// App's is empty or a placeholder); the App's own version decides only
// without a release. A release that cannot be read or does not list the chart
// is ErrRelease, the fact false.
//
// Where it decides for a HelmRelease, the chart the OCIRepository points at
// is read from its registry (chart) and the version of the cluster subchart it
// depends on decides, whatever the chart is called. A chart that cannot be
// read is ErrChart, the fact false.
func readPodCertificateRequest(ctx context.Context, read Reader, chart ChartConfig, inst Installation) (bool, error) {
	path := ClusterAppManifestPath(inst.Name)
	data, err := read(ctx, inst.Repositories.ManagementClusters, path)
	if errors.Is(err, gh.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("the cluster on record: %w", err)
	}
	app, err := parseClusterApp(data)
	if err != nil {
		return false, fmt.Errorf("the cluster on record: %s in %s: %w", path, inst.Repositories.ManagementClusters, err)
	}
	if app == nil || !app.listsEnableGates() {
		return false, nil
	}
	if !app.readsChart() {
		return true, nil
	}
	if app.helmRelease != "" {
		version, err := app.source.clusterSubchartVersion(ctx, chart)
		if err != nil {
			return false, fmt.Errorf("%w: %s in %s: HelmRelease %s: %w", ErrChart, path, inst.Repositories.ManagementClusters, app.helmRelease, err)
		}
		return agentplatform.ClusterSubchartHasPodCertificateRequest(version), nil
	}
	version := app.version
	if app.release != "" {
		if version, err = releaseChartVersion(ctx, read, app.chart, app.release); err != nil {
			return false, fmt.Errorf("%w: %s in %s names release %s: %w", ErrRelease, path, inst.Repositories.ManagementClusters, app.release, err)
		}
	}
	return agentplatform.ClusterChartHasPodCertificateRequest(app.chart, version), nil
}

// releaseChartVersion is the version of chart that release ships, read from
// ReleasesRepository as the person.
func releaseChartVersion(ctx context.Context, read Reader, chart, release string) (string, error) {
	path, ok := ReleasePath(chart, release)
	if !ok {
		return "", fmt.Errorf("no releases directory is known for the chart %s", chart)
	}
	data, err := read(ctx, ReleasesRepository, path)
	if errors.Is(err, gh.ErrNotFound) {
		return "", fmt.Errorf("%s is not in %s", path, ReleasesRepository)
	}
	if err != nil {
		return "", err
	}
	var doc struct {
		Spec struct {
			Components []struct {
				Name    string `yaml:"name"`
				Version string `yaml:"version"`
			} `yaml:"components"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal([]byte(data), &doc); err != nil {
		return "", fmt.Errorf("decode %s in %s: %w", path, ReleasesRepository, err)
	}
	for _, c := range doc.Spec.Components {
		if c.Name == chart {
			return c.Version, nil
		}
	}
	return "", fmt.Errorf("%s in %s lists no component %s", path, ReleasesRepository, chart)
}

// clusterAppDocument is the App document of the manifest: the chart and its
// version, and the ConfigMap the values come from.
type clusterAppDocument struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		Name       string `yaml:"name"`
		Version    string `yaml:"version"`
		UserConfig struct {
			ConfigMap struct {
				Name string `yaml:"name"`
			} `yaml:"configMap"`
		} `yaml:"userConfig"`
	} `yaml:"spec"`
}

// clusterConfigMap is a ConfigMap document of the manifest: its data, the
// chart values as YAML text under a key (values for a cluster App's).
type clusterConfigMap struct {
	Kind     string            `yaml:"kind"`
	Metadata objectMeta        `yaml:"metadata"`
	Data     map[string]string `yaml:"data"`
}

// objectMeta is the name and namespace of a manifest's document.
type objectMeta struct {
	Name      string `yaml:"name"`
	Namespace string `yaml:"namespace"`
}

// helmReleaseDocument is a Flux HelmRelease document of the manifest: the
// OCIRepository its chart comes from and its values, from the ConfigMaps and
// Secrets valuesFrom names in order, then spec.values on top.
type helmReleaseDocument struct {
	Metadata objectMeta `yaml:"metadata"`
	Spec     struct {
		ChartRef struct {
			Kind      string `yaml:"kind"`
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"chartRef"`
		ValuesFrom []struct {
			Kind       string `yaml:"kind"`
			Name       string `yaml:"name"`
			ValuesKey  string `yaml:"valuesKey"`
			TargetPath string `yaml:"targetPath"`
		} `yaml:"valuesFrom"`
		Values map[string]any `yaml:"values"`
	} `yaml:"spec"`
}

// ociRepositoryDocument is a Flux OCIRepository document of the manifest: the
// chart's repository and the reference Flux pulls.
type ociRepositoryDocument struct {
	Metadata objectMeta `yaml:"metadata"`
	Spec     struct {
		URL string `yaml:"url"`
		Ref struct {
			Tag    string `yaml:"tag"`
			SemVer string `yaml:"semver"`
			Digest string `yaml:"digest"`
		} `yaml:"ref"`
	} `yaml:"spec"`
}

// featureGate is one entry of a component's featureGates list in the cluster
// chart's values.
type featureGate struct {
	Name    string `yaml:"name"`
	Enabled bool   `yaml:"enabled"`
}

// gated is a kubeadm component's part of the values: its featureGates list,
// nil where the record sets none (the chart's default list stands) and a
// list where it does (which replaces the default — Helm merges no lists).
type gated struct {
	FeatureGates []featureGate `yaml:"featureGates"`
}

// clusterValues is the part of the cluster App's values the record reads:
// the release the App runs, the API server's OIDC issuers, and under the
// cluster chart's internal.advancedConfiguration the feature gates per
// kubeadm component and the API server's own audit rules.
type clusterValues struct {
	Global struct {
		Release struct {
			Version string `yaml:"version"`
		} `yaml:"release"`
		ControlPlane struct {
			OIDC oidcValues `yaml:"oidc"`
		} `yaml:"controlPlane"`
	} `yaml:"global"`
	Cluster struct {
		Internal struct {
			AdvancedConfiguration struct {
				ControlPlane struct {
					APIServer struct {
						gated       `yaml:",inline"`
						AuditPolicy struct {
							ExtraRules []auditRule `yaml:"extraRules"`
						} `yaml:"auditPolicy"`
					} `yaml:"apiServer"`
					ControllerManager gated `yaml:"controllerManager"`
				} `yaml:"controlPlane"`
				Kubelet gated `yaml:"kubelet"`
			} `yaml:"advancedConfiguration"`
		} `yaml:"internal"`
	} `yaml:"cluster"`
}

// components are the values' three components, in the order the definition
// names them (agentplatform.PodCertificateRequestComponents).
func (v clusterValues) components() []gated {
	ac := v.Cluster.Internal.AdvancedConfiguration
	return []gated{ac.ControlPlane.APIServer.gated, ac.ControlPlane.ControllerManager, ac.Kubelet}
}

// clusterApp is what the record says about the cluster. For a cluster App:
// the chart, the version the App carries (empty or a placeholder for a
// release-based App) and the release the values name (empty for an App
// pinned to a chart version). For a Flux HelmRelease: its namespace/name and
// the chart source its OCIRepository names. And the values either way.
type clusterApp struct {
	chart, version, release string
	helmRelease             string
	source                  chartSource
	values                  clusterValues
}

// kindHelmRelease is the Flux kind a cluster on record is deployed by once it
// is no App.
const kindHelmRelease = "HelmRelease"

// parseClusterApp reads the manifest: the App of a cluster chart with the
// values of the ConfigMap it names, or, without one, the first Flux
// HelmRelease whose chart comes from an OCIRepository, with its values and
// the chart source the OCIRepository names. Nil without either.
func parseClusterApp(manifest string) (*clusterApp, error) {
	var app *clusterAppDocument
	var hr *helmReleaseDocument
	configMaps := map[string]string{}
	allConfigMaps := map[objectMeta]map[string]string{}
	repositories := map[objectMeta]ociRepositoryDocument{}
	dec := yaml.NewDecoder(strings.NewReader(manifest))
	for {
		var node yaml.Node
		if err := dec.Decode(&node); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("decode: %w", err)
		}
		var kind struct {
			Kind string `yaml:"kind"`
		}
		if err := node.Decode(&kind); err != nil {
			return nil, fmt.Errorf("decode: %w", err)
		}
		switch kind.Kind {
		case kindApp:
			var a clusterAppDocument
			if err := node.Decode(&a); err != nil {
				return nil, fmt.Errorf("decode the App: %w", err)
			}
			if strings.HasPrefix(a.Spec.Name, "cluster-") && app == nil {
				app = &a
			}
		case kindHelmRelease:
			var h helmReleaseDocument
			if err := node.Decode(&h); err != nil {
				return nil, fmt.Errorf("decode the HelmRelease: %w", err)
			}
			if h.Spec.ChartRef.Kind == kindOCIRepository && hr == nil {
				hr = &h
			}
		case kindOCIRepository:
			var o ociRepositoryDocument
			if err := node.Decode(&o); err != nil {
				return nil, fmt.Errorf("decode the OCIRepository: %w", err)
			}
			repositories[o.Metadata] = o
		case "ConfigMap":
			var cm clusterConfigMap
			if err := node.Decode(&cm); err != nil {
				return nil, fmt.Errorf("decode the ConfigMap: %w", err)
			}
			allConfigMaps[cm.Metadata] = cm.Data
			if cm.Data["values"] != "" {
				configMaps[cm.Metadata.Name] = cm.Data["values"]
			}
		}
	}
	switch {
	case app != nil:
		raw, ok := configMaps[app.Spec.UserConfig.ConfigMap.Name]
		if !ok && len(configMaps) == 1 {
			// The one ConfigMap with values, whatever the App names.
			raw = slices.Collect(maps.Values(configMaps))[0]
		}
		a := &clusterApp{chart: app.Spec.Name, version: app.Spec.Version}
		if err := yaml.Unmarshal([]byte(raw), &a.values); err != nil {
			return nil, fmt.Errorf("decode the cluster App's values: %w", err)
		}
		a.release = a.values.Global.Release.Version
		return a, nil
	case hr != nil:
		return parseHelmRelease(hr, allConfigMaps, repositories)
	}
	return nil, nil
}

// parseHelmRelease reads a Flux HelmRelease of the manifest: its values merged
// as Flux merges them — each valuesFrom ConfigMap in order, spec.values last,
// maps merged key by key and lists replaced — and the chart source its
// OCIRepository names. A ConfigMap the manifest does not hold and a valuesFrom
// Secret are not read, nor is a targetPath entry, which sets one value
// rather than a values document: the values on record are those the manifest
// holds in plain text.
func parseHelmRelease(hr *helmReleaseDocument, configMaps map[objectMeta]map[string]string, repositories map[objectMeta]ociRepositoryDocument) (*clusterApp, error) {
	namespace := hr.Metadata.Namespace
	merged := map[string]any{}
	for _, from := range hr.Spec.ValuesFrom {
		if from.Kind != "ConfigMap" || from.TargetPath != "" {
			continue
		}
		data, ok := configMaps[objectMeta{Name: from.Name, Namespace: namespace}]
		if !ok {
			continue
		}
		key := from.ValuesKey
		if key == "" {
			key = "values.yaml"
		}
		var doc map[string]any
		if err := yaml.Unmarshal([]byte(data[key]), &doc); err != nil {
			return nil, fmt.Errorf("decode the HelmRelease's values from ConfigMap %s key %s: %w", from.Name, key, err)
		}
		mergeValues(merged, doc)
	}
	mergeValues(merged, hr.Spec.Values)
	raw, err := yaml.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("encode the HelmRelease's values: %w", err)
	}
	a := &clusterApp{helmRelease: namespace + "/" + hr.Metadata.Name}
	if err := yaml.Unmarshal(raw, &a.values); err != nil {
		return nil, fmt.Errorf("decode the HelmRelease's values: %w", err)
	}
	ref := hr.Spec.ChartRef
	if ref.Namespace == "" {
		ref.Namespace = namespace
	}
	a.source = chartSource{repository: ref.Namespace + "/" + ref.Name}
	if repo, ok := repositories[objectMeta{Name: ref.Name, Namespace: ref.Namespace}]; ok {
		a.source.found = true
		a.source.url = repo.Spec.URL
		a.source.tag, a.source.semver, a.source.digest = repo.Spec.Ref.Tag, repo.Spec.Ref.SemVer, repo.Spec.Ref.Digest
	}
	return a, nil
}

// mergeValues merges src into dst as Helm and Flux merge values: a map into a
// map key by key, anything else replacing what dst holds, lists included.
func mergeValues(dst, src map[string]any) {
	for k, v := range src {
		if sub, ok := v.(map[string]any); ok {
			if existing, ok := dst[k].(map[string]any); ok {
				mergeValues(existing, sub)
				continue
			}
			copied := map[string]any{}
			mergeValues(copied, sub)
			dst[k] = copied
			continue
		}
		dst[k] = v
	}
}

// listsEnableGates says whether every component whose featureGates list the
// record sets enables every gate Agent Substrate needs: a list on record
// replaces the chart's default, so one that lacks a gate says no whatever the
// chart, and is answered before any chart or release is read.
func (a *clusterApp) listsEnableGates() bool {
	for _, component := range a.values.components() {
		if component.FeatureGates != nil && !enablesGates(component.FeatureGates, agentplatform.PodCertificateRequestGates) {
			return false
		}
	}
	return true
}

// readsChart says whether the chart's default list decides for any
// component: one whose featureGates list the record does not set. A record
// that sets every list is read without the chart or its release.
func (a *clusterApp) readsChart() bool {
	return slices.ContainsFunc(a.values.components(), func(c gated) bool { return c.FeatureGates == nil })
}

// enablesGates says whether every wanted gate is in the list, enabled.
func enablesGates(list []featureGate, wanted []string) bool {
	for _, name := range wanted {
		if !slices.ContainsFunc(list, func(g featureGate) bool { return g.Name == name && g.Enabled }) {
			return false
		}
	}
	return true
}
