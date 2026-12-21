package agentplatform

import "github.com/giantswarm/giantswarm-platform-manager/render"

// The wiring of the platform Valkey clients' own users where the meta chart
// is below ValkeyACLUserChart, which replaces only the managers' and
// klaus-gateway's placeholder permissions: each client's password in a Secret
// of its own, read into the Valkey release, and credential-api's permissions
// from here. Nothing here renders from ValkeyACLUserChart on.

// legacyValkeyACLUserPermissions are a client's Valkey ACL permissions until
// the meta chart grants its keys.
const legacyValkeyACLUserPermissions = "resetchannels -@all"

// legacyCredentialAPIValkeyPermissions are credential-api's Valkey ACL
// permissions: its own key prefix and its session store's commands.
const legacyCredentialAPIValkeyPermissions = "resetchannels -@all ~credential-api:* +get +set +getdel +del"

// legacyKlausGatewayValkeyUserChart is the first meta chart that grants
// klaus-gateway's own Valkey user its keys and logs the gateway in as it
// (giantswarm/agent-platform#1746).
const legacyKlausGatewayValkeyUserChart = "4.208.0-rc.14"

// legacyValkeyACLUsers are the clients with a Secret of their own for their
// Valkey password, in render order: the sign-in managers, klaus-gateway where
// it runs on a meta chart from legacyKlausGatewayValkeyUserChart, and the
// workspace-manager where it holds its people's GitHub grants.
func (in *Input) legacyValkeyACLUsers() []string {
	users := in.signInManagers()
	if in.klausGateway() && in.Installation.ChartLine == lineFour && holdAdmits(in.Versions.Chart, legacyKlausGatewayValkeyUserChart) {
		users = append(users, componentKlausGateway)
	}
	if in.workspaceGitHubEnabled() {
		users = append(users, workspaceManager)
	}
	return users
}

// legacyValkeyACLUserSecret carries the client's Valkey password, in the
// platform namespace and, with its revision, in Flux's.
func legacyValkeyACLUserSecret(client string) string { return client + "-valkey" }

// legacyValkeyACLUserSecretNames are the clients' Secrets Flux watches.
func (in *Input) legacyValkeyACLUserSecretNames() []string {
	var names []string
	for _, client := range in.legacyValkeyACLUsers() {
		names = append(names, legacyValkeyACLUserSecret(client))
	}
	return names
}

// legacyValkeyACLUserDeclarations are the clients' users in the Valkey
// release's aclUsers, with the permissions the meta chart replaces, and
// credential-api's with its own.
func (in *Input) legacyValkeyACLUserDeclarations() render.Map {
	var users render.Map
	if in.credentialAPI() {
		// No password here: the Valkey HelmRelease reads it from
		// credentialAPIValkeySecret (credentialAPIValkeyRefs), and Flux lets
		// spec.values win over valuesFrom.
		users = append(users, e(credentialAPIValkeyUser, render.Map{e("permissions", legacyCredentialAPIValkeyPermissions)}))
	}
	for _, client := range in.legacyValkeyACLUsers() {
		users = append(users, e(client, render.Map{e("permissions", legacyValkeyACLUserPermissions)}))
	}
	return users
}

// legacyValkeyACLUserRefs read each client's Valkey password into the Valkey
// release, and the sign-in managers' and klaus-gateway's revision onto their
// pods so a rotation rolls them.
func (in *Input) legacyValkeyACLUserRefs(components render.Map) render.Map {
	for _, client := range in.legacyValkeyACLUsers() {
		secret := legacyValkeyACLUserSecret(client)
		components = withValuesFromRefs(components, componentValkey, []render.Map{{e("kind", "Secret"), e("name", secret),
			e("valuesKey", "password"), e("targetPath", "valkey.auth.aclUsers."+client+".password")}})
		if client != workspaceManager {
			components = withValuesFromRefs(components, client, revisionRefs(secret, "podAnnotations."+secret+"-revision"))
		}
	}
	return components
}

// legacyValkeyACLUserSecrets are each client's Secret with its Valkey
// password, in the platform namespace and in Flux's, the sign-in managers'
// and klaus-gateway's with a revision.
func (in *Input) legacyValkeyACLUserSecrets(r *render.Result, add func(file string, f render.File)) {
	for _, client := range in.legacyValkeyACLUsers() {
		secret := legacyValkeyACLUserSecret(client)
		password := in.generated("password", secret+"-password", render.Alphanumeric, 32)
		if client == workspaceManager {
			add(secret+".yaml", render.Secret(secret, platformNamespace, teamLabels, password))
			add(secret+"-flux.yaml", render.Secret(secret, fluxNamespace, teamLabels, password))
			continue
		}
		revisionName := in.generatedName(secret + "-revision")
		revision := render.GeneratedKey(revisionKey, revisionName, render.Alphanumeric, revisionLength)
		r.Revision(revisionName, password, revision)
		add(secret+".yaml", render.Secret(secret, platformNamespace, teamLabels, password))
		add(secret+"-flux.yaml", render.Secret(secret, fluxNamespace, teamLabels, password, revision))
	}
}
