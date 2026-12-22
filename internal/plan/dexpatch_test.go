package plan

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The two definitions' rendered dex patches, from their golden filesets: the
// customer-portal definition's carries the portal's client alone, the
// agent-platform definition's the platform's built-in clients and its extra
// static clients with the portal's among them.
var renderedDexPatches = map[string]string{
	"customer-portal": filepath.Join("..", "..", "render", "customerportal", "testdata", "customer-portal", "golden",
		"giantswarm", "acme-configs", "installations", "maple", "apps", "dex-app", "configmap-values.yaml.patch"),
	"agent-platform": filepath.Join("..", "..", "render", "agentplatform", "testdata", "public-customer", "golden",
		"giantswarm", "oakridge-configs", "installations", "kestrel", "apps", "dex-app", "configmap-values.yaml.patch"),
}

// grafanaClient is the extra static client no definition declares.
const grafanaClient = "grafana"

// keyIngress is the installation's own ingress tuning at the patch's top level.
const keyIngress = "ingress"

// currentDexPatch is an installation's patch as its owners left it: the
// installation's ingress tuning and login connectors, a built-in client and
// an extra static client no definition declares, and the two definitions'
// own clients with stale inline secrets.
const currentDexPatch = `ingress:
  largeHeaderBuffers: true
  annotations:
    nginx.ingress.kubernetes.io/server-snippet: |
      large_client_header_buffers 4 32k;
oidc:
  customer:
    enabled: true
    connectorType: microsoft
    # the organisation's directory
    connectorName: Example Directory
    connectors:
      - id: customer-simple-oidc
        connectorType: oidc
        connectorConfig: |
          issuer: https://dex.other.example.test
          insecureEnableGroups: true
  staticClients:
    muster:
      clientID: stale-muster-id
      clientSecret: stale-muster-secret
    argocd:
      clientSecretRef:
        name: dex-client-argocd
        key: secret
  extraStaticClients:
    - id: backstage
      name: Dev Portal
      secret: stale-inline-secret
      redirectURIs:
        - https://old.portal.example.test/api/auth/oidc-maple/handler/frame
    - id: grafana
      name: Grafana
      secretRef:
        name: dex-client-grafana
        key: secret
      redirectURIs:
        - https://grafana.example.test/login/generic_oauth
`

func TestKeepDexPatchKeepsOtherOwnersPartsUnderEitherDefinition(t *testing.T) {
	for definition, path := range renderedDexPatches {
		t.Run(definition, func(t *testing.T) {
			rendered, err := os.ReadFile(path) // #nosec G304 -- a golden fixture of this repository
			if err != nil {
				t.Fatal(err)
			}
			got, kept, err := keepDexPatch(rendered, []byte(currentDexPatch))
			if err != nil {
				t.Fatal(err)
			}
			// The platform's patch registers the fleet hub's connector under
			// oidc.giantswarm.connectors: oidc.customer, the installation's
			// login connector among it, stays whole beside it.
			want := []Kept{{List: "", Entry: keyIngress}, {List: keyOIDC, Entry: keyCustomer}, {List: listStaticClients, Entry: "argocd"}, {List: listExtraClients, Entry: grafanaClient}}
			if definition == "customer-portal" {
				// The portal's definition renders no built-in client at all:
				// the whole staticClients mapping is another owner's and
				// stays as one key, the platform's stale client included.
				want = []Kept{{List: "", Entry: keyIngress}, {List: keyOIDC, Entry: keyCustomer}, {List: keyOIDC, Entry: keyStaticClients}, {List: listExtraClients, Entry: grafanaClient}}
			}
			if len(kept) != len(want) {
				t.Fatalf("kept %v, want %v", kept, want)
			}
			for i := range want {
				if kept[i] != want[i] {
					t.Errorf("kept[%d] = %v, want %v", i, kept[i], want[i])
				}
			}
			s := string(got)
			for _, frag := range []string{
				renderedHeader,
				"large_client_header_buffers 4 32k;",
				"# the organisation's directory",
				"connectorName: Example Directory",
				"issuer: https://dex.other.example.test",
				"name: dex-client-argocd",
				"\n    grafana:\n      name: Grafana\n",
				"https://grafana.example.test/login/generic_oauth",
				"name: dex-client-backstage",
			} {
				if !strings.Contains(s, frag) {
					t.Errorf("merged patch lacks %q:\n%s", frag, s)
				}
			}
			if strings.Contains(s, "stale-inline-secret") || strings.Contains(s, "old.portal.example.test") {
				t.Errorf("the definition's own client carries the current entry's stale values:\n%s", s)
			}
			if definition == "agent-platform" && strings.Contains(s, "stale-muster") {
				t.Errorf("the platform's built-in client carries the current entry's stale values:\n%s", s)
			}
			if strings.Count(s, "backstage:\n") != 1 || strings.Contains(s, "id: grafana") {
				t.Errorf("the portal's client appears %d times, or the kept client keeps its list form:\n%s", strings.Count(s, "backstage:\n"), s)
			}
			again, keptAgain, err := keepDexPatch(rendered, got)
			if err != nil {
				t.Fatal(err)
			}
			if string(again) != s || len(keptAgain) != len(kept) {
				t.Errorf("a second keep over the merged patch is not stable:\n%s", again)
			}
		})
	}
}

