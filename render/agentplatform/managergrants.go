package agentplatform

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

type githubOAuthClient struct {
	ProviderName string                   `json:"providerName"`
	ClientID     string                   `json:"id"`
	SecretKeyRef corev1.SecretKeySelector `json:"secretKeyRef"`
}

func (client githubOAuthClient) values() render.Map {
	return render.Map{
		e("id", client.ClientID),
		e("secretKeyRef", render.Map{e("name", client.SecretKeyRef.Name), e("key", client.SecretKeyRef.Key)}),
	}
}

// modelManagerGrantChart is the first meta chart whose own
// components.model-manager.versionRange starts at the model-manager's grant
// floor or later, its first release candidate with it: the range was
// ">=1.14.0 <2.0.0" before giantswarm/agent-platform#1455 and
// ">=1.22.0-rc.1 <2.0.0-0" from it on (">=2.0.0 <3.0.0" since #1619). Its
// release is 4.185.0.
const modelManagerGrantChart = "4.185.0-rc.1"

// managerGrant is a manager's GitHub grant exchange. defaultChart is the first
// meta chart whose own range of the manager starts at minimumVersion or
// later: without a versions.components hold of the manager, a meta chart the
// installation may resolve at or above it brings an exchange-capable release.
// Empty, the exchange requires the hold.
type managerGrant struct {
	component, input, issuer, minimumVersion, defaultChart string
}

func (in *Input) additionalManagerGrants() []managerGrant {
	var grants []managerGrant
	if in.ClusterManagerTokenExchange {
		grants = append(grants, managerGrant{componentClusterManager, "clusterManager", "https://github.com/apps/giantswarm-cluster-manager", "0.37.0-rc.1", ""})
	}
	if in.ModelManagerTokenExchange {
		grants = append(grants, managerGrant{componentModelManager, "modelManager", "https://github.com/apps/giantswarm-model-manager", "1.20.0-rc.10", modelManagerGrantChart})
	}
	if in.SkillManagerTokenExchange {
		grants = append(grants, managerGrant{componentSkillManager, "skillManager", "https://github.com/apps/giantswarm-agent-skills", "0.2.0-rc.1", ""})
	}
	return grants
}

func (in *Input) hasManagerGrantExchange() bool {
	return in.AgentManagerTokenExchange || len(in.additionalManagerGrants()) > 0
}

func (grant managerGrant) brokerSecret() string { return grant.component + "-github-broker" }

func (grant managerGrant) providerApp() render.Map {
	return render.Map{
		e("name", grant.component), e("issuer", grant.issuer),
		e("authorizationEndpoint", "https://github.com/login/oauth/authorize"),
		e("tokenEndpoint", "https://github.com/login/oauth/access_token"),
		e("expectedIssuer", githubGrantIssuer),
		e("clientCredentialsSecretRef", render.Map{e("name", "giantswarm-"+grant.component+"-oauth-client")}),
	}
}

func (in *Input) managerGrantValues(component string) render.Map {
	return render.Map{e("enabled", true), e("tokenExchange", render.Map{
		e("tokenEndpoint", "https://"+in.host("muster")+"/oauth/token"),
		e("audience", component), e("existingSecret", component+"-github-broker"),
	})}
}

func (in *Input) managerBrokerKey(grant managerGrant) render.SecretKey {
	return in.generated("client-secret", grant.component+"-broker-client-secret", render.Base64, 32)
}

func (in *Input) managerBrokerCredentials(grant managerGrant) render.File {
	return render.Secret(grant.brokerSecret(), platformNamespace, teamLabels,
		render.ValueKey("client-id", grant.component), in.managerBrokerKey(grant))
}

func (in *Input) validateAdditionalManagerGrants() error {
	for _, grant := range in.additionalManagerGrants() {
		field := grant.input + ".github.tokenExchange.enabled"
		if grant.component != componentClusterManager {
			field = grant.input + ".github.oauth.tokenExchange.enabled"
		}
		running := map[string]bool{
			componentClusterManager: in.clusterManager(),
			componentModelManager:   in.modelManager(),
			componentSkillManager:   in.skillManager(),
		}[grant.component]
		if in.Installation.ChartLine != lineFour || !running {
			return refuse(field + " requires " + grant.component + " on the 4 chart line")
		}
		if !holdAdmits(in.Versions.Chart, managerExchangeChart) {
			return refuse(field + " requires the meta chart " + managerExchangeChart + " or later")
		}
		// A hold decides alone. Without one the meta chart's own range of the
		// manager does, where a defaultChart names the first chart whose range
		// starts at the floor; otherwise the hold is required.
		if hold := in.Versions.Components[grant.component]; hold != "" || grant.defaultChart == "" {
			if !floorAtLeast(hold, grant.minimumVersion) {
				return refuse(field + " requires a versions.components." + grant.component + " floor of " + grant.minimumVersion + " or later")
			}
		} else if !holdAdmits(in.Versions.Chart, grant.defaultChart) {
			return refuse(fmt.Sprintf("%s requires %s %s or later: without a versions.components.%s hold the meta chart's own range applies, and versions.chart holds a meta chart below %s, the first whose %s range starts there; hold versions.components.%s at a floor of %s or later, or versions.chart at %s or later",
				field, grant.component, grant.minimumVersion, grant.component, grant.defaultChart, grant.component, grant.component, grant.minimumVersion, grant.defaultChart))
		}
		if hold := in.Versions.Components[componentMuster]; hold != "" && !floorAtLeast(hold, musterGrantFloor) {
			return refuse(field + " requires a muster version floor of " + musterGrantFloor + " or later")
		}
		if in.federationBrokers() && in.brokerClient() == grant.component {
			return refuse(field + " reserves the " + grant.component + " broker client ID")
		}
		for _, target := range in.Installation.Federation.Targets {
			if target.Installation == grant.component {
				return refuse(field + " reserves the " + grant.component + " broker target")
			}
		}
		if grant.component == componentSkillManager && in.SkillManagerAppSecret == "" {
			return refuse(field + " requires skillManager.github.app.secretName for the skills App's installation access")
		}
	}
	return nil
}
