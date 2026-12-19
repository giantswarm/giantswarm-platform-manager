package agentplatform

const (
	modelManagerGitHubChartFloor = "4.208.0-rc.7"
	modelManagerGitHubFloor      = "2.2.0-rc.10"
)

func (in *Input) validateModelManagerGitHubClient() error {
	if in.modelManagerGitHubClient.ClientID == "" {
		return nil
	}
	const input = "modelManager.github.oauth.client"
	if !in.ModelManagerOAuthSignIn {
		return refuse(input + " requires modelManager.oauth.dexClient.enabled=true")
	}
	if !floorAtLeast(in.Versions.Chart, modelManagerGitHubChartFloor) {
		return refuse(input + " requires a versions.chart floor of " + modelManagerGitHubChartFloor + " or later")
	}
	if !floorAtLeast(in.Versions.Components[componentModelManager], modelManagerGitHubFloor) {
		return refuse(input + " requires a model-manager version floor of " + modelManagerGitHubFloor + " or later")
	}
	return nil
}