func TestKeepDexPatchLeavesTheRenderAsItIsWithNothingToKeep(t *testing.T) {
	rendered, err := os.ReadFile(renderedDexPatches["customer-portal"]) // #nosec G304 -- a golden fixture of this repository
	if err != nil {
		t.Fatal(err)
	}
	current := "oidc:\n  extraStaticClients:\n    - id: backstage\n      secret: stale-inline-secret\n"
	got, kept, err := keepDexPatch(rendered, []byte(current))
	if err != nil {
		t.Fatal(err)
	}
	if kept != nil || string(got) != string(rendered) {
		t.Errorf("kept %v; content changed:\n%s", kept, got)
	}
}

func TestKeepDexPatchRefusesACurrentFileThatIsNoMapping(t *testing.T) {
	if _, _, err := keepDexPatch([]byte("oidc: {}\n"), []byte("- a\n")); !errors.Is(err, errNoMapping) {
		t.Errorf("err = %v, want errNoMapping", err)
	}
}

// An empty patch on record — the file an installation has before anyone
// writes into it, or comments alone — takes the definition's part whole:
// nothing is kept, and the file is no refusal.
func TestKeepDexPatchWritesIntoAnEmptyFile(t *testing.T) {
	const rendered = "oidc:\n  staticClients:\n    muster:\n      clientSecretRef:\n        name: dex-client-muster\n"
	for _, current := range []string{"", "\n", "# overrides for dex-app\n"} {
		got, kept, err := keepDexPatch([]byte(rendered), []byte(current))
		if err != nil {
			t.Fatalf("%q: %v", current, err)
		}
		if string(got) != rendered || kept != nil {
			t.Errorf("%q: got %q kept %v, want the render and nothing kept", current, got, kept)
		}
	}
}

// The hubs' connectors a definition renders under oidc.<owner>.connectors
// are its own by id: a rendered one replaces the current entry whole, one of
// another id stays, joining the map from a list on record, and every other
// key of oidc.<owner> — the installation's login connector — stays with its
// comments, after the definition's part.
func TestKeepDexPatchKeepsTheLoginConnectorBesideTheHubsConnectors(t *testing.T) {
	const rendered = "oidc:\n  staticClients:\n    muster:\n      clientSecretRef:\n        name: dex-client-muster\n        key: secret\n" +
		"  customer:\n    connectors:\n      oakridge-simple-oidc:\n        connectorType: oidc\n        connectorName: heron\n        config:\n          issuer: https://dex.heron.oakridge.example\n          insecureEnableGroups: true\n"
	current := strings.Replace(currentDexPatch, "    connectors:\n", "    connectors:\n      - id: oakridge-simple-oidc\n        connectorType: oidc\n        connectorName: stale\n        connectorConfig: |\n          issuer: https://dex.stale.example.test\n", 1)
	got, kept, err := keepDexPatch([]byte(rendered), []byte(current))
	if err != nil {
		t.Fatal(err)
	}
	want := []Kept{{List: "", Entry: keyIngress}, {List: mapCustomer, Entry: "enabled"}, {List: mapCustomer, Entry: "connectorType"}, {List: mapCustomer, Entry: "connectorName"}, {List: listConnectors, Entry: "customer-simple-oidc"}, {List: listStaticClients, Entry: "argocd"}, {List: keyOIDC, Entry: keyExtraStaticClients}}
	assertKept(t, kept, want)
	s := string(got)
	for _, frag := range []string{"# the organisation's directory", "connectorName: Example Directory", "\n      customer-simple-oidc:\n        connectorType: oidc\n", "issuer: https://dex.other.example.test", "issuer: https://dex.heron.oakridge.example", "connectorName: heron", "name: dex-client-argocd", "- id: grafana"} {
		if !strings.Contains(s, frag) {
			t.Errorf("merged patch lacks %q:\n%s", frag, s)
		}
	}
	if strings.Contains(s, "dex.stale.example.test") || strings.Contains(s, "connectorName: stale") || strings.Count(s, "oakridge-simple-oidc") != 1 {
		t.Errorf("the definition's connector carries the current entry's stale values, or appears twice:\n%s", s)
	}
	assertStable(t, rendered, s, kept)
}

