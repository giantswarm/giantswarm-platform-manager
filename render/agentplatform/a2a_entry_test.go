package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const a2aFixtureConnector = "a2a-outside"
const a2aFixtureApplication = "application"
const a2aFixtureStaff = "staff"
const a2aEmailUsernames = "email"
const a2aFieldBaseDomain = "baseDomain"

func a2aEntryInput(t *testing.T) (map[string]any, map[string]string) {
	t.Helper()
	input, secrets := loadInput(t, shapeOrganizationsApply)
	input["installation"].(map[string]any)["kubernetesUsernameClaim"] = "sub"
	input["installation"].(map[string]any)["federation"].(map[string]any)["connectors"] = []any{
		map[string]any{"hub": portalCaseOwn, "customer": portalTenant, a2aFieldBaseDomain: "gopher.example.com", "first": true},
	}
	input["klausGateway"] = map[string]any{"a2aServer": map[string]any{
		"enabled":           true,
		"staffConnectors":   []any{a2aFixtureStaff},
		"exchangeSecretRef": map[string]any{fieldName: "a2a-exchange", fieldKey: "client-secret"},
		"issuers": []any{map[string]any{
			fieldName: "outside", "issuer": "https://identity.example.com", "audience": a2aFixtureApplication, "connectorId": a2aFixtureConnector,
			"allowedClients": []any{a2aFixtureApplication}, "jwks": map[string]any{"host": "identity.example.com", "path": "/keys", "port": 443},
		}},
	}}
	input["tenants"] = map[string]any{"platform": map[string]any{"users": []any{}}}
	input["musterMcpServerViewers"] = []any{map[string]any{fieldKind: subjectGroup, fieldName: "staff:agents"}}
	return input, secrets
}

func a2aChoice(input map[string]any) map[string]any {
	return input["klausGateway"].(map[string]any)["a2aServer"].(map[string]any)
}

func TestA2AEntryDisabled(t *testing.T) {
	input, secrets := loadInput(t, shapeOrganizationsApply)
	baseline, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)
	input["klausGateway"] = map[string]any{"a2aServer": map[string]any{"enabled": false}}
	disabled, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)
	require.Equal(t, baseline.Tree(), disabled.Tree())
}

func TestA2AEntryWithoutSlack(t *testing.T) {
	input, secrets := a2aEntryInput(t)
	parsed, err := Parse(input)
	require.NoError(t, err)
	require.True(t, parsed.klausGateway())
	require.False(t, parsed.slackGateway())
	result, err := Render(input, secrets, render.ModeCommit)
	require.NoError(t, err)
	configuration := parsed.klausGatewayValues()
	require.Equal(t, false, mapValue(mapValue(configuration, "slack").(render.Map), "enabled"))
	require.Equal(t, false, mapValue(mapValue(configuration, "obo").(render.Map), "enabled"))
	route := mapValue(mapValue(configuration, "agentgatewayRoute").(render.Map), "a2aServer").(render.Map)
	exchange := mapValue(route, "exchange").(render.Map)
	require.Equal(t, []string{"klaus-gateway", "dex-k8s-authenticator", componentKagent}, mapValue(exchange, "audiences"))
	require.Equal(t, "a2a-exchange", mapValue(exchange, "secretName"))
	require.Equal(t, "", treeFile(t, result, "/secrets/"+klausGatewaySlackSecret+".yaml"))

	var dex struct {
		OIDC struct {
			GrantTypes    []string `yaml:"grantTypes"`
			StaticClients map[string]struct {
				AllowedConnectors []string `yaml:"allowedConnectors"`
				TrustedPeers      []string `yaml:"trustedPeers"`
			} `yaml:"staticClients"`
			ExtraStaticClients map[string]struct {
				GrantTypes        []string `yaml:"grantTypes"`
				AllowedConnectors []string `yaml:"allowedConnectors"`
			} `yaml:"extraStaticClients"`
		} `yaml:"oidc"`
	}
	require.NoError(t, yaml.Unmarshal(render.MustYAML(parsed.dexPatch()), &dex))
	require.NotContains(t, dex.OIDC.GrantTypes, a2aClientCredentialsGrant)
	require.Equal(t, []string{a2aExchangeGrant}, dex.OIDC.ExtraStaticClients[a2aExchangeClient].GrantTypes)
	require.Equal(t, []string{a2aFixtureConnector}, dex.OIDC.ExtraStaticClients[a2aExchangeClient].AllowedConnectors)
	for _, name := range []string{"gitopsui", "grafana", "gsCLIAuth", "happa", a2aAuthenticatorKey, "mcpCapi", "mcpKubernetes", "mcpPrometheus", "muster"} {
		require.Equal(t, []string{a2aFixtureStaff}, dex.OIDC.StaticClients[name].AllowedConnectors)
	}
	require.Contains(t, dex.OIDC.StaticClients[a2aAuthenticatorKey].TrustedPeers, a2aExchangeClient)
	connector := mapValue(mapValue(mapValue(mapValue(parsed.dexPatch(), "oidc").(render.Map), "giantswarm").(render.Map), "connectors").(render.Map), a2aFixtureConnector).(render.Map)
	connectorConfiguration := mapValue(connector, "config").(render.Map)
	modifications := mapValue(connectorConfiguration, "claimModifications").(render.Map)
	require.Equal(t, "a2a-outside:", mapValue(mapValue(modifications, "modifyGroupNames").(render.Map), "prefix"))
}

