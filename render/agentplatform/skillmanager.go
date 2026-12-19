package agentplatform

import "github.com/giantswarm/giantswarm-platform-manager/render"

// skillManagerDexClient is the skill-manager's own client at Dex: people sign
// in at its authorization server, which muster signs in at, as this client.
// The meta chart names the same client ID and reads its secret from
// skillManagerDexClientSecret in the skill-manager's namespace.
const skillManagerDexClient = componentSkillManager

const (
	skillManagerGitHubChartFloor = "4.205.0"
	skillManagerGitHubFloor      = "0.8.0-rc.1"
)

// skillManagerDexClientSecret holds the skill-manager's Dex client secret
// under skillManagerDexClientSecretKey, the key helm-mcp-lib reads.
const (
	skillManagerDexClientSecret    = "skill-manager-dex-client" // #nosec G101 -- a Secret name, not a value
	skillManagerDexClientSecretKey = "dex-client-secret"        // #nosec G101 -- a Secret key, not a value
)

const (
	skillManagerValkeyUser   = componentSkillManager
	skillManagerValkeySecret = "skill-manager-valkey" // #nosec G101 -- a Secret name, not a value
	modelManagerValkeySecret = "model-manager-valkey" // #nosec G101 -- a Secret name, not a value
)

// skillManagerRedirectURI is where Dex sends a sign-in at the skill-manager's
// authorization server back to.
func (in *Input) skillManagerRedirectURI() string {
	return "https://" + in.host(componentSkillManager) + "/oauth/callback"
}

// skillManagerDexClientSecretValue is the generated value of the
// skill-manager's Dex client secret, one value for Dex's Secret and the
// skill-manager's.
func (in *Input) skillManagerDexClientSecretValue() string {
	return in.generatedName("skill-manager-dex-client-secret")
}

// skillManagerDexClientEntry is the skill-manager's client in the Dex patch.
func (in *Input) skillManagerDexClientEntry() render.Map {
	redirectURIs := []string{in.skillManagerRedirectURI()}
	if in.skillManagerGitHubClient.ClientID != "" {
		redirectURIs = append(redirectURIs, "https://"+in.host(componentSkillManager)+"/connect/github")
	}
	return render.Map{e("id", skillManagerDexClient), e("name", skillManagerDexClient),
		e("secretRef", dexClientRef(skillManagerDexClient)),
		e("redirectURIs", redirectURIs)}
}

func (in *Input) validateSkillManagerGitHubClient() error {
	if in.skillManagerGitHubClient.ClientID == "" {
		return nil
	}
	const input = "skillManager.github.oauth.client"
	if !in.skillManager() || !floorAtLeast(in.Versions.Chart, skillManagerGitHubChartFloor) {
		return refuse(input + " requires Skill Manager on the 4 chart line and a versions.chart floor of " + skillManagerGitHubChartFloor + " or later")
	}
	if !floorAtLeast(in.Versions.Components[componentSkillManager], skillManagerGitHubFloor) {
		return refuse(input + " requires a skill-manager version floor of " + skillManagerGitHubFloor + " or later")
	}
	if in.SkillManagerAppSecret == "" {
		return refuse(input + " requires skillManager.github.app.secretName for the skills App's installation access")
	}
	return nil
}

func (in *Input) skillManagerOAuthValues() render.Map {
	if !in.skillManager() || !holdAdmits(in.Versions.Chart, "4.205.0") {
		return nil
	}
	if hold := in.Versions.Components[componentSkillManager]; hold != "" &&
		(!componentFloorAtLeast(hold, "0.6.0") || !holdAdmits(hold, "0.6.0")) {
		return nil
	}
	return in.managerOAuthValues(nil, nil)
}

func (in *Input) managerOAuthValues(authorizationServer, resourceServer render.Map) render.Map {
	client := in.serverOptions().PrivateClient
	var values render.Map
	if client != nil {
		documents := render.Map{
			e("enabled", true),
			e("preRegistered", []render.Map{client.Map()}),
		}
		authorizationServer = append(authorizationServer, e("clientIDMetadataDocuments", documents))
		values = append(values, e("extraEnv", []render.Map{{
			e("name", "OAUTH_ALLOW_PRIVATE_IP_REDIRECT_URI_HOSTS"),
			e("value", in.host(componentMuster)),
		}}))
	}
	var oauth render.Map
	if len(authorizationServer) > 0 {
		oauth = append(oauth, e("authorizationServer", authorizationServer))
	}
	if len(resourceServer) > 0 {
		oauth = append(oauth, e("resourceServer", resourceServer))
	}
	if len(oauth) > 0 {
		values = append(render.Map{e("oauth", oauth)}, values...)
	}
	return values
}

func managerValkeyRefs(manager, secret string) []render.Map {
	return []render.Map{{e("kind", "Secret"), e("name", secret), e("valuesKey", "password"),
		e("targetPath", "valkey.auth.aclUsers."+manager+".password")}}
}

func (in *Input) skillManagerSecrets(r *render.Result, add func(file string, f render.File)) {
	if !in.skillManager() {
		return
	}
	add(skillManagerDexClientSecret+".yaml", render.Secret(skillManagerDexClientSecret, platformNamespace, teamLabels,
		render.DexClientSecretKey(skillManagerDexClientSecretKey, in.skillManagerDexClientSecretValue())))
	add(dexClientSecretFile(skillManagerDexClient), dexClientSecret(skillManagerDexClient, in.skillManagerDexClientSecretValue()))
	in.managerValkeySecrets(r, add, skillManagerValkeySecret)
}

func (in *Input) managerValkeySecrets(r *render.Result, add func(file string, f render.File), secret string) {
	password := in.generated("password", secret+"-password", render.Alphanumeric, 32)
	revisionName := in.generatedName(secret + "-revision")
	revision := render.GeneratedKey(revisionKey, revisionName, render.Alphanumeric, revisionLength)
	r.Revision(revisionName, password, revision)
	add(secret+".yaml", render.Secret(secret, platformNamespace, teamLabels, password))
	add(secret+"-flux.yaml", render.Secret(secret, fluxNamespace, teamLabels, password, revision))
}
