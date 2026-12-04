package agentplatform

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The releases the tests take as cut, stable and as release candidates.
const (
	testInlineApprovalChart      = "4.190.0"
	testInlineApprovalMuster     = "5.74.0"
	testPortalWorkloadTokenChart = "3.53.0"
	keyInlineApproval            = "inlineApproval"
	keyPortals                   = "portals"
	keyChartLine                 = "chartLine"
	portalLine3                  = ">=3.0.0 <4.0.0"
	ownClient                    = "dev-portal"
	keyBackstage                 = "backstage"
)

// withInlineApprovalReleases takes the three releases as cut for the test,
// the meta chart's release the floor of every installation (no candidate).
// Not parallel, like withGovernanceReleases.
func withInlineApprovalReleases(t *testing.T, chart, muster, portal string) {
	t.Helper()
	c, cc, m, p := InlineApprovalChart, InlineApprovalChartCandidate, InlineApprovalMuster, PortalWorkloadTokenChart
	InlineApprovalChart, InlineApprovalChartCandidate, InlineApprovalMuster, PortalWorkloadTokenChart = chart, "", muster, portal
	t.Cleanup(func() {
		InlineApprovalChart, InlineApprovalChartCandidate, InlineApprovalMuster, PortalWorkloadTokenChart = c, cc, m, p
	})
}

// withStableReleases takes the three releases as cut as stable releases.
func withStableReleases(t *testing.T) {
	t.Helper()
	withInlineApprovalReleases(t, testInlineApprovalChart, testInlineApprovalMuster, testPortalWorkloadTokenChart)
}

// ownPortalRecord is the record's portal of the installation itself.
func ownPortalRecord(input map[string]any) map[string]any {
	return input["installation"].(map[string]any)[keyPortals].([]any)[0].(map[string]any)
}

// inlineApprovalInput is the organizations-portal installation, whose portal
// runs on it, with the input on and the portal on the given chart line.
func inlineApprovalInput(t *testing.T, line string) (map[string]any, map[string]string) {
	t.Helper()
	input, secrets := loadInput(t, shapeOrganizationsPortal)
	input[keyInlineApproval] = map[string]any{keyEnabled: true}
	ownPortalRecord(input)[keyChartLine] = line
	return input, secrets
}

// componentValues is the Component's values of a result, decoded.
func componentValues(t *testing.T, result *render.Result) map[string]any {
	t.Helper()
	for name, content := range result.Tree() {
		if strings.HasSuffix(filepath.ToSlash(name), "/extras/backstage/agent-platform/values.yaml") {
			var cm struct {
				Data struct {
					Values string `yaml:"values"`
				} `yaml:"data"`
			}
			var values map[string]any
			if err := yaml.Unmarshal(content, &cm); err != nil {
				t.Fatal(err)
			}
			if err := yaml.Unmarshal([]byte(cm.Data.Values), &values); err != nil {
				t.Fatal(err)
			}
			return values
		}
	}
	t.Fatal("no Component values rendered")
	return nil
}