func TestA2AApplicationIdentity(t *testing.T) {
	input, _ := a2aEntryInput(t)
	installation := input["installation"].(map[string]any)
	choice := a2aChoice(input)
	choice["issuers"].([]any)[0].(map[string]any)["issuer"] = "https://dex." + installation[a2aFieldBaseDomain].(string)
	choice["issuers"].([]any)[0].(map[string]any)["audience"] = "klaus-gateway-app"
	choice["applications"] = []any{map[string]any{"id": a2aFixtureApplication, fieldName: "Application", "secretRef": map[string]any{fieldName: "application-client", fieldKey: "secret"}}}
	parsed, err := Parse(input)
	require.NoError(t, err)
	oidc := mapValue(parsed.dexPatch(), "oidc").(render.Map)
	require.Contains(t, mapValue(oidc, "grantTypes"), a2aClientCredentialsGrant)
	clients := mapValue(oidc, "extraStaticClients").(render.Map)
	for _, client := range clients {
		grants := mapValue(client.Value.(render.Map), "grantTypes")
		if a2aFixtureApplication == client.Key {
			require.Equal(t, []string{a2aClientCredentialsGrant}, grants)
		} else {
			require.NotContains(t, grants, a2aClientCredentialsGrant, client.Key)
		}
	}
	require.Equal(t, []string{a2aFixtureApplication}, mapValue(mapValue(clients, "klaus-gateway-app").(render.Map), "trustedPeers"))
	connector := mapValue(mapValue(mapValue(oidc, "giantswarm").(render.Map), "connectors").(render.Map), a2aFixtureConnector).(render.Map)
	configuration := mapValue(connector, "config").(render.Map)
	require.Nil(t, mapValue(configuration, "claimModifications"))
	require.Equal(t, true, mapValue(configuration, "insecureSkipEmailVerified"))
	require.Equal(t, "preferred_username", mapValue(mapValue(configuration, "claimMapping").(render.Map), "email"))
}

func TestA2AOutsideIssuerKeepsEmail(t *testing.T) {
	input, _ := a2aEntryInput(t)
	parsed, err := Parse(input)
	require.NoError(t, err)
	oidc := mapValue(parsed.dexPatch(), "oidc").(render.Map)
	connector := mapValue(mapValue(mapValue(oidc, "giantswarm").(render.Map), "connectors").(render.Map), a2aFixtureConnector).(render.Map)
	configuration := mapValue(connector, "config").(render.Map)
	require.Nil(t, mapValue(configuration, "insecureSkipEmailVerified"))
	require.Nil(t, mapValue(configuration, "claimMapping"))
}

