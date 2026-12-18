package agentplatform

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const (
	grantTokenEndpointField  = "tokenEndpoint"
	grantAudienceField       = "audience"
	grantExistingSecretField = "existingSecret"
	grantAppSecretField      = "secretName"
	grantFixtureInstallation = "graveler"
)

func managerExchangeInput(component, input string) string {
	if component == componentClusterManager {
		return input + ".github.tokenExchange.enabled"
	}
	return input + ".github.oauth.tokenExchange.enabled"
}

var managerGrantCases = []struct {
	component, input, issuer, minimum, ceiling, older string
}{
	{componentClusterManager, "clusterManager", "https://github.com/apps/giantswarm-cluster-manager", "0.37.0-rc.1", "0.38.0-0", "0.36.0"},
	{componentModelManager, "modelManager", "https://github.com/apps/giantswarm-model-manager", "1.20.0-rc.10", "2.0.0-0", "1.20.0-rc.9"},
	{componentSkillManager, "skillManager", "https://github.com/apps/giantswarm-agent-skills", "0.2.0-rc.1", "0.3.0-0", "0.1.0"},
}

func TestManagerGrantBrokerIsolation(t *testing.T) {
	for selection := 1; selection < 1<<len(managerGrantCases); selection++ {
		for _, withAgent := range []bool{false, true} {
			t.Run(fmt.Sprintf("%03b/agent-%t", selection, withAgent), func(t *testing.T) {
				input, secrets := managerGrantInput(t, selection, withAgent)
				resolved, err := Parse(input)
				require.NoError(t, err)
				result, err := Render(input, secrets, render.ModeCommit)
				require.NoError(t, err)
				broker := credentialValues(t, resolved.brokerValues())
				clients := broker["brokerClients"].(map[string]any)
				audiences := broker["clientAudiences"].(map[string]any)
				targets := broker["targets"].(map[string]any)
				muster := credentialValues(t, resolved.musterValues())["muster"].(map[string]any)
				apps := muster["providerApps"].([]any)
				wantCount := 0
				if withAgent {
					wantCount++
				}
				for index, manager := range managerGrantCases {
					if selection&(1<<index) == 0 {
						require.NotContains(t, clients, manager.component)
						require.NotContains(t, targets, manager.component)
						continue
					}
					wantCount++
					require.Equal(t, []any{manager.component}, audiences[manager.component])
					require.Equal(t, map[string]any{"grantIssuer": manager.issuer}, targets[manager.component])
					for other, allowed := range audiences {
						if other != manager.component {
							require.NotContains(t, allowed, manager.component)
						}
					}
					var app map[string]any
					for _, candidate := range apps {
						if candidate.(map[string]any)[fieldName] == manager.component {
							app = candidate.(map[string]any)
						}
					}
					require.NotNil(t, app)
					require.Equal(t, manager.issuer, app["issuer"])
					require.Equal(t, map[string]any{fieldName: "giantswarm-" + manager.component + "-oauth-client"}, app["clientCredentialsSecretRef"])
					found := false
					for _, files := range result.Files {
						for path, file := range files {
							if strings.HasSuffix(path, "/secrets/"+manager.component+"-github-broker.yaml") {
								found = true
								require.Len(t, file.Generated, 1)
								require.Equal(t, resolved.Installation.Name+"-"+manager.component+"-broker-client-secret", file.Generated[0].Name)
								require.Equal(t, 32, file.Generated[0].Length)
							}
						}
					}
					require.True(t, found, "broker credentials missing for %s", manager.component)
				}
				require.Len(t, clients, wantCount)
				require.Len(t, apps, wantCount)
				require.Equal(t, true, muster["oauth"].(map[string]any)["mcpClient"].(map[string]any)[keyEnabled])
				trusted := credentialValues(t, resolved.trustedIssuers()[0])
				require.Contains(t, trusted["allowedAudiences"], ManagerExchangeSubjectAudience)
			})
		}
	}
}

