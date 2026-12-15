package agentplatform

import "github.com/giantswarm/giantswarm-platform-manager/render"

// skillManagerDexClient is the skill-manager's own client at Dex: people sign
// in at its authorization server, which muster signs in at, as this client.
// The meta chart names the same client ID and reads its secret from
// skillManagerDexClientSecret in the skill-manager's namespace.
const skillManagerDexClient = componentSkillManager

// skillManagerDexClientSecret holds the skill-manager's Dex client secret
// under skillManagerDexClientSecretKey, the key helm-mcp-lib reads.
const (
	skillManagerDexClientSecret    = "skill-manager-dex-client" // #nosec G101 -- a Secret name, not a value
	skillManagerDexClientSecretKey = "dex-client-secret"        // #nosec G101 -- a Secret key, not a value
)

// skillManagerValkeyUser is the skill-manager's user on the platform Valkey,
// and skillManagerValkeyPasswordKey the key of its password in valkeySecret.
// The meta chart gives the declared user its permissions and points the
// skill-manager's storage at it.
const (
	skillManagerValkeyUser        = componentSkillManager
	skillManagerValkeyPasswordKey = "skill-manager-password" // #nosec G101 -- a Secret key, not a value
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
	return render.Map{e("id", skillManagerDexClient), e("name", skillManagerDexClient),
		e("secretRef", dexClientRef(skillManagerDexClient)),
		e("redirectURIs", []string{in.skillManagerRedirectURI()})}
}

// skillManagerValkeyPassword is the skill-manager's Valkey password, a key of
// valkeySecret.
func (in *Input) skillManagerValkeyPassword() render.SecretKey {
	return in.generated(skillManagerValkeyPasswordKey, "skill-manager-valkey-password", render.Alphanumeric, 32)
}

// skillManagerSecrets adds the skill-manager's Dex client secret: its own
// Secret in the platform namespace and Dex's.
func (in *Input) skillManagerSecrets(add func(file string, f render.File)) {
	if !in.skillManager() {
		return
	}
	add(skillManagerDexClientSecret+".yaml", render.Secret(skillManagerDexClientSecret, platformNamespace, teamLabels,
		render.DexClientSecretKey(skillManagerDexClientSecretKey, in.skillManagerDexClientSecretValue())))
	add(dexClientSecretFile(skillManagerDexClient), dexClientSecret(skillManagerDexClient, in.skillManagerDexClientSecretValue()))
}
