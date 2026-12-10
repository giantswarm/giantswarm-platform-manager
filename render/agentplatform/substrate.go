package agentplatform

import (
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// Agent Substrate — the kagent runtime of the meta chart's 4 line (4.49.0 and
// later) — issues each agent's pod certificates through
// certificates.k8s.io PodCertificateRequest and distributes its CA
// through ClusterTrustBundle projected volumes. Both are beta and off by
// default: the management cluster needs the three feature gates on the API
// server, the controller manager and every kubelet, and the meta chart refuses
// its install at render time where the API is not served. The record says
// whether the cluster has them (installation.podCertificateRequest, derived
// from the cluster on record, an App or a Flux HelmRelease); a 4-line record without them is refused at
// plan time (checkRecord), and the live probe reads the API (probes).

// PodCertificateRequestResource is the API Agent Substrate needs served, as
// the probe discovers it: the resource and its group.
const PodCertificateRequestResource = "podcertificaterequests.certificates.k8s.io"

// PodCertificateRequestVersions are the versions the API may be served at,
// any one of them: Kubernetes 1.36 serves it at v1beta1, 1.37 at v1 as well
// and prefers v1, and discovery through mcp-kubernetes lists a resource at
// its preferred version only. Agent Substrate uses v1 where it is served and
// v1beta1 otherwise.
var PodCertificateRequestVersions = []string{"v1", "v1beta1"}

// PodCertificateRequestGates are the feature gates the cluster needs enabled
// for the API and its pod certificates: the request API itself (Kubernetes
// 1.35 and later) and the trust bundle with its projection (1.33 and later).
var PodCertificateRequestGates = []string{"PodCertificateRequest", "ClusterTrustBundle", "ClusterTrustBundleProjection"}

// PodCertificateRequestComponents are the kubeadm components the gates are
// set on, as the cluster chart's values name them under
// cluster.internal.advancedConfiguration (each carries a featureGates list of
// {name, enabled, minKubernetesVersion}).
var PodCertificateRequestComponents = []string{"controlPlane.apiServer", "controlPlane.controllerManager", "kubelet"}

// ClusterChartsWithPodCertificateRequest is, per provider cluster chart, the
// first version whose kubeadm configuration enables the three gates by
// default: the one that ships giantswarm/cluster 8.3.0 (cluster#1005, which
// turned them on for every cluster at or above the gates' Kubernetes floors).
// A chart not listed here — cluster-vsphere, whose main pins 8.3.0 without a
// release of it yet; cluster-eks, which pins the 7 line — carries the gates
// only where the record sets them.
var ClusterChartsWithPodCertificateRequest = map[string]string{
	"cluster-aws":            "10.3.0",
	"cluster-azure":          "9.3.0",
	"cluster-cloud-director": "7.3.0",
}

// ClusterSubchart is the chart every provider cluster chart depends on for its
// kubeadm configuration, and ClusterSubchartWithPodCertificateRequest the
// first version of it that enables the three gates by default (cluster#1005).
// A cluster deployed by a Flux HelmRelease is read through it: the chart the
// OCIRepository points at names its version among its dependencies, whatever
// the chart is called.
const (
	ClusterSubchart                          = "cluster"
	ClusterSubchartWithPodCertificateRequest = "8.3.0"
)

// ClusterSubchartHasPodCertificateRequest says whether a chart that depends on
// ClusterSubchart at that version enables the gates by default. False for a
// version that is not a semantic version.
func ClusterSubchartHasPodCertificateRequest(version string) bool {
	v, err := semver.NewVersion(strings.TrimPrefix(version, "v"))
	if err != nil {
		return false
	}
	return !v.LessThan(semver.MustParse(ClusterSubchartWithPodCertificateRequest))
}

// ClusterChartHasPodCertificateRequest says whether a cluster App on that
// chart, at that version, enables the gates by default. False for a chart not
// listed and for a version that is not a semantic version.
func ClusterChartHasPodCertificateRequest(chart, version string) bool {
	first, ok := ClusterChartsWithPodCertificateRequest[chart]
	if !ok {
		return false
	}
	v, err := semver.NewVersion(strings.TrimPrefix(version, "v"))
	if err != nil {
		return false
	}
	return !v.LessThan(semver.MustParse(first))
}

// podCertificateRequestDefaults names the charts that carry the gates by
// default, for a refusal: "cluster-aws 10.3.0, cluster-azure 9.3.0, …".
func podCertificateRequestDefaults() string {
	charts := make([]string, 0, len(ClusterChartsWithPodCertificateRequest))
	for chart := range ClusterChartsWithPodCertificateRequest {
		charts = append(charts, chart)
	}
	slices.Sort(charts)
	for i, chart := range charts {
		charts[i] = chart + " " + ClusterChartsWithPodCertificateRequest[chart]
	}
	return strings.Join(charts, ", ")
}

// capzSnapshotStore is what the installation's configuration renders from a
// CAPZ record's provider facts: the Substrate snapshot store's Workload
// Identity, whose values the meta chart requires at install.
const capzSnapshotStore = "the Substrate snapshot store's Workload Identity (kagent.harness.snapshotStore.crossplane.capz)"

// providerFacts are, per provider, the keys of the record the shared
// configuration renders the snapshot store from: the shared default carries
// them empty, so each installation's record sets them. A provider not listed
// needs none.
var providerFacts = map[string][]render.Fact{
	providerCAPZ: {
		{Key: "provider.azure.subscriptionId", Source: "the subscription of the management cluster's AzureCluster (spec.subscriptionID)", Renders: capzSnapshotStore},
		{Key: "provider.azure.oidcIssuerUrl", Source: "the API server's service-account issuer, the issuer of its /.well-known/openid-configuration (AzureCluster status.oidcIssuerProfile.issuerURL)", Renders: capzSnapshotStore},
	},
}

// Facts are the provider's facts where kagent runs on the 4 chart line — the
// line the policy selects counts —: the line whose runtime is the
// Substrate.
func (in *Input) Facts() []render.Fact {
	if in.Installation.ChartLine != lineFour || !in.kagent() {
		return nil
	}
	return providerFacts[in.Installation.Provider]
}
