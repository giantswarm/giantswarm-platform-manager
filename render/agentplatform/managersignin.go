package agentplatform

import "github.com/giantswarm/giantswarm-platform-manager/render"

// managerDexClientSecretKey is the key of a manager's Dex client secret in
// its own Secret (managerDexClientSecret), the key helm-mcp-lib reads.
const managerDexClientSecretKey = "dex-client-secret" // #nosec G101 -- a Secret key, not a value

// managerValkeyPermissions are a manager's Valkey ACL permissions until the
// meta chart grants its key prefix.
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

// klausGatewayValkeyUserChart is the first meta chart that grants
// klaus-gateway's own Valkey user its keys and logs the gateway in as it
// (giantswarm/agent-platform#1746). Below it the declared user has no
// permissions and the gateway stays on the default user.
const klausGatewayValkeyUserChart = "4.208.0-rc.14"

// klausGatewayValkeyUser says whether klaus-gateway logs in to the platform
// Valkey as its own user: where it runs, on the 4 line, with no versions.chart
// hold below klausGatewayValkeyUserChart.
func (in *Input) klausGatewayValkeyUser() bool {
	return in.klausGateway() && in.Installation.ChartLine == lineFour && holdAdmits(in.Versions.Chart, klausGatewayValkeyUserChart)
}

// MusterValkeyUserChart is the first meta chart that grants muster its own
// Valkey user and logs muster in as it (giantswarm/agent-platform#1753) with a
// default muster range at or above musterValkeyUserFloor. Empty while no such
// release exists, and then no installation declares the user.
var MusterValkeyUserChart = ""

// musterValkeyUserFloor is the first muster that logs in as a named Valkey
// user (giantswarm/muster#2205); the meta chart refuses the user on a muster
// range below it.
const musterValkeyUserFloor = "5.80.0-rc.8"

// musterValkeyUser says whether muster logs in to the platform Valkey as its
// own user: on the 4 line, with no versions.chart hold below
// MusterValkeyUserChart and no muster hold below musterValkeyUserFloor.
func (in *Input) musterValkeyUser() bool {
	if MusterValkeyUserChart == "" || in.Installation.ChartLine != lineFour || !holdAdmits(in.Versions.Chart, MusterValkeyUserChart) {
		return false
	}
	hold := in.Versions.Components[componentMuster]
	return hold == "" || floorAtLeast(hold, musterValkeyUserFloor)
}

// valkeyUsers are the platform Valkey's clients that log in as their own
// user of their component's name, its password in managerValkeySecret: the
// sign-in managers, klaus-gateway and muster, in render order.
func (in *Input) valkeyUsers() []string {
	users := in.signInManagers()
	if in.klausGatewayValkeyUser() {
		users = append(users, componentKlausGateway)
	}
	if in.musterValkeyUser() {
		users = append(users, componentMuster)
	}
	return users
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
// Secret and in Dex's, and its Valkey password.
func (in *Input) managerSignInSecrets(r *render.Result, add func(file string, f render.File), manager string) {
	secret, value := managerDexClientSecret(manager), in.managerDexClientSecretValue(manager)
	add(secret+".yaml", render.Secret(secret, platformNamespace, teamLabels, render.DexClientSecretKey(managerDexClientSecretKey, value)))
	add(dexClientSecretFile(manager), dexClientSecret(manager, value))
	in.managerValkeySecrets(r, add, managerValkeySecret(manager))
}

func (in *Input) managerValkeySecrets(r *render.Result, add func(file string, f render.File), secret string) {
	password := in.generated("password", secret+"-password", render.Alphanumeric, 32)
	revisionName := in.generatedName(secret + "-revision")
	revision := render.GeneratedKey(revisionKey, revisionName, render.Alphanumeric, revisionLength)
	r.Revision(revisionName, password, revision)
	add(secret+".yaml", render.Secret(secret, platformNamespace, teamLabels, password))
	add(secret+"-flux.yaml", render.Secret(secret, fluxNamespace, teamLabels, password, revision))
}
