package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

func TestWorkspaceGitHubProvisioning(t *testing.T) {
	input, supplied := managerGrantInput(t, 0, false)
	input["workspaces"] = map[string]any{keyEnabled: true}
	input["workspaceManager"] = map[string]any{
		"githubOAuth": map[string]any{
			"provider":        gsGitHub,
			"clientID":        "github-client-id",
			"clientSecretRef": map[string]any{fieldName: "github-app-credentials", fieldKey: keyClientSecret},
		},
	}
	input["versions"] = map[string]any{
		keyChart:      workspaceGrantChartFloor,
		keyComponents: map[string]any{workspaceManager: workspaceManagerGrantFloor},
	}
	legacy, err := Parse(input)
	require.NoError(t, err)
	input["workspaceManager"] = map[string]any{
		keyGitHub: map[string]any{keyOAuth: map[string]any{keyClient: map[string]any{
			"providerName": gsGitHub, "id": "github-client-id",
			keySecretKeyRef: map[string]any{fieldName: "github-app-credentials", fieldKey: keyClientSecret},
		}}},
	}

	resolved, err := Parse(input)
	require.NoError(t, err)
	require.Equal(t, legacy.WorkspaceGitHub, resolved.WorkspaceGitHub)
	result, err := Render(input, supplied, render.ModeCommit)
	require.NoError(t, err)

	dexValue := render.Placeholder(resolved.generatedName("workspace-manager-dex-client-secret"))
	valkeyValue := render.Placeholder(resolved.generatedName("workspace-manager-valkey-password"))
	require.Contains(t, treeFile(t, result, "/secrets/dex-client-workspace-manager.yaml"), dexValue)
	require.Contains(t, treeFile(t, result, "/secrets/workspace-manager-oauth.yaml"), dexValue)
	require.Contains(t, treeFile(t, result, "/secrets/workspace-manager-valkey.yaml"), valkeyValue)
	require.Contains(t, treeFile(t, result, "/secrets/workspace-manager-valkey-flux.yaml"), valkeyValue)
	require.Contains(t, treeFile(t, result, "/apps/dex-app/configmap-values.yaml.patch"), resolved.workspaceIssuer()+"/oauth/callback")
	values := treeFile(t, result, "/apps/agent-platform/configmap-values.yaml.patch")
	require.Contains(t, values, "targetPath: valkey.auth.aclUsers.workspace-manager.password")
	require.Contains(t, values, "name: workspace-manager-oauth")

	input["versions"].(map[string]any)[keyChart] = "4.208.0-rc.2"
	_, err = Parse(input)
	require.ErrorContains(t, err, "requires a versions.chart floor")
}