func TestAdditionalManagerExchangeValues(t *testing.T) {
	for index, manager := range managerGrantCases {
		t.Run(manager.component, func(t *testing.T) {
			input, secrets := managerGrantInput(t, 1<<index, false)
			input["versions"].(map[string]any)[keyChart] = "4.181.0-rc.3"
			result, err := Render(input, secrets, render.ModeCommit)
			require.NoError(t, err)
			var patch map[string]any
			for _, files := range result.Files {
				for path, file := range files {
					if strings.HasSuffix(path, "/apps/agent-platform/configmap-values.yaml.patch") {
						require.NoError(t, yaml.Unmarshal([]byte(file.Content), &patch))
					}
				}
			}
			require.NotNil(t, patch)
			github := patch[manager.component].(map[string]any)[keyGitHub].(map[string]any)
			require.Equal(t, true, github[keyEnabled])
			// #nosec G101 -- public endpoint and Secret reference, no credential values
			require.Equal(t, map[string]any{
				grantTokenEndpointField:  "https://muster.graveler.example.io/oauth/token",
				grantAudienceField:       manager.component,
				grantExistingSecretField: manager.component + "-github-broker",
			}, github[keyTokenExchange])
			if manager.component == componentSkillManager {
				require.Equal(t, map[string]any{grantAppSecretField: "giantswarm-agent-skills-app"}, github["app"])
			}
		})
	}
}

func TestAdditionalManagerGrantVersionGuards(t *testing.T) {
	for index, manager := range managerGrantCases {
		invalids := []string{"older manager", "older muster", "older meta chart", "older meta candidate"}
		if manager.component != componentModelManager {
			// Without its hold the model-manager takes the meta chart's own
			// range: TestModelManagerGrantFloorFromMetaChart.
			invalids = append(invalids, "missing hold")
		}
		for _, invalid := range invalids {
			t.Run(manager.component+"/"+invalid, func(t *testing.T) {
				input, _ := managerGrantInput(t, 1<<index, false)
				holds := input["versions"].(map[string]any)[keyComponents].(map[string]any)
				switch invalid {
				case "missing hold":
					delete(holds, manager.component)
				case "older manager":
					holds[manager.component] = manager.older
				case "older muster":
					holds[componentMuster] = "5.63.1"
				case "older meta chart":
					input["versions"].(map[string]any)[keyChart] = "4.180.2"
				case "older meta candidate":
					input["versions"].(map[string]any)[keyChart] = "4.181.0-rc.2"
				}
				_, err := Parse(input)
				require.Error(t, err)
				require.ErrorContains(t, err, managerExchangeInput(manager.component, manager.input))
			})
		}
	}
}

// The model-manager's exchange needs 1.20.0-rc.10 or later. A
// versions.components.model-manager hold decides alone; without one the meta
// chart's own range does, which starts at 1.22.0-rc.1 or later (2.0.0 today)
// from 4.185.0-rc.1 on, and at 1.14.0 before it.
func TestModelManagerGrantFloorFromMetaChart(t *testing.T) {
	for _, tc := range []struct {
		name, chart, hold, refusal string
	}{
		{name: "no hold, the 4 line's newest chart"},
		{name: "no hold, the first chart with the newer range", chart: "4.185.0-rc.1"},
		{name: "no hold, an older chart", chart: "4.184.0",
			refusal: "versions.chart holds a meta chart below 4.185.0-rc.1, the first whose model-manager range starts there; hold versions.components.model-manager at a floor of 1.20.0-rc.10 or later, or versions.chart at 4.185.0-rc.1 or later"},
		{name: "hold at the floor, an older chart", chart: "4.184.0", hold: ">=1.20.0-rc.10 <2.0.0-0"},
		{name: "hold below the floor, the newest chart", hold: "1.20.0-rc.9",
			refusal: "modelManager.github.oauth.tokenExchange.enabled requires a versions.components.model-manager floor of 1.20.0-rc.10 or later"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, _ := managerGrantInput(t, 1<<1, false)
			versions := input["versions"].(map[string]any)
			holds := versions[keyComponents].(map[string]any)
			delete(holds, componentModelManager)
			if tc.hold != "" {
				holds[componentModelManager] = tc.hold
			}
			if tc.chart != "" {
				versions[keyChart] = tc.chart
			}
			_, err := Parse(input)
			if tc.refusal == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.refusal)
		})
	}
}