// Under oidc.giantswarm the definition's connectors stand beside another
// owner's map entries the same way, and a map on record keeps every entry
// whose id the definition does not render, as it is.
func TestKeepDexPatchKeepsOtherOwnersMapEntries(t *testing.T) {
	const rendered = "oidc:\n  extraStaticClients:\n    federation-plover:\n      name: plover federation login\n" +
		"  giantswarm:\n    connectors:\n      giantswarm-gopher-oidc:\n        connectorType: oidc\n        connectorName: gopher\n"
	const current = "oidc:\n  extraStaticClients:\n    federation-plover:\n      name: stale\n    # hand-registered\n    grafana:\n      name: Grafana\n" +
		"  giantswarm:\n    connectors:\n      giantswarm-gopher-oidc:\n        connectorName: stale\n      giantswarm-graveler-oidc:\n        connectorType: oidc\n"
	got, kept, err := keepDexPatch([]byte(rendered), []byte(current))
	if err != nil {
		t.Fatal(err)
	}
	assertKept(t, kept, []Kept{{List: listExtraClients, Entry: grafanaClient}, {List: listStaffConnectors, Entry: "giantswarm-graveler-oidc"}})
	s := string(got)
	for _, frag := range []string{"# hand-registered\n    grafana:\n      name: Grafana\n", "\n      giantswarm-graveler-oidc:\n        connectorType: oidc\n"} {
		if !strings.Contains(s, frag) {
			t.Errorf("merged patch lacks %q:\n%s", frag, s)
		}
	}
	if strings.Contains(s, "stale") {
		t.Errorf("the definition's entries carry the current entries' stale values:\n%s", s)
	}
	assertStable(t, rendered, s, kept)
}

func assertKept(t *testing.T, kept, want []Kept) {
	t.Helper()
	if len(kept) != len(want) {
		t.Fatalf("kept %v, want %v", kept, want)
	}
	for i := range want {
		if kept[i] != want[i] {
			t.Errorf("kept[%d] = %v, want %v", i, kept[i], want[i])
		}
	}
}

func assertStable(t *testing.T, rendered, merged string, kept []Kept) {
	t.Helper()
	again, keptAgain, err := keepDexPatch([]byte(rendered), []byte(merged))
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != merged || len(keptAgain) != len(kept) {
		t.Errorf("a second keep over the merged patch is not stable:\n%s", again)
	}
}

// A peer the definition owns is the render's alone: on record but not
// rendered it leaves the list, and the authenticator's entry with it where
// nothing else stays; rendered it stays once; another owner's peer beside
// it is kept.
func TestKeepDexPatchOwningDropsOwnedPeersTheRenderLacks(t *testing.T) {
	const (
		owned     = "credential-api"
		foreign   = "hand-kept-peer"
		peersOf   = "oidc:\n  staticClients:\n    dexK8SAuthenticator:\n      trustedPeers:\n"
		musterRef = "oidc:\n  staticClients:\n    muster:\n      clientSecretRef: {name: dex-client-muster, key: secret}\n"
	)
	peers := func(ids ...string) string {
		out := peersOf
		for _, id := range ids {
			out += "        - " + id + "\n"
		}
		return out
	}
	cases := []struct {
		name, rendered, current, want string
		kept                          []Kept
	}{
		{"dropped beside a rendered and a kept peer", peers("backstage"), peers("backstage", owned, foreign), peers("backstage", foreign), []Kept{{List: ListTrustedPeers, Entry: foreign}}},
		{"dropped with the authenticator the render lacks", musterRef, peers(owned), musterRef, nil},
		{"rendered stays once", peers("backstage", owned), peers("backstage", owned), peers("backstage", owned), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, kept, err := keepDexPatchOwning([]byte(c.rendered), []byte(c.current), []string{owned})
			require.NoError(t, err)
			require.Equal(t, c.kept, kept)
			require.Equal(t, c.want, string(got))
		})
	}
	_, kept, err := keepDexPatch([]byte(cases[0].rendered), []byte(cases[0].current))
	require.NoError(t, err)
	require.Equal(t, []Kept{{List: ListTrustedPeers, Entry: owned}, {List: ListTrustedPeers, Entry: foreign}}, kept)
}
