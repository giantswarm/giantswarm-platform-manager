package agentplatform

import "github.com/giantswarm/giantswarm-platform-manager/render"

const (
	// connectorManagerChart is the first stable meta chart that derives
	// connector-manager's credential-api URL and egress port.
	connectorManagerChart = "4.208.0"
	// connectorManagerChartCandidate is its first release candidate that does
	// (giantswarm/agent-platform#1767): an exact candidate pin sorts below
	// connectorManagerChart.
	connectorManagerChartCandidate = "4.208.0-rc.34"
	connectorRotationFloor         = "0.6.0-rc.1"
	connectorManagerBrokerSecret   = componentConnectorManager + "-github-broker"
)

type ConnectorManager struct {
	Enabled bool `json:"enabled"`
	Commit  struct {
		Audience string `json:"audience"`
	} `json:"commit"`
}

func (in *Input) checkConnectorManager() error {
	if !in.ConnectorManager.Enabled {
		if in.ConnectorManager.Commit.Audience != "" {
			return refuse("connectorManager.commit.audience requires connectorManager.enabled")
		}
		return nil
	}
	if in.Installation.ChartLine != lineFour {
		return in.refuseOffLineFour("connectorManager.enabled")
	}
	chart := connectorManagerChart
	if in.ReleaseCandidates {
		chart = connectorManagerChartCandidate
	}
	if !resolvable(chart, in.Versions.Chart, in.ReleaseCandidates) {
		return refuse("connectorManager.enabled requires the meta chart " + chart + " or later")
	}
	if hold := in.Versions.Components[componentConnectorManager]; !floorAtLeast(hold, connectorRotationFloor) ||
		(!in.ReleaseCandidates && !floorAtLeast(hold, "0.6.0")) {
		return refuse("connectorManager.enabled requires a versions.components.connector-manager floor of " + connectorRotationFloor + " or later")
	}
	if !in.Organizations.Enabled || !in.credentialAPI() {
		return refuse("connectorManager.enabled requires organizations.enabled and credentialApi.enabled")
	}
	if audience := in.ConnectorManager.Commit.Audience; audience != "" {
		if audience != managerProviderAppName {
			return refuse("connectorManager.commit.audience must name the agent-manager GitHub grant")
		}
		if !in.AgentManagerTokenExchange || !in.Organizations.Commit.Enabled || len(in.CredentialAPI.Commit.Recipients) == 0 {
			return refuse("connectorManager.commit.audience requires the agent-manager GitHub grant, organization commit mode and credential-api recipients")
		}
		if in.federationBrokers() && in.brokerClient() == componentConnectorManager {
			return refuse("connectorManager.commit.audience reserves the connector-manager broker client ID")
		}
	}
	return nil
}

func (in *Input) connectorManagerValues() render.Map {
	if in.ConnectorManager.Commit.Audience == "" {
		return nil
	}
	return render.Map{
		e("namespaces", render.Map{e("flux", in.organizationsPolicy.Flux.Namespace)}),
		e("github", render.Map{
			e("tokenExchange", render.Map{e("audience", in.ConnectorManager.Commit.Audience)}),
		}),
	}
}
