package plan

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const teleportFixtureInstallation = "maple"
const teleportFixtureMCPApp = "mcp-kubernetes"

const teleportAppManifest = `---
apiVersion: v1
kind: ConfigMap
metadata:
  name: maple-user-values
  annotations:
    owner: platform
data:
  values: |
    global:
      managementCluster: maple
      apps:
        teleportKubeAgent:
          values:
            apps: &teleportApps
              - name: grafana-maple
                uri: http://grafana.monitoring:80
              - name: kubernetes-maple
                uri: https://kubernetes.default.svc:443
                public_addr: kubernetes-maple.teleport.giantswarm.io
                labels: {app: kubernetes, customer: giantswarm, cluster: maple, purpose: browse}
                tls: {mode: verify-server-name, allowed_cas_files: [/var/run/secrets/kubernetes.io/serviceaccount/ca.crt]}
              - name: mcp-kubernetes-maple
                uri: http://mcp-kubernetes.mcp-kubernetes.svc.cluster.local:8080
                public_addr: mcp-kubernetes-maple.teleport.giantswarm.io
                labels: {app: mcp-kubernetes, customer: giantswarm, cluster: maple}
            teleport-kube-agent:
              apps: *teleportApps
---
apiVersion: application.giantswarm.io/v1alpha1
kind: App
metadata:
  name: maple
spec:
  name: cluster-aws
`

func TestReconcileTeleportAppsAdoptsAndPrunesOnlyOwnedNames(t *testing.T) {
	current := []byte(teleportAppManifest)
	wanted := render.TeleportApps{Installation: teleportFixtureInstallation, Kinds: []string{teleportFixtureMCPApp, render.KubernetesTunnelApp}}
	got, err := reconcileTeleportApps(wanted.File().Content, current)
	require.NoError(t, err)
	require.Equal(t, manifestValues(t, current), manifestValues(t, got))
	require.Contains(t, string(got), managedTeleportApps+": kubernetes-maple,mcp-kubernetes-maple")
	require.Contains(t, string(got), "owner: platform")
	again, err := reconcileTeleportApps(wanted.File().Content, got)
	require.NoError(t, err)
	require.Equal(t, got, again)

	wanted.Kinds = []string{render.KubernetesTunnelApp, render.AgentgatewayTunnelApp}
	edited, err := reconcileTeleportApps(wanted.File().Content, got)
	require.NoError(t, err)
	values := manifestValues(t, edited)
	require.Contains(t, values, "apps: *teleportApps")
	require.Contains(t, values, "name: grafana-maple")
	require.Contains(t, values, "allowed_cas_files: [/var/run/secrets/kubernetes.io/serviceaccount/ca.crt]")
	require.Contains(t, values, "purpose: browse")
	require.Contains(t, values, "uri: tcp://agentgateway.agent-platform.svc.cluster.local:8080")
	require.NotContains(t, values, "name: mcp-kubernetes-maple")
}

func TestReconcileTeleportAppsRefusesToAdoptDifferentAccessLabels(t *testing.T) {
	current := bytes.ReplaceAll([]byte(teleportAppManifest), []byte("customer: giantswarm"), []byte("customer: another-tenant"))
	wanted := render.TeleportApps{Installation: teleportFixtureInstallation, Kinds: []string{teleportFixtureMCPApp}}
	_, err := reconcileTeleportApps(wanted.File().Content, current)
	require.ErrorContains(t, err, "mcp-kubernetes-maple has unexpected access labels")
}

func TestDisableTeleportAppsKeepsClusterAccess(t *testing.T) {
	wanted := render.TeleportApps{Installation: teleportFixtureInstallation, Kinds: []string{teleportFixtureMCPApp, render.KubernetesTunnelApp}}
	current, err := reconcileTeleportApps(wanted.File().Content, []byte(teleportAppManifest))
	require.NoError(t, err)
	result := disableTeleportApps(Removal{Current: string(current)}, wanted.File(), nil)
	require.Equal(t, ChangeUpdate, result.Change, result.Error)
	values := manifestValues(t, []byte(result.Content))
	require.Contains(t, values, "name: kubernetes-maple")
	require.NotContains(t, values, "name: mcp-kubernetes-maple")
}

func manifestValues(t *testing.T, data []byte) string {
	t.Helper()
	var configmap struct {
		Data map[string]string
	}
	require.NoError(t, yaml.NewDecoder(bytes.NewReader(data)).Decode(&configmap))
	require.NotEmpty(t, configmap.Data["values"])
	return configmap.Data["values"]
}
