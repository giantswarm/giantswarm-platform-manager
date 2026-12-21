package agentplatform

import "github.com/giantswarm/giantswarm-platform-manager/render"

const (
	skillManagerGitHubChartFloor = "4.205.0"
	skillManagerGitHubFloor      = "0.8.0-rc.1"
)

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
