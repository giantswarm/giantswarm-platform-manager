package e2e

import (
	"strings"
	"testing"

	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/plan"
	"github.com/giantswarm/giantswarm-platform-manager/internal/tools"
)

// The change-over to the platform public namespace needs the organizations,
// without which the meta chart fails the release's render after the merge.
// With the change-over on record, a reconcile is refused at plan time, naming
// both inputs, whether the organizations are typed off or are off on record
// (their block gone from the configmap patch by hand), so nothing is
// committed; with both on record, it keeps the change-over.
func TestReconcileRefusesTheChangeOverWithoutTheOrganizations(t *testing.T) {
	st := newStack(t)
	fixtures(st.ghs)
	c := st.mcpClient(t, aliceToken)
	birchByHand(t, st, c, false)
	putOnRecord(t, st, c, birch, map[string]any{
		organizationsKey:          map[string]any{enabledKey: true},
		"platformPublicNamespace": map[string]any{"changeOver": true},
	})
	definition, _ := installations.FindCapability(installations.AgentPlatform)
	marker := definition.EnabledMarker(birch)
	bothOn, found := st.ghs.file(acmeConfigs, marker)
	const organizationsBlock, changeOverBlock = "agentPlatformOrganizations:\n  enabled: true\n", "platformPublicNamespace:\n  changeOver: true\n"
	if !found || !strings.Contains(bothOn, organizationsBlock) || !strings.Contains(bothOn, changeOverBlock) {
		t.Fatalf("the configmap patch on record carries not both the organizations and the change-over:\n%s", bothOn)
	}
	for _, tc := range []struct {
		name, onRecord string
		typed          map[string]any
		refused        bool
	}{
		{"both on record", bothOn, nil, false},
		{"the change-over on record, the organizations typed off", bothOn, map[string]any{organizationsKey: map[string]any{enabledKey: false}}, true},
		{"the change-over on record, the organizations off on record", strings.Replace(bothOn, organizationsBlock, "", 1), nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st.ghs.addFile(acmeConfigs, marker, tc.onRecord)
			out, text, isErr := dryRun(t, c, tools.ToolReconcileCapability, map[string]any{tools.ArgInstallation: birch, tools.ArgInputs: minimalInputs(tc.typed), tools.ArgContent: true})
			if isErr {
				t.Fatal(text)
			}
			p := findPlan(t, out, birch)
			if tc.refused {
				if !strings.Contains(p.Refused, "platformPublicNamespace.changeOver") || !strings.Contains(p.Refused, "organizations.enabled") || !strings.Contains(p.Refused, "turn the organizations on first") {
					t.Fatalf("refused %q, want a refusal naming the change-over, the organizations' switch and the way out", p.Refused)
				}
				return
			}
			if p.Refused != "" {
				t.Fatalf("refused: %s", p.Refused)
			}
			for _, f := range p.Files {
				if f.Path == marker {
					if f.Change != plan.ChangeUnchanged || !strings.Contains(f.Content, changeOverBlock) {
						t.Fatalf("the configmap patch is %s, want it unchanged with the change-over:\n%s", f.Change, f.Content)
					}
					return
				}
			}
			t.Fatalf("the plan carries no %s", marker)
		})
	}
}
