package installations

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/render"
	"github.com/giantswarm/giantswarm-platform-manager/render/agentplatform"
)

const (
	// keyInlineApproval and inputInlineApproval are the portal's inline
	// approval, read back from the portal's binding.
	keyInlineApproval   = "inlineApproval"
	inputInlineApproval = keyInlineApproval + ".enabled"
)

// The agent-platform definition reads the portal's inline approval back
// from the portal's ServiceAccount among muster's approval deciders on
// record: an empty list, other subjects, or other keys under
// approvalDecider read back as off, so a hand edit meaning "nobody" is not
// turned on again at the next reconcile.
func TestInlineApprovalReadBack(t *testing.T) {
	definition, found := FindCapability(AgentPlatform)
	require.True(t, found)
	for _, test := range []struct {
		name  string
		patch string
		want  bool
	}{
		{"the portal bound", "muster:\n  rbac:\n    approvalDecider:\n      subjects:\n        - kind: ServiceAccount\n          name: backstage\n          namespace: backstage\n", true},
		{"an empty list", "muster:\n  rbac:\n    approvalDecider:\n      subjects: []\n", false},
		{"the Role off", "muster:\n  rbac:\n    approvalDecider:\n      create: false\n", false},
		{"another subject", "muster:\n  rbac:\n    approvalDecider:\n      subjects:\n        - kind: ServiceAccount\n          name: agent\n          namespace: kagent\n", false},
		{"other bindings alone", "muster:\n  rbac:\n    mcpServerEditor:\n      subjects: []\n", false},
		{"absent", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			read := files(map[string]string{"acme/configs:" + definition.EnabledMarker("rowan"): test.patch})
			got, err := definition.ReadBack(t.Context(), read, readBackInstallation, readBackName, nil)
			require.NoError(t, err)
			require.Equal(t, test.want, got[inputInlineApproval])
		})
	}
}

// What the render writes reads back as the input on, and renders the same
// patch again: a reconcile keeps the inline approval as it is.
func TestInlineApprovalSurvivesAReconcile(t *testing.T) {
	c, cc, m, p := agentplatform.InlineApprovalChart, agentplatform.InlineApprovalChartCandidate, agentplatform.InlineApprovalMuster, agentplatform.PortalWorkloadTokenChart
	agentplatform.InlineApprovalChart, agentplatform.InlineApprovalChartCandidate, agentplatform.InlineApprovalMuster, agentplatform.PortalWorkloadTokenChart = "4.190.0", "", "5.74.0", "3.53.0"
	t.Cleanup(func() {
		agentplatform.InlineApprovalChart, agentplatform.InlineApprovalChartCandidate, agentplatform.InlineApprovalMuster, agentplatform.PortalWorkloadTokenChart = c, cc, m, p
	})
	definition, found := FindCapability(AgentPlatform)
	require.True(t, found)
	ownLine := func(doc map[string]any) {
		portal := doc["installation"].(map[string]any)["portals"].([]any)[0].(map[string]any)
		portal["chartLine"] = ">=3.0.0 <4.0.0"
	}

	_, _, doc, marker := inputFromTheRecord(t, "organizations-portal", nil)
	ownLine(doc)
	doc[keyInlineApproval] = map[string]any{keyEnabled: true}
	result, err := definition.Render(doc, nil, render.ModeCommit)
	require.NoError(t, err)
	rendered := string(result.Tree()["giantswarm/giantswarm-configs/"+marker])
	require.Contains(t, rendered, "approvalDecider:")

	_, read, doc, _ := inputFromTheRecord(t, "organizations-portal", func(string) string { return rendered })
	require.Equal(t, true, read[inputInlineApproval])
	ownLine(doc)
	result, err = definition.Render(doc, nil, render.ModeCommit)
	require.NoError(t, err)
	require.Equal(t, rendered, string(result.Tree()["giantswarm/giantswarm-configs/"+marker]))
}