func TestAdditionalManagerGrantRequiresRunningManager(t *testing.T) {
	for index, manager := range managerGrantCases {
		t.Run(manager.component, func(t *testing.T) {
			input, _ := managerGrantInput(t, 1<<index, false)
			resolved, err := Parse(input)
			require.NoError(t, err)
			resolved.Installation.ChartLine = lineThree
			require.ErrorContains(t, resolved.validateAdditionalManagerGrants(), managerExchangeInput(manager.component, manager.input))
		})
	}
}

func TestAdditionalManagerGrantRejectsBrokerCollisions(t *testing.T) {
	for index, manager := range managerGrantCases {
		for _, kind := range []string{keyClient, "target"} {
			t.Run(manager.component+"/"+kind, func(t *testing.T) {
				input, _ := managerGrantInput(t, 1<<index, false)
				other, _ := loadInput(t, shapeHubPrivateTarget)
				federation := other["installation"].(map[string]any)["federation"].(map[string]any)
				for _, target := range federation["targets"].([]any) {
					target.(map[string]any)["hubs"] = []any{portalCaseOwn, grantFixtureInstallation}
				}
				if kind == "client" {
					federation["brokerClientId"] = manager.component
				} else {
					federation["targets"].([]any)[0].(map[string]any)["installation"] = manager.component
				}
				input["installation"].(map[string]any)["federation"] = federation
				_, err := Parse(input)
				require.ErrorContains(t, err, "reserves the "+manager.component+" broker "+kind)
			})
		}
	}
}

func TestSkillManagerGrantRequiresInstallationApp(t *testing.T) {
	input, _ := managerGrantInput(t, 1<<2, false)
	delete(input["skillManager"].(map[string]any)[keyGitHub].(map[string]any), "app")
	_, err := Parse(input)
	require.ErrorContains(t, err, "skillManager.github.app.secretName")
}

// The cluster-manager's exchange opens GitHub's API in its egress, for the
// broker-released grant's GET /user and the pull request; off, it does not.
func TestClusterManagerExchangeOpensGitHubEgress(t *testing.T) {
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("exchange %t", on), func(t *testing.T) {
			input, _ := managerGrantInput(t, 1, false)
			input["clusterManager"].(map[string]any)[keyGitHub].(map[string]any)[keyTokenExchange].(map[string]any)[keyEnabled] = on
			resolved, err := Parse(input)
			require.NoError(t, err)
			egress := string(render.MustYAML(resolved.clusterManagerNetworkPolicy()))
			require.Equal(t, on, strings.Contains(egress, "matchName: api.github.com"), egress)
		})
	}
}

func TestAdditionalManagerExchangeOffRemovesBrokerAccess(t *testing.T) {
	for index, manager := range managerGrantCases {
		t.Run(manager.component, func(t *testing.T) {
			input, _ := managerGrantInput(t, 1<<index, false)
			input[manager.input].(map[string]any)[keyGitHub].(map[string]any)[keyTokenExchange].(map[string]any)[keyEnabled] = false
			resolved, err := Parse(input)
			require.NoError(t, err)
			require.False(t, resolved.brokers())
			muster := credentialValues(t, resolved.musterValues())["muster"].(map[string]any)
			require.NotContains(t, muster, "providerApps")
			server := muster["oauth"].(map[string]any)["server"].(map[string]any)
			require.NotContains(t, server, "tokenExchangeBroker")
		})
	}
}

func managerGrantInput(t *testing.T, selection int, withAgent bool) (map[string]any, map[string]string) {
	t.Helper()
	input, secrets := credentialInput(t, shapeGiantswarmSlackAppPub)
	if !withAgent {
		input["agentManager"] = map[string]any{}
	}
	holds := map[string]any{componentMuster: ">=5.63.2 <6.0.0"}
	for index, manager := range managerGrantCases {
		if selection&(1<<index) == 0 {
			continue
		}
		github := map[string]any{keyTokenExchange: map[string]any{keyEnabled: true}}
		if manager.component == componentSkillManager {
			github["app"] = map[string]any{grantAppSecretField: "giantswarm-agent-skills-app"}
		}
		input[manager.input] = map[string]any{keyGitHub: github}
		holds[manager.component] = ">=" + manager.minimum + " <" + manager.ceiling
	}
	input["versions"] = map[string]any{keyComponents: holds}
	return input, secrets
}
