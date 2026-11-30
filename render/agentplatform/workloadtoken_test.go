package agentplatform

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const (
	// testPortalWorkloadTokenChart is the portal chart the tests take as the
	// first that projects the token.
	testPortalWorkloadTokenChart = "3.53.0"
	keyPortalWorkloadToken       = "portalWorkloadToken"
	// wantDecider is the binding the configmap patch carries.
	wantDecider = "\n    approvalDecider:\n      subjects:\n        - kind: ServiceAccount\n          name: backstage\n          namespace: backstage\n"
	// wantToken is the Component's values turning the projection on.
	wantToken = "\n      musterWorkloadToken:\n        enabled: true\n"
)

// withPortalWorkloadTokenReleases takes the meta chart, muster and portal
// chart releases as cut for the test. Not parallel, like
// withGovernanceReleases.
func withPortalWorkloadTokenReleases(t *testing.T) {
	t.Helper()
	withGovernanceReleases(t)
	chart := PortalWorkloadTokenChart
	PortalWorkloadTokenChart = testPortalWorkloadTokenChart
	t.Cleanup(func() { PortalWorkloadTokenChart = chart })
}

// workloadTokenInput is the organizations-portal installation, whose portal
// runs on it, with the input on and the portal's chart line set.
func workloadTokenInput(t *testing.T, line string) (map[string]any, map[string]string) {
	t.Helper()
	input, secrets := loadInput(t, shapeOrganizationsPortal)
	input[keyPortalWorkloadToken] = map[string]any{keyEnabled: true}
	installation := input["installation"].(map[string]any)
	portals := installation["portals"].([]any)
	portals[0].(map[string]any)["chartLine"] = line
	return input, secrets
}

// componentValues is the Component's values file of a result.
func componentValues(t *testing.T, result *render.Result) string {
	t.Helper()
	for name, content := range result.Tree() {
		if strings.HasSuffix(filepath.ToSlash(name), "/extras/backstage/agent-platform/values.yaml") {
			return string(content)
		}
	}
	t.Fatal("no Component values rendered")
	return ""
}

// On, with the releases cut and a portal on the installation whose chart
// line admits the projecting chart, the configmap patch binds the portal's
// ServiceAccount to muster-approval-decider and the Component's values have
// the portal's chart project the token; the binding reads back as the input
// (a reconcile keeps both). Off, neither renders.
func TestPortalWorkloadTokenRenders(t *testing.T) {
	withPortalWorkloadTokenReleases(t)
	input, secrets := workloadTokenInput(t, ">=3.0.0 <4.0.0")
	result, err := Render(input, secrets, render.ModeCommit)
	if err != nil {
		t.Fatal(err)
	}
	if patch := platformPatch(t, result); !strings.Contains(patch, wantDecider) {
		t.Fatalf("the patch binds no portal ServiceAccount:\n%s", patch)
	}
	if values := componentValues(t, result); !strings.Contains(values, wantToken) || !strings.Contains(values, "extraAppConfig") {
		t.Fatalf("the Component's values project no token beside the fragment:\n%s", values)
	}

	off, secrets := loadInput(t, shapeOrganizationsPortal)
	result, err = Render(off, secrets, render.ModeCommit)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(platformPatch(t, result), "approvalDecider") || strings.Contains(componentValues(t, result), "musterWorkloadToken") {
		t.Fatal("off, the patch or the Component's values carry the portal's workload identity")
	}
}

// While the releases are unset (the shipped state) the input is refused:
// fail closed, an earlier muster or portal chart refuses the keys.
func TestPortalWorkloadTokenIsRefusedUntilItsReleasesExist(t *testing.T) {
	input, secrets := workloadTokenInput(t, ">=3.0.0 <4.0.0")
	if _, err := Render(input, secrets, render.ModeCommit); !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), "portalWorkloadToken.enabled needs the meta chart and muster releases") {
		t.Fatalf("got %v, want ErrInput naming the input and the missing release", err)
	}

	withGovernanceReleases(t)
	if _, err := Render(input, secrets, render.ModeCommit); !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), "the release that projects the token (not released yet)") {
		t.Fatalf("got %v, want ErrInput naming the missing portal chart release", err)
	}
}

// Where the input cannot hold, it is refused naming it: no portal on the
// installation, a portal chart line below the projecting chart, a hold of
// muster or the meta chart below the releases with the Role.
func TestPortalWorkloadTokenRefusals(t *testing.T) {
	withPortalWorkloadTokenReleases(t)
	for _, c := range []struct {
		name  string
		input func() (map[string]any, map[string]string)
		names string
	}{
		{"a portal on another installation", func() (map[string]any, map[string]string) {
			input, secrets := loadInput(t, shapePlatformTenantRetired)
			input[keyPortalWorkloadToken] = map[string]any{keyEnabled: true}
			return input, secrets
		}, "no portal runs on garnet"},
		{"a portal chart line below the projecting chart", func() (map[string]any, map[string]string) {
			return workloadTokenInput(t, ">=2.1.0 <3.0.0")
		}, "needs the portal chart 3.53.0 or later"},
		{"a muster hold below the release", func() (map[string]any, map[string]string) {
			input, secrets := workloadTokenInput(t, ">=3.0.0 <4.0.0")
			input["versions"] = map[string]any{"components": map[string]any{componentMuster: ">=5.60.0 <5.61.0"}}
			return input, secrets
		}, "holds muster at"},
		{"a meta chart hold below the release", func() (map[string]any, map[string]string) {
			input, secrets := workloadTokenInput(t, ">=3.0.0 <4.0.0")
			input["versions"] = map[string]any{"chart": "4.180.0"}
			return input, secrets
		}, "needs the meta chart " + testGovernanceChart + " or later"},
	} {
		t.Run(c.name, func(t *testing.T) {
			input, secrets := c.input()
			_, err := Render(input, secrets, render.ModeCommit)
			if !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), inputPortalWorkloadToken) || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("got %v, want ErrInput naming the input and %q", err, c.names)
			}
		})
	}
}
