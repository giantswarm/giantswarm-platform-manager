package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

func TestModelManagerGitHubClient(t *testing.T) {
	input, supplied := loadInput(t, shapeGiantswarmSlackApp)
	dexClient := map[string]any{keyEnabled: true}
	input["modelManager"] = map[string]any{
		keyOAuth: map[string]any{keyDexClient: dexClient},
		keyGitHub: map[string]any{keyOAuth: map[string]any{keyClient: map[string]any{
			"id": "github-model-client",
			keySecretKeyRef: map[string]any{
				fieldName: "model-manager-app-oauth",
				fieldKey:  keyClientSecret,
			},
		}}},
	}
	versions := map[string]any{
		keyChart:      modelManagerGitHubChartFloor,
		keyComponents: map[string]any{componentModelManager: modelManagerGitHubFloor},
	}
	input["versions"] = versions

	result, err := Render(input, supplied, render.ModeCommit)
	require.NoError(t, err)
	values := treeFile(t, result, "/apps/agent-platform/configmap-values.yaml.patch")
	require.Contains(t, values, "id: github-model-client")
	require.Contains(t, values, "name: model-manager-app-oauth")
	dex := treeFile(t, result, "/apps/dex-app/configmap-values.yaml.patch")
	require.Contains(t, dex, "/oauth/callback")
	require.Contains(t, dex, "/connect/github")

	dexClient[keyEnabled] = false
	_, err = Parse(input)
	require.ErrorContains(t, err, "requires modelManager.oauth.dexClient.enabled=true")
	dexClient[keyEnabled] = true

	versions[keyChart] = "4.208.0-rc.5"
	_, err = Parse(input)
	require.ErrorContains(t, err, "requires a versions.chart floor")
	versions[keyChart] = modelManagerGitHubChartFloor

	versions[keyComponents].(map[string]any)[componentModelManager] = "2.2.0-rc.8"
	_, err = Parse(input)
	require.ErrorContains(t, err, "requires a model-manager version floor")
}