// decodeYAML is a rendered YAML file, decoded.
func decodeYAML(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// at is the value at a dotted path of a decoded document, nil when absent.
func at(m map[string]any, path string) any {
	var cur any = m
	for _, k := range strings.Split(path, ".") {
		next, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = next[k]
	}
	return cur
}

// On, with the releases cut and a portal on the installation whose chart
// line resolves the projecting chart, the patch names the portal's client as
// its own and muster's one trusted client and binds the portal's
// ServiceAccount alone, and the Component's values project the token. The
// ServiceAccount follows the record. Off, none of it renders.
func TestInlineApprovalRenders(t *testing.T) {
	withStableReleases(t)
	for _, c := range []struct {
		name, serviceAccount, want string
	}{
		{"the chart's default ServiceAccount", "", render.PortalServiceAccount},
		{"the ServiceAccount the portal's values name", ownClient, ownClient},
	} {
		t.Run(c.name, func(t *testing.T) {
			input, secrets := inlineApprovalInput(t, portalLine3)
			if c.serviceAccount != "" {
				ownPortalRecord(input)["serviceAccount"] = c.serviceAccount
			}
			result, err := Render(input, secrets, render.ModeCommit)
			if err != nil {
				t.Fatal(err)
			}
			patch := decodeYAML(t, platformPatch(t, result))
			wantSubjects := []any{map[string]any{"kind": "ServiceAccount", fieldName: c.want, credentialNamespaceVariable: backstageNamespace}}
			if got := at(patch, "muster.rbac.approvalDecider.subjects"); !reflect.DeepEqual(got, wantSubjects) {
				t.Errorf("subjects %v, want %v", got, wantSubjects)
			}
			if got := at(patch, "muster.muster.approval.trustedClients"); !reflect.DeepEqual(got, []any{render.PortalDexClientID}) {
				t.Errorf("trustedClients %v, want the portal's client alone", got)
			}
			if got := at(patch, "backstage.oidcClientId"); got != render.PortalDexClientID {
				t.Errorf("backstage.oidcClientId %v, want the portal's client", got)
			}
			values := componentValues(t, result)
			if got := at(values, "backstage.musterWorkloadToken"); !reflect.DeepEqual(got, map[string]any{keyEnabled: true}) {
				t.Errorf("backstage.musterWorkloadToken %v, want it enabled", got)
			}
			if at(values, "backstage.extraAppConfig") == nil {
				t.Error("the fragment's mount is gone beside the token")
			}
		})
	}

	off, secrets := loadInput(t, shapeOrganizationsPortal)
	result, err := Render(off, secrets, render.ModeCommit)
	if err != nil {
		t.Fatal(err)
	}
	patch := decodeYAML(t, platformPatch(t, result))
	for _, key := range []string{"muster.rbac.approvalDecider", "muster.muster.approval", keyBackstage} {
		if at(patch, key) != nil {
			t.Errorf("off, the patch carries %s", key)
		}
	}
	if at(componentValues(t, result), "backstage.musterWorkloadToken") != nil {
		t.Error("off, the Component's values project a token")
	}
}

// While a release is unset (the shipped state) the input is refused: fail
// closed, an earlier chart refuses or ignores the keys.
func TestInlineApprovalIsRefusedUntilItsReleasesExist(t *testing.T) {
	for _, set := range [][3]string{{"", "", ""}, {testInlineApprovalChart, testInlineApprovalMuster, ""}, {testInlineApprovalChart, "", testPortalWorkloadTokenChart}, {"", testInlineApprovalMuster, testPortalWorkloadTokenChart}} {
		withInlineApprovalReleases(t, set[0], set[1], set[2])
		input, secrets := inlineApprovalInput(t, portalLine3)
		if _, err := Render(input, secrets, render.ModeCommit); !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), "not all are released yet") {
			t.Fatalf("%v: got %v, want ErrInput naming the missing release", set, err)
		}
	}
}

