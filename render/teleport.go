package render

const (
	ClusterAppManifest    = "cluster-app-manifests.yaml"
	TeleportCustomer      = "giantswarm"
	AgentgatewayTunnelApp = "agentgateway"
	KubernetesTunnelApp   = "kubernetes"
)

func ClusterAppManifestPath(installation string) string {
	return "management-clusters/" + installation + "/" + ClusterAppManifest
}

// TeleportApps describes which applications the target advertises.
type TeleportApps struct {
	Installation string   `yaml:"installation"`
	Kinds        []string `yaml:"kinds"`
}

func (a TeleportApps) File() File {
	return File{Content: MustYAML(a)}
}

func FederationTeleportApps(installation string, private bool, servers []string, agentgateway bool) TeleportApps {
	apps := TeleportApps{Installation: installation}
	if private {
		apps.Kinds = append(apps.Kinds, DexTunnelApp)
		apps.Kinds = append(apps.Kinds, servers...)
		if agentgateway {
			apps.Kinds = append(apps.Kinds, AgentgatewayTunnelApp)
		}
		apps.Kinds = append(apps.Kinds, KubernetesTunnelApp)
	}
	return apps
}