func TestA2AApplicationNameRefusals(t *testing.T) {
	application := func(id, name string) map[string]any {
		return map[string]any{"id": id, fieldName: name, "secretRef": map[string]any{fieldName: id + "-client", fieldKey: "secret"}}
	}
	for _, testCase := range []struct {
		name         string
		applications []any
	}{
		{"blank name", []any{application(a2aFixtureApplication, " ")}},
		{"email name", []any{application(a2aFixtureApplication, "admin@example.com")}},
		{"duplicate name", []any{application(a2aFixtureApplication, "Application"), application("second", "Application")}},
		{"reserved name", []any{application(a2aFixtureApplication, "system:masters")}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			input, _ := a2aEntryInput(t)
			installation := input["installation"].(map[string]any)
			choice := a2aChoice(input)
			issuer := choice["issuers"].([]any)[0].(map[string]any)
			issuer["issuer"] = "https://dex." + installation[a2aFieldBaseDomain].(string)
			issuer["audience"] = "klaus-gateway-app"
			issuer["allowedClients"] = []any{a2aFixtureApplication, "second"}
			choice["applications"] = testCase.applications
			_, err := Parse(input)
			require.ErrorContains(t, err, "unique names without @")
		})
	}
}

func TestA2AEntryRefusals(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"implicit RBAC", func(input map[string]any) { delete(input, "tenants") }, "explicit RBAC"},
		{"email usernames", func(input map[string]any) {
			input["installation"].(map[string]any)["kubernetesUsernameClaim"] = a2aEmailUsernames
		}, "or trustAssertedEmail on the issuer"},
		{"unknown usernames", func(input map[string]any) {
			delete(input["installation"].(map[string]any), "kubernetesUsernameClaim")
		}, "or trustAssertedEmail on the issuer"},
		{"trusted email still distinct from staff connectors", func(input map[string]any) {
			input["installation"].(map[string]any)["kubernetesUsernameClaim"] = a2aEmailUsernames
			a2aChoice(input)["issuers"].([]any)[0].(map[string]any)["trustAssertedEmail"] = true
			a2aChoice(input)["staffConnectors"] = []any{a2aFixtureConnector}
		}, "distinct from staffConnectors"},
		{"broad RBAC", func(input map[string]any) {
			input["musterMcpServerViewers"] = []any{map[string]any{fieldKind: subjectGroup, fieldName: groupAuthenticated}}
		}, "broad system groups"},
		{"staff connector", func(input map[string]any) { a2aChoice(input)["staffConnectors"] = []any{a2aFixtureConnector} }, "distinct from staffConnectors"},
		{"duplicate issuer", func(input map[string]any) {
			issuers := a2aChoice(input)["issuers"].([]any)
			a2aChoice(input)["issuers"] = append(issuers, issuers[0])
		}, "unique names"},
		{"insecure issuer", func(input map[string]any) {
			a2aChoice(input)["issuers"].([]any)[0].(map[string]any)["issuer"] = "http://identity.example.com"
		}, "klausGateway"},
		{"missing exchange reference", func(input map[string]any) { delete(a2aChoice(input), "exchangeSecretRef") }, "exchangeSecretRef"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			input, _ := a2aEntryInput(t)
			testCase.mutate(input)
			_, err := Parse(input)
			require.ErrorContains(t, err, testCase.want)
		})
	}
}

func TestA2AEntryPrivateInstallationAllowsDexJWKS(t *testing.T) {
	for _, private := range []bool{false, true} {
		input, _ := a2aEntryInput(t)
		input["installation"].(map[string]any)["private"] = private
		parsed, err := Parse(input)
		require.NoError(t, err)
		token, _ := mapValue(parsed.withA2AServerToken(parsed.klausGatewayValues()), "a2aServer").(render.Map)
		if !private {
			require.Nil(t, token)
			continue
		}
		require.Equal(t, []string{parsed.host("dex")}, mapValue(mapValue(token, "token").(render.Map), "allowPrivateIpJwksHosts"))
	}
}