// Where the installation does not resolve what the input needs, it is
// refused naming the input: a portal on another installation (which falls
// back to muster's page), a portal signing in through a client of its own,
// a portal chart line below the projecting chart, holds of the meta chart
// or muster below the releases, the 3 chart line, and release candidates on
// a stable-only installation or chart line.
func TestInlineApprovalRefusals(t *testing.T) {
	for _, c := range []struct {
		name     string
		releases [3]string
		input    func() (map[string]any, map[string]string)
		names    string
	}{
		{"a portal on another installation", [3]string{}, func() (map[string]any, map[string]string) {
			input, secrets := loadInput(t, shapePlatformTenantRetired)
			input[keyInlineApproval] = map[string]any{keyEnabled: true}
			return input, secrets
		}, "needs a portal running on garnet itself"},
		{"a portal client of its own", [3]string{}, func() (map[string]any, map[string]string) {
			input, secrets := inlineApprovalInput(t, portalLine3)
			ownPortalRecord(input)["clientId"] = ownClient
			return input, secrets
		}, `signs in through "dev-portal"`},
		{"a portal chart line below the projecting chart", [3]string{}, func() (map[string]any, map[string]string) {
			return inlineApprovalInput(t, ">=2.1.0 <3.0.0")
		}, "needs the portal chart 3.53.0 or later"},
		{"a portal candidate on a stable chart line", [3]string{testInlineApprovalChart, testInlineApprovalMuster, "3.53.0-rc.1"}, func() (map[string]any, map[string]string) {
			return inlineApprovalInput(t, portalLine3)
		}, "needs the portal chart 3.53.0-rc.1 or later"},
		{"a muster hold below the release", [3]string{}, func() (map[string]any, map[string]string) {
			input, secrets := inlineApprovalInput(t, portalLine3)
			input["versions"] = map[string]any{"components": map[string]any{componentMuster: ">=5.60.0 <5.61.0"}}
			return input, secrets
		}, "resolves muster from the hold >=5.60.0 <5.61.0"},
		{"a meta chart hold below the release", [3]string{}, func() (map[string]any, map[string]string) {
			input, secrets := inlineApprovalInput(t, portalLine3)
			input["versions"] = map[string]any{"chart": "4.180.0"}
			return input, secrets
		}, "resolves the meta chart from the hold 4.180.0"},
		{"the 3 chart line", [3]string{}, func() (map[string]any, map[string]string) {
			input, secrets := loadInput(t, shapePublicCustomer)
			input[keyInlineApproval] = map[string]any{keyEnabled: true}
			return input, secrets
		}, "is the 4 chart line's"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.releases == ([3]string{}) {
				withStableReleases(t)
			} else {
				withInlineApprovalReleases(t, c.releases[0], c.releases[1], c.releases[2])
			}
			input, secrets := c.input()
			_, err := Render(input, secrets, render.ModeCommit)
			if !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), inputInlineApproval) || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("got %v, want ErrInput naming the input and %q", err, c.names)
			}
			if c.name == "a portal on another installation" && !strings.Contains(err.Error(), "opens muster's approval page instead") {
				t.Fatalf("got %v, want it to name the fallback", err)
			}
		})
	}
}

// Release candidates as gates: an installation that follows them takes the
// input, a stable-only one is refused for the meta chart and for muster with
// or without a hold, so a manager whose gates are candidates never writes
// keys a stable-only installation's charts refuse.
func TestInlineApprovalCandidates(t *testing.T) {
	withStableReleases(t)
	input, _ := inlineApprovalInput(t, portalLine3)
	in, err := Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	withInlineApprovalReleases(t, "4.190.0-rc.2", testInlineApprovalMuster, testPortalWorkloadTokenChart)
	in.ReleaseCandidates = false
	if err := in.checkInlineApproval(); err == nil || !strings.Contains(err.Error(), "a release candidate this installation, which follows stable releases only, does not resolve") {
		t.Fatalf("stable-only, a candidate meta chart: got %v", err)
	}
	in.ReleaseCandidates = true
	if err := in.checkInlineApproval(); err != nil {
		t.Fatalf("following candidates, a candidate meta chart: %v", err)
	}

	withInlineApprovalReleases(t, testInlineApprovalChart, "5.74.0-rc.3", testPortalWorkloadTokenChart)
	in.ReleaseCandidates = false
	if err := in.checkInlineApproval(); err == nil || !strings.Contains(err.Error(), "needs muster 5.74.0-rc.3 or later, a release candidate") {
		t.Fatalf("stable-only, a candidate muster without a hold: got %v", err)
	}
	in.ReleaseCandidates = true
	if err := in.checkInlineApproval(); err != nil {
		t.Fatalf("following candidates, a candidate muster: %v", err)
	}

	withInlineApprovalReleases(t, testInlineApprovalChart, testInlineApprovalMuster, "3.53.0-rc.1")
	in.Installation.Portals[0].ChartLine = ">=3.0.0-0"
	if err := in.checkInlineApproval(); err != nil {
		t.Fatalf("a portal line following candidates, a candidate portal chart: %v", err)
	}
}
