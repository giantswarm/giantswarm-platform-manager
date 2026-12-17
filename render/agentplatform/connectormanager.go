package agentplatform

import "github.com/giantswarm/giantswarm-platform-manager/render"

const (
	connectorManagerChart        = "4.204.0"
	connectorRotationFloor       = "0.6.0-rc.1"
	connectorManagerBrokerSecret = componentConnectorManager + "-github-broker"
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
	if !resolvable(connectorManagerChart, in.Versions.Chart, in.ReleaseCandidates) {
		return refuse("connectorManager.enabled requires the meta chart " + connectorManagerChart + " or later")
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
	values := render.Map{e("credentials", render.Map{
		e("apiURL", "http://credential-api."+credentialAPINamespace+".svc:8080"),
	})}
	if in.ConnectorManager.Commit.Audience != "" {
		values = append(values, e("namespaces", render.Map{e("flux", in.organizationsPolicy.Flux.Namespace)}))
		values = append(values, e("github", render.Map{
			e("tokenExchange", render.Map{e("audience", in.ConnectorManager.Commit.Audience)}),
		}))
	}
	return values
}
