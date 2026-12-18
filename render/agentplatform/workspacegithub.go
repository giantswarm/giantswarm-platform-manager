package agentplatform

import (
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const (
	workspaceManager           = "workspace-manager"
	workspaceOAuthSecret       = "workspace-manager-oauth"  // #nosec G101 -- a Secret name, not a value
	workspaceValkeySecret      = "workspace-manager-valkey" // #nosec G101 -- a Secret name, not a value
	workspaceGrantChartFloor   = "4.208.0-rc.3"
	workspaceManagerGrantFloor = "0.20.0-rc.1"
)

type workspaceGitHub struct {
	Provider        string `json:"provider"`
	ClientID        string `json:"clientID"`
	ClientSecretRef struct {
		Name string `json:"name"`
		Key  string `json:"key"`
	} `json:"clientSecretRef"`
}

func (in *Input) workspaceGitHubEnabled() bool {
	return in.WorkspaceGitHub.Provider == "github"
}

func (in *Input) validateWorkspaceGitHub() error {
	if !in.workspaceGitHubEnabled() {
		return nil
	}
	const input = "workspaceManager.githubOAuth"
	if in.Installation.ChartLine != lineFour || !in.kagent() || in.WorkspacesEnabled == nil || !*in.WorkspacesEnabled {
		return refuse(input + " requires workspaces enabled with kagent on the 4 chart line")
	}
	if !floorAtLeast(in.Versions.Chart, workspaceGrantChartFloor) {
		return refuse(input + " requires a versions.chart floor of " + workspaceGrantChartFloor + " or later")
	}
	if !floorAtLeast(in.Versions.Components[workspaceManager], workspaceManagerGrantFloor) {
		return refuse(input + " requires a workspace-manager version floor of " + workspaceManagerGrantFloor + " or later")
	}
	if in.WorkspaceGitHub.ClientID == "" || in.WorkspaceGitHub.ClientSecretRef.Name == "" || in.WorkspaceGitHub.ClientSecretRef.Key == "" {
		return refuse(input + " requires clientID and clientSecretRef.name and .key")
	}
	return nil
}

func (in *Input) workspaceIssuer() string {
	return "https://" + in.host(workspaceManager)
}

func (in *Input) workspaceDexClientEntry() render.Map {
	return render.Map{e("id", workspaceManager), e("name", workspaceManager),
		e("secretRef", dexClientRef(workspaceManager)),
		e("redirectURIs", []string{in.workspaceIssuer() + "/oauth/callback"})}
}

func (in *Input) workspaceManagerValues() render.Map {
	app := in.WorkspaceGitHub
	dexIssuer := "https://" + in.host("dex")
	dexClient := render.Map{e("id", workspaceManager),
		e("secretKeyRef", render.Map{e("name", workspaceOAuthSecret), e("key", "dex-client-secret")})}
	openIDProvider := render.Map{e("type", "dex"), e("issuer", dexIssuer), e("client", dexClient)}
	trustedDex := render.Map{e("issuer", dexIssuer), e("jwksURI", dexIssuer+"/keys"),
		e("audiences", []string{in.Installation.MusterClientID, "dex-k8s-authenticator"}),
		e("openIDProvider", true), e("acceptedTypHeaders", []string{"", "JWT"})}
	return render.Map{
		e("githubOAuth", render.Map{e("provider", app.Provider), e("clientID", app.ClientID),
			e("clientSecretRef", render.Map{e("name", app.ClientSecretRef.Name), e("key", app.ClientSecretRef.Key)})}),
		e("oauth", render.Map{
			e("encryptionKey", render.Map{e("secretKeyRef", render.Map{e("name", workspaceOAuthSecret), e("key", "encryption-key")})}),
			e("authorizationServer", render.Map{e("enabled", true), e("issuer", in.workspaceIssuer()), e("openIDProvider", openIDProvider)}),
			e("resourceServer", render.Map{e("requireResourceAccessTokens", false), e("trustedIssuers", []render.Map{trustedDex})}),
		}),
	}
}

func workspaceValkeyRefs() []render.Map {
	return []render.Map{{e("kind", "Secret"), e("name", workspaceValkeySecret), e("valuesKey", "password"),
		e("targetPath", "valkey.auth.aclUsers."+workspaceManager+".password")}}
}

func (in *Input) workspaceGitHubSecrets(add func(string, render.File)) {
	dexSecretValue := in.generatedName("workspace-manager-dex-client-secret")
	add("dex-client-workspace-manager.yaml", dexClientSecret(workspaceManager, dexSecretValue))
	add(workspaceOAuthSecret+".yaml", render.Secret(workspaceOAuthSecret, platformNamespace, teamLabels,
		render.DexClientSecretKey("dex-client-secret", dexSecretValue),
		in.generated("encryption-key", "workspace-manager-oauth-encryption-key", render.Base64, 32)))
	password := in.generated("password", "workspace-manager-valkey-password", render.Alphanumeric, 32)
	add(workspaceValkeySecret+".yaml", render.Secret(workspaceValkeySecret, platformNamespace, teamLabels, password))
	add(workspaceValkeySecret+"-flux.yaml", render.Secret(workspaceValkeySecret, fluxNamespace, teamLabels, password))
}
