package agentplatform

import "github.com/giantswarm/giantswarm-platform-manager/render"

// managerDexClientSecretKey is the key of a manager's Dex client secret in
// its own Secret (managerDexClientSecret), the key helm-mcp-lib reads.
const managerDexClientSecretKey = "dex-client-secret" // #nosec G101 -- a Secret key, not a value

// signInManagers are the managers that sign people in at their own
// authorization server as their own Dex client, the component's name, and
// keep their state on their own Valkey user of that name, in render order.
func (in *Input) signInManagers() []string {
	var managers []string
	if in.skillManager() {
		managers = append(managers, componentSkillManager)
	}
	if in.ModelManagerOAuthSignIn {
		managers = append(managers, componentModelManager)
	}
	if in.toolchainManagerGitHub() {
		managers = append(managers, componentToolchainManager)
	}
	return managers
}

// managerGitHubClient is the GitHub App OAuth client whose grants the
// manager holds for each person; a zero ClientID where it holds none.
func (in *Input) managerGitHubClient(manager string) githubOAuthClient {
	switch manager {
	case componentModelManager:
		return in.modelManagerGitHubClient
	case componentSkillManager:
		return in.skillManagerGitHubClient
	case componentToolchainManager:
		return in.toolchainManagerGitHubClient
	}
	return githubOAuthClient{}
}

// managerDexClientSecret is the manager's own Secret in the platform
// namespace that carries its Dex client secret.
func managerDexClientSecret(manager string) string { return manager + "-dex-client" }

// managerIssuer is the manager's own authorization server.
func (in *Input) managerIssuer(manager string) string { return "https://" + in.host(manager) }

// managerDexClientEntry is the manager's client in the Dex patch: Dex sends
// a sign-in back to the manager's callback and, where the manager holds
// people's GitHub grants, to its connect flow, which signs the person in
// before it sends them to GitHub.
func (in *Input) managerDexClientEntry(manager string) render.Map {
	issuer := in.managerIssuer(manager)
	redirectURIs := []string{issuer + "/oauth/callback"}
	if in.managerGitHubClient(manager).ClientID != "" {
		redirectURIs = append(redirectURIs, issuer+"/connect/github")
	}
	return render.Map{e("id", manager), e("name", manager),
		e("secretRef", dexClientRef(manager)),
		e("redirectURIs", redirectURIs)}
}

// managerDexClientSecretValue is the generated value of the manager's Dex
// client secret, one value for Dex's Secret and the manager's.
func (in *Input) managerDexClientSecretValue(manager string) string {
	return in.generatedName(manager + "-dex-client-secret")
}

// managerSignInSecrets are the manager's Dex client secret, in its own
// Secret and in Dex's.
func (in *Input) managerSignInSecrets(add func(file string, f render.File), manager string) {
	secret, value := managerDexClientSecret(manager), in.managerDexClientSecretValue(manager)
	add(secret+".yaml", render.Secret(secret, platformNamespace, teamLabels, render.DexClientSecretKey(managerDexClientSecretKey, value)))
	add(dexClientSecretFile(manager), dexClientSecret(manager, value))
}

