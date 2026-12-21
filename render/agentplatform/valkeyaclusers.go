package agentplatform

import "github.com/giantswarm/giantswarm-platform-manager/render"

// ValkeyACLUserChart is the first meta chart that sets the permissions of
// every platform Valkey client's own ACL user (giantswarm/agent-platform#1762).
// From it on the installation declares each user with its passwordKey in
// valkeySecret and nothing else; below it the legacy wiring renders
// (legacyValkeyACLUsers). Empty while no such release exists; tests set it.
var ValkeyACLUserChart = ""

// chartOwnsValkeyACLUsers says whether the meta chart sets the permissions of
// the clients' Valkey users: on the 4 line, with no versions.chart hold below
// ValkeyACLUserChart.
func (in *Input) chartOwnsValkeyACLUsers() bool {
	return ValkeyACLUserChart != "" && in.Installation.ChartLine == lineFour && holdAdmits(in.Versions.Chart, ValkeyACLUserChart)
}

// valkeyACLUsers are the platform Valkey's clients in the Valkey's namespace
// that run on the installation and log in as their own ACL user of their
// component's name, their password in valkeySecret, in render order. The meta
// chart decides from each one's version whether it uses the user.
func (in *Input) valkeyACLUsers() []string {
	users := in.signInManagers()
	if in.workspaceGitHubEnabled() {
		users = append(users, workspaceManager)
	}
	if in.klausGateway() {
		users = append(users, componentKlausGateway)
	}
	return append(users, componentMuster)
}

// valkeyACLUserPasswordKey is the key of the client's password in valkeySecret.
func valkeyACLUserPasswordKey(client string) string { return client + "-password" }

// valkeyACLUserPassword is the client's generated Valkey password, under its
// key in valkeySecret. Its value is <client>-valkey-password, and muster's
// muster-valkey-user-password: muster-valkey-password is the default user's.
func (in *Input) valkeyACLUserPassword(client string) render.SecretKey {
	name := client + "-valkey-password"
	if client == componentMuster {
		name = "muster-valkey-user-password"
	}
	return in.generated(valkeyACLUserPasswordKey(client), name, render.Alphanumeric, 32)
}

// valkeyACLUserDeclarations are the clients' users in the Valkey release's
// aclUsers, the meta chart adds their permissions: each one's passwordKey,
// and credential-api's user without one, its password read into the release
// (credentialAPIValkeyRefs).
func (in *Input) valkeyACLUserDeclarations() render.Map {
	var users render.Map
	for _, client := range in.valkeyACLUsers() {
		users = append(users, e(client, render.Map{e("passwordKey", valkeyACLUserPasswordKey(client))}))
	}
	if in.credentialAPI() {
		users = append(users, e(credentialAPIValkeyUser, render.Map{}))
	}
	return users
}

// valkeyACLUserPasswords are the clients' passwords for valkeySecret.
func (in *Input) valkeyACLUserPasswords() []render.SecretKey {
	var keys []render.SecretKey
	for _, client := range in.valkeyACLUsers() {
		keys = append(keys, in.valkeyACLUserPassword(client))
	}
	return keys
}

// toolchainManagerValkeyACLUser says whether the toolchain-manager reads its
// Valkey password from valkeySecret.
func (in *Input) toolchainManagerValkeyACLUser() bool {
	return in.toolchainManagerGitHub() && in.chartOwnsValkeyACLUsers()
}

// workspaceManagerValkeyACLUser says whether the workspace-manager reads its
// Valkey password from valkeySecret.
func (in *Input) workspaceManagerValkeyACLUser() bool {
	return in.workspaceGitHubEnabled() && in.chartOwnsValkeyACLUsers()
}
