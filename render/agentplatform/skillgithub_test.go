package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const (
	keyApp          = "app"
	keySecretKeyRef = "secretKeyRef"
)

func TestSkillManagerGitHubClient(t *testing.T) {
	input, supplied := managerGrantInput(t, 0, false)
	installationApp := map[string]any{grantAppSecretField: "skills-installation-app"}
	client := map[string]any{
		"id": "github-skill-client",
		keySecretKeyRef: map[string]any{
			fieldName: "skills-oauth-client",
			fieldKey:  keyClientSecret,
		},
	}
	githubOAuth := map[string]any{keyClient: client}
	github := map[string]any{keyApp: installationApp, keyOAuth: githubOAuth}
	input["skillManager"] = map[string]any{keyGitHub: github}
	componentVersions := map[string]any{componentSkillManager: skillManagerGitHubFloor}
	input["versions"] = map[string]any{keyChart: skillManagerGitHubChartFloor, keyComponents: componentVersions}

	for _, withBroker := range []bool{false, true} {
		githubOAuth[keyTokenExchange] = map[string]any{keyEnabled: withBroker}
		result, err := Render(input, supplied, render.ModeCommit)
		require.NoError(t, err)
		var values map[string]any
		require.NoError(t, yaml.Unmarshal([]byte(treeFile(t, result, "/apps/agent-platform/configmap-values.yaml.patch")), &values))
		configured := values[componentSkillManager].(map[string]any)[keyGitHub].(map[string]any)
		require.Equal(t, true, configured[keyEnabled])
		require.Equal(t, installationApp, configured[keyApp])
		require.Equal(t, map[string]any{keyClient: client}, configured[keyOAuth])
		_, hasBroker := configured[keyTokenExchange]
		require.Equal(t, withBroker, hasBroker)
		dex := treeFile(t, result, "/apps/dex-app/configmap-values.yaml.patch")
		require.Contains(t, dex, "skill-manager.graveler.example.io/oauth/callback")
		require.Contains(t, dex, "skill-manager.graveler.example.io/connect/github")
	}

	githubOAuth[keyTokenExchange] = map[string]any{keyEnabled: false}
	componentVersions[componentSkillManager] = "0.7.1"
	_, err := Parse(input)
	require.ErrorContains(t, err, "requires a skill-manager version floor")
	componentVersions[componentSkillManager] = skillManagerGitHubFloor
	delete(github, keyApp)
	_, err = Parse(input)
	require.ErrorContains(t, err, "requires skillManager.github.app.secretName")
}