func TestA2AEntryTrustAssertedEmail(t *testing.T) {
	input, _ := a2aEntryInput(t)
	input["installation"].(map[string]any)["kubernetesUsernameClaim"] = a2aEmailUsernames
	a2aChoice(input)["issuers"].([]any)[0].(map[string]any)["trustAssertedEmail"] = true
	parsed, err := Parse(input)
	require.NoError(t, err)
	issuers := mapValue(parsed.a2aRoute(), "issuers").([]render.Map)
	require.Len(t, issuers, 1)
	require.Equal(t, true, mapValue(issuers[0], "trustAssertedEmail"))
}

func TestA2AEntryRouteOmitsUntrustedEmail(t *testing.T) {
	input, _ := a2aEntryInput(t)
	parsed, err := Parse(input)
	require.NoError(t, err)
	issuers := mapValue(parsed.a2aRoute(), "issuers").([]render.Map)
	require.Nil(t, mapValue(issuers[0], "trustAssertedEmail"))
}

func TestA2AEntryKeepsHubExchangeConnector(t *testing.T) {
	input, _ := a2aEntryInput(t)
	parsed, err := Parse(input)
	require.NoError(t, err)
	connector := parsed.HubExchangeConnectors[portalCaseOwn]
	require.NotEmpty(t, connector)
	require.NotContains(t, a2aChoice(input)["staffConnectors"], connector)
	clients := mapValue(mapValue(parsed.dexPatch(), "oidc").(render.Map), "extraStaticClients").(render.Map)
	hubClient := mapValue(clients, parsed.targetClient(portalCaseOwn)).(render.Map)
	require.Equal(t, []string{connector}, mapValue(hubClient, "allowedConnectors"))
}

func TestA2AEntryRefusesHubWithoutConnector(t *testing.T) {
	input, _ := a2aEntryInput(t)
	delete(input["installation"].(map[string]any)["federation"].(map[string]any), "connectors")
	_, err := Parse(input)
	require.ErrorContains(t, err, "installation.federation.connectors to name every hub")
}

func TestA2AEntryViewersInheritUsers(t *testing.T) {
	input, _ := a2aEntryInput(t)
	input["tenants"].(map[string]any)["platform"].(map[string]any)["users"] = []any{map[string]any{fieldKind: subjectGroup, fieldName: "staff:agents"}}
	delete(input, "musterMcpServerViewers")
	parsed, err := Parse(input)
	require.NoError(t, err)
	require.Nil(t, parsed.PlatformTenant.Viewers)
	require.Nil(t, mapValue(parsed.configmapPatch(), "musterMcpServerViewers"))
}

func TestA2AEntryRefusesBroadUsersWithoutViewers(t *testing.T) {
	input, _ := a2aEntryInput(t)
	delete(input, "musterMcpServerViewers")
	input["tenants"].(map[string]any)["platform"].(map[string]any)["users"] = []any{map[string]any{fieldKind: subjectGroup, fieldName: groupAuthenticated}}
	_, err := Parse(input)
	require.ErrorContains(t, err, "broad system groups at tenants.platform.users")
}

// TestA2AEntryKeepsCredentialAPIGrants renders credential-api's Dex client
// with its own grants beside the A2A entry: only the extra clients without
// grants of their own take the staff grants.
func TestA2AEntryKeepsCredentialAPIGrants(t *testing.T) {
	input, _ := a2aEntryInput(t)
	input["installation"].(map[string]any)["collectionsStage"] = stageTesting
	input["credentialApi"] = map[string]any{keyEnabled: true}
	parsed, err := Parse(input)
	require.NoError(t, err)
	clients := mapValue(mapValue(parsed.dexPatch(), "oidc").(render.Map), "extraStaticClients").(render.Map)
	credentialAPI := mapValue(clients, componentCredentialAPI).(render.Map)
	require.Equal(t, []string{a2aAuthorizationCodeGrant, "refresh_token"}, mapValue(credentialAPI, "grantTypes"))
	require.Equal(t, []string{a2aFixtureStaff}, mapValue(credentialAPI, "allowedConnectors"))
	kagent := mapValue(clients, componentKagent).(render.Map)
	require.Equal(t, a2aStaffGrants(), mapValue(kagent, "grantTypes"))
}
