package agentplatform

import "github.com/giantswarm/giantswarm-platform-manager/render"

// managerDexClientSecretKey is the key of a manager's Dex client secret in
// its own Secret (managerDexClientSecret), the key helm-mcp-lib reads.
const managerDexClientSecretKey = "dex-client-secret" // #nosec G101 -- a Secret key, not a value

// managerValkeyPermissions deny a client's Valkey user everything. The meta
// chart replaces them where the client logs in as the user.
const managerValkeyPermissions = "resetchannels -@all"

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

// valkeyUsers are the platform Valkey's clients with a user of their
// component's name, its password in managerValkeySecret, in render order: the
// sign-in managers and, on the 4 line, klaus-gateway where it runs and muster.
// The meta chart sets each user's permissions and decides from the client's
// version whether it logs in as the user or stays on the default one.
func (in *Input) valkeyUsers() []string {
	users := in.signInManagers()
	if in.Installation.ChartLine != lineFour {
		return users
	}
	if in.klausGateway() {
		users = append(users, componentKlausGateway)
	}
	return append(users, componentMuster)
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

// managerValkeySecret is the Secret that carries the manager's Valkey
// password, in the platform namespace and, with its revision, in Flux's.
// muster's is muster-valkey-user: muster-valkey-password already names the
// default user's generated password.
func managerValkeySecret(manager string) string {
	if manager == componentMuster {
		return manager + "-valkey-user"
	}
	return manager + "-valkey"
}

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

// managerValkeyRefs read the manager's Valkey password into the Valkey
// release, and its revision onto the manager's pods so a rotation rolls them.
func managerValkeyRefs(components render.Map, manager string) render.Map {
	secret := managerValkeySecret(manager)
	components = withValuesFromRefs(components, componentValkey, []render.Map{{e("kind", "Secret"), e("name", secret),
		e("valuesKey", "password"), e("targetPath", "valkey.auth.aclUsers."+manager+".password")}})
	return withValuesFromRefs(components, manager, revisionRefs(secret, "podAnnotations."+secret+"-revision"))
}

// managerSignInSecrets are the manager's Dex client secret, in its own
// Secret and in Dex's.
func (in *Input) managerSignInSecrets(add func(file string, f render.File), manager string) {
	secret, value := managerDexClientSecret(manager), in.managerDexClientSecretValue(manager)
	add(secret+".yaml", render.Secret(secret, platformNamespace, teamLabels, render.DexClientSecretKey(managerDexClientSecretKey, value)))
	add(dexClientSecretFile(manager), dexClientSecret(manager, value))
}

func (in *Input) managerValkeySecrets(r *render.Result, add func(file string, f render.File), secret string) {
	password := in.generated("password", secret+"-password", render.Alphanumeric, 32)
	revisionName := in.generatedName(secret + "-revision")
	revision := render.GeneratedKey(revisionKey, revisionName, render.Alphanumeric, revisionLength)
	r.Revision(revisionName, password, revision)
	add(secret+".yaml", render.Secret(secret, platformNamespace, teamLabels, password))
	add(secret+"-flux.yaml", render.Secret(secret, fluxNamespace, teamLabels, password, revision))
}
