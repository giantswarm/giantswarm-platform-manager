package installations

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/render/agentplatform"
)

func readMapleAPIServer(t *testing.T, values string) (APIServer, error) {
	t.Helper()
	inst := mapleInst
	inst.BaseDomain = "maple.example.io"
	repos := fakeRepos{testMCs: {testManifest: clusterAppManifest("cluster-aws", "10.4.0", values)}}
	return readAPIServer(t.Context(), repos.reader(map[string]int{}), inst)
}

func TestClaimMappingsOnRecord(t *testing.T) {
	const legacy = "global:\n  controlPlane:\n    oidc:\n      issuerUrl: https://dex.maple.example.io\n"
	const structured = "      structuredAuthentication:\n        enabled: true\n"
	const other = "global:\n  controlPlane:\n    oidc:\n      issuerUrl: https://idp.example.io\n      usernameClaim: upn\n"
	const second = "        issuers:\n          - issuerUrl: https://dex.maple.example.io\n"
	mapped := func(claim, prefix, groups, groupsPrefix string) *agentplatform.ClaimMappings {
		return &agentplatform.ClaimMappings{
			Username: agentplatform.PrefixedClaim{Claim: claim, Prefix: prefix},
			Groups:   agentplatform.PrefixedClaim{Claim: groups, Prefix: groupsPrefix},
		}
	}
	cases := []struct {
		name, values string
		want         *agentplatform.ClaimMappings
		err          string
	}{
		{"flags, the fleet's", legacy + "      usernameClaim: email\n      groupsClaim: groups\n", mapped("email", "", "groups", ""), ""},
		{"flags with prefixes", legacy + "      usernameClaim: email\n      usernamePrefix: 'oidc:'\n      groupsClaim: groups\n      groupsPrefix: 'oidc:'\n", mapped("email", "oidc:", "groups", "oidc:"), ""},
		{"flags, sub without a prefix", legacy + "      usernameClaim: sub\n", mapped("sub", "https://dex.maple.example.io#", "", ""), ""},
		{"flags, sub with the prefix turned off", legacy + "      usernameClaim: sub\n      usernamePrefix: '-'\n", mapped("sub", "", "", ""), ""},
		{"structured, sub without a prefix", legacy + "      usernameClaim: sub\n" + structured, mapped("sub", "", "", ""), ""},
		{"structured, Dex as a further issuer", other + structured + second + "            claimMappings:\n              username: {claim: email, prefix: 'dex:'}\n              groups: {claim: roles}\n", mapped("email", "dex:", "roles", ""), ""},
		{"structured, an expression", other + structured + second + "            claimMappings:\n              username: {expression: claims.email}\n", nil, "expression"},
		{"no OIDC issuer", "global:\n  controlPlane: {}\n", nil, ""},
		{"no issuer of the installation's Dex", other, nil, "no issuer https://dex.maple.example.io"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := readMapleAPIServer(t, c.values)
			if c.err != "" {
				require.ErrorContains(t, err, c.err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, c.want, got.ClaimMappings)
			require.Equal(t, c.want == nil, got.ClaimMappingsError != "", got.ClaimMappingsError)
		})
	}
	t.Run("no cluster on record", func(t *testing.T) {
		got, err := readAPIServer(t.Context(), fakeRepos{}.reader(map[string]int{}), mapleInst)
		require.NoError(t, err)
		require.Nil(t, got.ClaimMappings)
		require.Contains(t, got.ClaimMappingsError, "records no OIDC issuer")
	})
}

func TestAuditsSecretValuesOnRecord(t *testing.T) {
	const oidc = "global:\n  controlPlane:\n    oidc:\n      issuerUrl: https://dex.maple.example.io\n      usernameClaim: email\n"
	const policy = "cluster:\n  internal:\n    advancedConfiguration:\n      controlPlane:\n        apiServer:\n          auditPolicy:\n            extraRules:\n              - "
	cases := []struct {
		name, rule string
		want       bool
	}{
		{"secrets with the request", "{level: Request, resources: [{group: '', resources: [secrets]}]}", true},
		{"some users' secrets with the response", "{level: RequestResponse, users: [a], resources: [{group: '', resources: [pods, secrets]}]}", true},
		{"every core resource", "{level: Request, resources: [{group: ''}]}", true},
		{"a wildcard", "{level: Request, resources: [{group: '', resources: ['*']}]}", true},
		{"every request", "{level: Request}", true},
		{"secrets at Metadata", "{level: Metadata, resources: [{group: '', resources: [secrets]}]}", false},
		{"another resource", "{level: RequestResponse, resources: [{group: '', resources: [pods/exec]}]}", false},
		{"another group", "{level: RequestResponse, resources: [{group: apps}]}", false},
		{"URLs", "{level: Request, nonResourceURLs: [/metrics]}", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := readMapleAPIServer(t, oidc+policy+c.rule+"\n")
			require.NoError(t, err)
			require.Equal(t, c.want, got.AuditsSecretValues)
		})
	}
}

// TestAPIServerFactsReachTheInput hands both facts to a definition as its
// schema names them, and leaves them out where the record does not say.
func TestAPIServerFactsReachTheInput(t *testing.T) {
	mappings := agentplatform.ClaimMappings{Username: agentplatform.PrefixedClaim{Claim: "sub"}}
	in := (&Record{APIServerClaimMappings: &mappings, AuditsSecretValues: true}).Input()
	require.Equal(t, mappings.Input(), in["apiServerClaimMappings"])
	require.Equal(t, true, in["auditsSecretValues"])
	in = (&Record{APIServerClaimMappingsError: "no issuer"}).Input()
	require.Equal(t, "no issuer", in["apiServerClaimMappingsError"])
	in = (&Record{}).Input()
	require.NotContains(t, in, "apiServerClaimMappings")
	require.NotContains(t, in, "apiServerClaimMappingsError")
	require.NotContains(t, in, "auditsSecretValues")
}
