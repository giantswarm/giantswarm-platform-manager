package mcpservers

import (
	"slices"
	"strings"
	"testing"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const mcpPrometheus = "mcp-prometheus"

func server(t *testing.T, name string) Server {
	t.Helper()
	i := slices.IndexFunc(Servers, func(s Server) bool { return s.Name == name })
	if i < 0 {
		t.Fatalf("no server %s", name)
	}
	return Servers[i]
}

// Every server reads its Valkey password from the valkey-auth Secret alone:
// the OAuth credentials Secret carries no copy of it, nor the generated
// value, so a Valkey password drawn anew rewrites that Secret only through
// the revision both share. mcp-prometheus's chart once loaded the copy with
// envFrom, overridden by its VALKEY_PASSWORD env entry: the key is retired,
// so a Secret on record that still holds it keeps it until its next rotation.
func TestOAuthSecretCarriesNoValkeyPassword(t *testing.T) {
	const inst = "x"
	for _, s := range Servers {
		var result render.Result
		s.Extras(&result, "repo", "extras/"+s.Name, Options{Installation: inst})
		files := result.Files["repo"]
		oauth, valkey := files["extras/"+s.Name+"/oauth-credentials.enc.yaml"], files["extras/"+s.Name+"/valkey-credentials.enc.yaml"]
		if strings.Contains(string(oauth.Content), "VALKEY_PASSWORD") || strings.Contains(string(oauth.Content), "valkey-password") {
			t.Errorf("%s: the OAuth Secret carries the Valkey password:\n%s", s.Name, oauth.Content)
		}
		password := inst + "-" + s.Name + "-valkey-password"
		if slices.ContainsFunc(oauth.Generated, func(g render.Generated) bool { return g.Name == password }) {
			t.Errorf("%s: the OAuth Secret holds %s", s.Name, password)
		}
		if !slices.ContainsFunc(valkey.Generated, func(g render.Generated) bool { return g.Name == password }) {
			t.Errorf("%s: the valkey-auth Secret does not hold %s", s.Name, password)
		}
		if got := result.Revisions[password]; got != inst+"-"+s.Name+"-credentials-revision" {
			t.Errorf("%s: %s rolls with revision %q", s.Name, password, got)
		}
		var want []string
		if s.Name == mcpPrometheus {
			want = []string{"stringData.VALKEY_PASSWORD"}
		}
		if !slices.Equal(oauth.Retired, want) {
			t.Errorf("%s: the OAuth Secret retires %v, want %v", s.Name, oauth.Retired, want)
		}
	}
}

// Each server's own Valkey ACL user reads its password from the valkey-auth
// key named after the server: a value of its own, apart from the default
// user's, that rolls with the server's credentials revision.
func TestValkeyAuthSecretHoldsServerUserPassword(t *testing.T) {
	const inst = "x"
	for _, s := range Servers {
		var result render.Result
		s.Extras(&result, "repo", "extras/"+s.Name, Options{Installation: inst})
		valkey := result.Files["repo"]["extras/"+s.Name+"/valkey-credentials.enc.yaml"]
		password := inst + "-" + s.Name + "-valkey-user-password"
		if !strings.Contains(string(valkey.Content), "\n  "+s.Name+": "+render.Placeholder(password)+"\n") {
			t.Errorf("%s: the valkey-auth Secret has no key %s holding %s:\n%s", s.Name, s.Name, password, valkey.Content)
		}
		if got := result.Revisions[password]; got != inst+"-"+s.Name+"-credentials-revision" {
			t.Errorf("%s: %s rolls with revision %q", s.Name, password, got)
		}
	}
}

// The revision reaches each server's pod template through the chart values
// its chart takes: the OAuth Secret's mark, and the valkey-auth Secret's
// where the chart has one. mcp-prometheus's chart has none, so a rotation
// of the Valkey password rolls it through the revision the OAuth Secret's
// mark carries.
func TestChecksumValues(t *testing.T) {
	for name, want := range map[string][]string{
		"mcp-kubernetes": {"mcpKubernetes.oauth.existingSecretChecksum", "mcpKubernetes.oauth.storage.valkey.existingSecretChecksum"},
		mcpPrometheus:    {"podAnnotations.checksum/oauth-secret"},
		"mcp-capi":       {"oauth.existingSecretChecksum", "oauth.storage.valkey.existingSecretChecksum"},
	} {
		if got := server(t, name).ChecksumValues(); !slices.Equal(got, want) {
			t.Errorf("%s: checksum values %v, want %v", name, got, want)
		}
	}
}

// On an installation whose Dex is on private addresses, each server gets the
// setting its chart still reads for that: mcp-prometheus and mcp-capi lift the
// guard on their forwarded-token JWKS fetch, and mcp-kubernetes needs none (its
// Dex client reaches private addresses).
func TestPrivateURLsUserValues(t *testing.T) {
	const deprecated = "allowPrivateURLs"
	for name, want := range map[string]struct{ has, hasNot []string }{
		"mcp-kubernetes": {has: []string{"sso:\n      allowPrivateIPs: true"}, hasNot: []string{deprecated}},
		mcpPrometheus:    {has: []string{"allowPrivateIPJWKS: true"}, hasNot: []string{deprecated}},
		"mcp-capi":       {has: []string{"allowPrivateIPJWKS: true"}, hasNot: []string{deprecated}},
	} {
		var result render.Result
		server(t, name).Extras(&result, "repo", "extras/"+name, Options{Installation: "x", PrivateURLs: true})
		values := string(result.Files["repo"]["extras/"+name+"/user-values.yaml"].Content)
		for _, s := range want.has {
			if !strings.Contains(values, s) {
				t.Errorf("%s: user values lack %q:\n%s", name, s, values)
			}
		}
		for _, s := range want.hasNot {
			if strings.Contains(values, s) {
				t.Errorf("%s: user values carry %q:\n%s", name, s, values)
			}
		}
	}
}
