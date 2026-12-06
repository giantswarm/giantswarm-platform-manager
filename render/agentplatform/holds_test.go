package agentplatform

import (
	"errors"
	"strings"
	"testing"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The keys of the version holds and their reasons among the inputs.
const (
	keyVersions   = "versions"
	keyChart      = "chart"
	keyComponents = "components"
	keyReasons    = "reasons"
)

// TestVersionHolds renders the version holds as the inputs carry them: a hold
// read back from the record stays, a typed one moves it, an empty one lifts
// it, and the chart line's range stands.
func TestVersionHolds(t *testing.T) {
	for _, c := range []struct {
		name, chart, agentManager string
		wantChart                 string
	}{
		{"held on record", "4.114.1", "1.9.2", `value: "4.114.1"`},
		{"moved by a typed input", "4.115.0", "1.10.0", `value: "4.115.0"`},
		{"lifted by an empty input", "", "", `value: ">=4.0.0-0 <5.0.0-0"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			input, secrets := loadInput(t, shapeGiantswarmSlackAppPub)
			input[keyVersions] = map[string]any{keyChart: c.chart, keyComponents: map[string]any{componentAgentManager: c.agentManager}}
			in, err := Parse(input)
			if err != nil {
				t.Fatal(err)
			}
			r, err := Render(input, secrets, render.ModeCommit)
			if err != nil {
				t.Fatal(err)
			}
			kustomization := string(r.Files["giantswarm/giantswarm-management-clusters"]["management-clusters/graveler/extras/agent-platform/kustomization.yaml"].Content)
			if !strings.Contains(kustomization, c.wantChart) || strings.Contains(kustomization, holdComment(keyChart, "")) != (c.chart != "") {
				t.Errorf("kustomization without %s or its hold comment:\n%s", c.wantChart, kustomization)
			}
			patch := string(render.MustYAML(in.configmapPatch()))
			held := "  agent-manager:\n    enabled: true\n    # " + holdComment("components.agent-manager", "") + "\n    versionRange: \"" + c.agentManager + "\"\n"
			if c.agentManager != "" && !strings.Contains(patch, held) {
				t.Errorf("configmap patch without the hold after the toggle:\n%s", patch)
			}
			if c.agentManager == "" && strings.Contains(patch, "versionRange") {
				t.Errorf("configmap patch with a hold none was given:\n%s", patch)
			}
		})
	}
}

// TestVersionHoldReasons renders a hold's reason as the comment above it, line
// by line, where the inputs carry one (read back from the record, or typed);
// a hold without one carries the generic comment naming its input, and a
// reason without a hold writes nothing.
func TestVersionHoldReasons(t *testing.T) {
	const chartReason = "Held on the running release until the next line lands\n(acme/platform#12); back to the range in that PR."
	const agentManagerReason = "Held on the running release:\n  the next release renders what the running line does not serve."
	input, secrets := loadInput(t, shapeGiantswarmSlackAppPub)
	input[keyVersions] = map[string]any{
		keyChart:      "4.114.1",
		keyComponents: map[string]any{componentAgentManager: "1.9.2", componentKlausGateway: "4.0.0"},
		keyReasons:    map[string]any{keyChart: chartReason, keyComponents: map[string]any{componentAgentManager: agentManagerReason, componentMuster: "Held, yet no hold is set."}},
	}
	in, err := Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Render(input, secrets, render.ModeCommit)
	if err != nil {
		t.Fatal(err)
	}
	kustomization := string(r.Files["giantswarm/giantswarm-management-clusters"]["management-clusters/graveler/extras/agent-platform/kustomization.yaml"].Content)
	if want := "      # Held on the running release until the next line lands\n      # (acme/platform#12); back to the range in that PR.\n      - op: replace\n        path: /spec/ref/semver\n        value: \"4.114.1\"\n"; !strings.Contains(kustomization, want) || strings.Contains(kustomization, "Held by the input") {
		t.Errorf("kustomization without the chart hold's reason as its comment:\n%s", kustomization)
	}
	patch := string(render.MustYAML(in.configmapPatch()))
	if want := "  agent-manager:\n    enabled: true\n    # Held on the running release:\n    #   the next release renders what the running line does not serve.\n    versionRange: \"1.9.2\"\n"; !strings.Contains(patch, want) {
		t.Errorf("configmap patch without the agent-manager hold's reason as its comment:\n%s", patch)
	}
	if want := "  klaus-gateway:\n    enabled: true\n    # " + holdComment("components.klaus-gateway", "") + "\n    versionRange: \"4.0.0\"\n"; !strings.Contains(patch, want) {
		t.Errorf("configmap patch without the generic comment on the hold without a reason:\n%s", patch)
	}
	if strings.Contains(patch, "yet no hold") {
		t.Errorf("configmap patch with a reason for a hold that is not set:\n%s", patch)
	}
}

// Each meta chart gate holds an installation that follows release candidates
// to the first candidate that carries its feature, and one that follows
// stable releases only to the stable release (the agent-platform tags that
// first carry each). A hold of the meta chart on that candidate takes the
// input where the installation follows release candidates and is refused
// where it does not; a hold on the candidate before it is refused, naming
// the candidate, and not as a candidate the installation does not follow.
// credential-api names no stable floor yet: a stable-only installation is
// refused on the candidate. The governance keeps its stable floor
// (TestGovernanceKeepsItsStableFloor).
func TestMetaChartGatesTakeTheFirstCandidate(t *testing.T) {
	const stableOnly = "which follows stable releases only"
	for _, g := range []struct {
		name, input string
		load        func(t *testing.T) (map[string]any, map[string]string)
		// first is the first candidate that carries the feature, before the
		// candidate before it, stable the refusal of a stable-only
		// installation held on first.
		first, before, stable string
		// written is the patch key the input writes once it is taken.
		written string
	}{
		{"the change-over", inputChangeOver, func(t *testing.T) (map[string]any, map[string]string) { return loadInput(t, shapeChangeOver) },
			"4.191.0-rc.1", "4.190.0-rc.11", "needs the meta chart 4.191.0 or later,", "platformPublicNamespace.changeOver"},
		{"the inline approval", inputInlineApproval, func(t *testing.T) (map[string]any, map[string]string) { return inlineApprovalInput(t, portalLine3) },
			"4.188.0-rc.2", "4.188.0-rc.1", "needs the meta chart 4.188.0 or later,", "muster.muster.approval.trustedClients"},
		{"credential-api", inputCredentialAPI, func(t *testing.T) (map[string]any, map[string]string) { return loadInput(t, shapeCredentialAPI) },
			"4.188.0-rc.7", "4.188.0-rc.6", "needs the meta chart 4.188.0-rc.7 or later, a release candidate this installation, " + stableOnly, "credential-api.installation"},
	} {
		held := func(t *testing.T, version string, followsCandidates bool) (map[string]any, map[string]string) {
			input, secrets := g.load(t)
			installation := input["installation"].(map[string]any)
			delete(installation, "collectionsStage")
			if followsCandidates {
				installation["collectionsStage"] = stageTesting
			}
			input[keyVersions] = map[string]any{keyChart: version}
			return input, secrets
		}
		refusal := func(t *testing.T, input map[string]any, secrets map[string]string) string {
			t.Helper()
			_, err := Render(input, secrets, render.ModeCommit)
			if !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), g.input) {
				t.Fatalf("got %v, want ErrInput naming %s", err, g.input)
			}
			return err.Error()
		}
		t.Run(g.name+", following candidates, held on the first candidate", func(t *testing.T) {
			input, secrets := held(t, g.first, true)
			if patch := renderedPatch(t, input, secrets); at(decodeYAML(t, patch), g.written) == nil {
				t.Fatalf("the patch does not carry %s:\n%s", g.written, patch)
			}
		})
		t.Run(g.name+", following candidates, held on the candidate before", func(t *testing.T) {
			input, secrets := held(t, g.before, true)
			if got := refusal(t, input, secrets); !strings.Contains(got, "needs the meta chart "+g.first+" or later,") || strings.Contains(got, stableOnly) {
				t.Fatalf("%q does not name the candidate %s alone", got, g.first)
			}
		})
		t.Run(g.name+", stable releases only, held on the first candidate", func(t *testing.T) {
			input, secrets := held(t, g.first, false)
			if got := refusal(t, input, secrets); !strings.Contains(got, g.stable) {
				t.Fatalf("%q does not name %q", got, g.stable)
			}
		})
	}
}

// The governance keeps its stable floor on an installation that follows
// release candidates too, although 4.188.0-rc.2
// (giantswarm/agent-platform#1495) already takes it: the platform's parts are
// written with no input, and the meta chart renders them only from its muster
// governance floor as well, so a candidate floor needs that muster check too
// (giantswarm/giantswarm-platform-manager#1125). Held on a 4.188.0
// candidate, nothing of the governance is written, and governed is refused
// naming the stable release, not as a candidate the installation does not
// follow.
func TestGovernanceKeepsItsStableFloor(t *testing.T) {
	for _, hold := range []string{"4.188.0-rc.2", "4.188.0-rc.9"} {
		t.Run(hold, func(t *testing.T) {
			input, secrets := governanceInput(t, map[string]any{keyMode: GovernanceGoverned})
			input["installation"].(map[string]any)["collectionsStage"] = stageTesting
			input[keyVersions] = map[string]any{keyChart: hold}
			_, err := Render(input, secrets, render.ModeCommit)
			if !errors.Is(err, ErrInput) || !strings.Contains(err.Error(), "needs the meta chart 4.188.0 or later,") || strings.Contains(err.Error(), "which follows stable releases only") {
				t.Fatalf("governed: got %v, want ErrInput naming the stable release 4.188.0 alone", err)
			}
			delete(input, keyGovernance)
			patch := decodeYAML(t, renderedPatch(t, input, secrets))
			if at(patch, "governance") != nil || at(patch, "governedServers") != nil {
				t.Fatalf("the governance is written under the candidate hold: %v %v", at(patch, "governance"), at(patch, "governedServers"))
			}
		})
	}
}
