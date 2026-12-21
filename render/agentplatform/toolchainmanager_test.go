package agentplatform

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const (
	testToolchainManagerGitHubChart = "4.215.0"
	keyValuesFromRefs               = "valuesFromRefs"
	keyValuesKey                    = "valuesKey"
	keyTargetPath                   = "targetPath"
	toolchainManagerValkey          = "toolchain-manager-valkey"
)

// withToolchainManagerGitHubRelease takes the meta chart release as cut for
// the test. The tests that call it are not parallel.
func withToolchainManagerGitHubRelease(t *testing.T) {
	t.Helper()
	chart := ToolchainManagerGitHubChart
	ToolchainManagerGitHubChart = testToolchainManagerGitHubChart
	t.Cleanup(func() { ToolchainManagerGitHubChart = chart })
}

func toolchainManagerGitHubInput(t *testing.T) (map[string]any, map[string]string, map[string]any) {
	t.Helper()
	input, supplied := loadInput(t, shapeGiantswarmSlackApp)
	client := map[string]any{
		"id":            "github-toolchain-client",
		keySecretKeyRef: map[string]any{fieldName: "toolchain-manager-app-oauth", fieldKey: keyClientSecret},
	}
	input["toolchainManager"] = map[string]any{keyGitHub: map[string]any{keyOAuth: map[string]any{keyClient: client}}}
	return input, supplied, client
}

func TestToolchainManagerGitHubClient(t *testing.T) {
	withValkeyACLUserChart(t, "")
	withToolchainManagerGitHubRelease(t)
	input, supplied, client := toolchainManagerGitHubInput(t)

	result, err := Render(input, supplied, render.ModeCommit)
	require.NoError(t, err)

	var values map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(treeFile(t, result, "/apps/agent-platform/configmap-values.yaml.patch")), &values))
	require.Equal(t, map[string]any{keyGitHub: map[string]any{keyOAuth: map[string]any{keyClient: client}}}, values[componentToolchainManager])
	users := values[componentValkey].(map[string]any)[componentValkey].(map[string]any)["auth"].(map[string]any)["aclUsers"].(map[string]any)
	require.Equal(t, map[string]any{"permissions": legacyValkeyACLUserPermissions}, users[componentToolchainManager])
	components := values[keyComponents].(map[string]any)
	require.Contains(t, components[componentValkey].(map[string]any)[keyValuesFromRefs], map[string]any{
		fieldKind: kindSecret, fieldName: toolchainManagerValkey, keyValuesKey: "password", keyTargetPath: "valkey.auth.aclUsers.toolchain-manager.password",
	})
	require.Equal(t, []any{map[string]any{
		fieldKind: kindSecret, fieldName: toolchainManagerValkey, keyValuesKey: revisionKey, keyTargetPath: "podAnnotations.toolchain-manager-valkey-revision",
	}}, components[componentToolchainManager].(map[string]any)[keyValuesFromRefs])

	dex := treeFile(t, result, "/apps/dex-app/configmap-values.yaml.patch")
	require.Contains(t, dex, "https://toolchain-manager.glean.example.io/oauth/callback")
	require.Contains(t, dex, "https://toolchain-manager.glean.example.io/connect/github")
	require.Contains(t, dex, "name: dex-client-toolchain-manager")

	for _, file := range []string{"/secrets/toolchain-manager-dex-client.yaml", "/secrets/dex-client-toolchain-manager-secret.yaml", "/secrets/toolchain-manager-valkey.yaml", "/secrets/toolchain-manager-valkey-flux.yaml"} {
		require.NotEmpty(t, treeFile(t, result, file), file)
	}
	require.Contains(t, treeFile(t, result, "/secrets/kustomization.yaml"), "toolchain-manager-dex-client.yaml")
}

func TestToolchainManagerGitHubClientRefusals(t *testing.T) {
	chart := ToolchainManagerGitHubChart
	t.Cleanup(func() { ToolchainManagerGitHubChart = chart })

	input, _, _ := toolchainManagerGitHubInput(t)
	ToolchainManagerGitHubChart = ""
	_, err := Parse(input)
	require.ErrorContains(t, err, "none is released yet")

	withToolchainManagerGitHubRelease(t)
	input["versions"] = map[string]any{keyChart: "4.214.0"}
	_, err = Parse(input)
	require.ErrorContains(t, err, "needs the meta chart "+testToolchainManagerGitHubChart+" or later")

	input["versions"] = map[string]any{keyChart: testToolchainManagerGitHubChart}
	_, err = Parse(input)
	require.NoError(t, err)
}

func TestToolchainManagerWithoutGitHubClientRendersNothing(t *testing.T) {
	input, supplied := loadInput(t, shapeGiantswarmSlackApp)
	result, err := Render(input, supplied, render.ModeCommit)
	require.NoError(t, err)
	for name := range result.Tree() {
		require.False(t, strings.Contains(name, componentToolchainManager), name)
	}
	require.NotContains(t, treeFile(t, result, "/apps/agent-platform/configmap-values.yaml.patch"), componentToolchainManager)
	require.NotContains(t, treeFile(t, result, "/apps/dex-app/configmap-values.yaml.patch"), componentToolchainManager)
}
