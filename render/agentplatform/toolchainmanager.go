package agentplatform

import (
	"fmt"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// componentToolchainManager is the toolchain-manager. The installation turns
// it on by hand (components.toolchain-manager, kept); the definition renders
// only its own sign-in and GitHub grants.
const componentToolchainManager = "toolchain-manager"

const inputToolchainManagerGitHubClient = "toolchainManager.github.oauth.client"

// ToolchainManagerGitHubChart is the first meta chart that derives
// toolchain-manager's authorization server, OAuth storage and connect route
// from its Dex client and Valkey user, with a toolchain-manager range from
// 0.8.0 on, the first that takes github.oauth.client (giantswarm/agent-platform#1740).
// While it is empty the input is refused (fail closed); tests set it.
var ToolchainManagerGitHubChart = "4.208.0-rc.11"

// toolchainManagerGitHub says whether toolchain-manager holds people's GitHub
// grants itself; checkToolchainManagerGitHub has refused it where it cannot.
func (in *Input) toolchainManagerGitHub() bool {
	return in.toolchainManagerGitHubClient.ClientID != ""
}

func (in *Input) checkToolchainManagerGitHub() error {
	if !in.toolchainManagerGitHub() {
		return nil
	}
	if ToolchainManagerGitHubChart == "" {
		return refuse(fmt.Sprintf("%s needs the meta chart release that derives toolchain-manager's authorization server and Valkey storage, and none is released yet", describe(inputToolchainManagerGitHubClient)))
	}
	if in.Installation.ChartLine != lineFour {
		return in.refuseOffLineFour(inputToolchainManagerGitHubClient)
	}
	if !resolvable(ToolchainManagerGitHubChart, in.Versions.Chart, in.ReleaseCandidates) {
		return refuse(fmt.Sprintf("%s needs the meta chart %s or later%s, and this installation resolves the meta chart from %s; move or lift the hold, or wait for the stable release", describe(inputToolchainManagerGitHubClient), ToolchainManagerGitHubChart, candidate(ToolchainManagerGitHubChart), orRange(in.Versions.Chart, in.chartSemver())))
	}
	return nil
}

// toolchainManagerValues are the toolchain-manager's GitHub App OAuth client;
// the meta chart derives the rest from the Dex client and Valkey user.
func (in *Input) toolchainManagerValues(m render.Map) render.Map {
	if !in.toolchainManagerGitHub() {
		return m
	}
	return append(m, e(componentToolchainManager, render.Map{e("github", render.Map{
		e("oauth", render.Map{e("client", in.toolchainManagerGitHubClient.values())}),
	})}))
}
