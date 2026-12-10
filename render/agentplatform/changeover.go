package agentplatform

import (
	"fmt"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// PlatformPublicNamespace is the person's choice of the platform public
// namespace public-agents (platformPublicNamespace.*): the change-over that
// makes it the platform's shared place in place of the kagent namespace,
// and the hosts muster's outbound guard lets its connectors reach
// (privatehosts.go).
type PlatformPublicNamespace struct {
	ChangeOver   bool     `json:"changeOver"`
	PrivateHosts []string `json:"privateHosts"`
}

// The inputs, by their schema paths: the change-over, and the organizations'
// switch it needs.
const (
	inputChangeOver           = "platformPublicNamespace.changeOver"
	inputOrganizationsEnabled = "organizations.enabled"
)

// changeOverChart is the first meta chart that carries the change-over out
// (giantswarm/agent-platform#1575, from 4.191.0-rc.1). 4.190.0 already takes
// the key and does nothing with it, so a hold there would take the input and
// change nothing. The stable release, so a stable-only installation without
// a hold takes the input as well.
const changeOverChart = "4.191.0"

// publicAgentsNamespace is the platform public namespace, the platform's
// shared place after the change-over.
const publicAgentsNamespace = "public-agents"

// changeOver says whether the change-over is on; checkChangeOver has refused
// it where the installation cannot take it.
func (in *Input) changeOver() bool { return in.PlatformPublicNamespace.ChangeOver }

// sharedNamespace is the platform's shared place, which the meta chart names
// agent-platform.platformNamespace: the kagent namespace, public-agents after
// the change-over. The installation's models live there; the kagent
// components stay in the kagent namespace.
func (in *Input) sharedNamespace() string {
	if in.changeOver() {
		return publicAgentsNamespace
	}
	return kagentNamespace
}

// changeOverValues appends the change-over to the configmap patch, only
// while it is on: off, the chart's default stands. The meta chart hands the
// value to the connectivity release itself.
func (in *Input) changeOverValues(m render.Map) render.Map {
	if !in.changeOver() {
		return m
	}
	return append(m, e("platformPublicNamespace", render.Map{e("changeOver", true)}))
}

// checkChangeOver refuses the change-over off the 4 chart line, where the
// installation does not resolve a meta chart at or above changeOverChart,
// and with the organizations off, each typed or read back from the record
// alike: public-agents exists only with the organizations, so the meta chart
// would fail the release's render after the merge
// (agent-platform.validatePlatformChangeOver). Refused here, nothing is
// committed. The meta chart's refusal of an agent-platform-operator below the
// release with the copies in public-agents stays the chart's.
func (in *Input) checkChangeOver() error {
	if !in.changeOver() {
		return nil
	}
	if in.Installation.ChartLine != lineFour {
		return in.refuseOffLineFour(inputChangeOver)
	}
	if !resolvable(changeOverChart, in.Versions.Chart, in.ReleaseCandidates) {
		return refuse(fmt.Sprintf("%s needs the meta chart %s or later%s, the first that carries the change-over out, and this installation resolves the meta chart from %s; move or lift the hold first", describe(inputChangeOver), changeOverChart, candidate(changeOverChart), orRange(in.Versions.Chart, in.chartSemver())))
	}
	if !in.Organizations.Enabled {
		return refuse(fmt.Sprintf("%s needs %s, and the organizations are off: public-agents, where the change-over moves the platform's shared agents, exists only with the organizations, so the meta chart refuses the render; turn the organizations on first (%s: true), or turn the change-over off (%s: false)", describe(inputChangeOver), describe(inputOrganizationsEnabled), inputOrganizationsEnabled, inputChangeOver))
	}
	return nil
}
