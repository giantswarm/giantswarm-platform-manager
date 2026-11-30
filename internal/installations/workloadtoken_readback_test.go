package installations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	// keyPortalWorkloadToken and inputPortalWorkloadToken are the portal's
	// workload identity for muster, read back as present or not.
	keyPortalWorkloadToken   = "portalWorkloadToken"
	inputPortalWorkloadToken = keyPortalWorkloadToken + ".enabled"
)

// The agent-platform definition reads the portal's workload identity back
// from the binding's presence in the configmap patch on record, so a
// reconcile keeps it; its absence reads back as off.
func TestPortalWorkloadTokenReadBack(t *testing.T) {
	definition, found := FindCapability(AgentPlatform)
	require.True(t, found)
	for _, test := range []struct {
		name  string
		patch string
		want  bool
	}{
		{"bound", "muster:\n  rbac:\n    approvalDecider:\n      subjects:\n        - kind: ServiceAccount\n          name: backstage\n          namespace: backstage\n", true},
		{"other bindings alone", "muster:\n  rbac:\n    mcpServerEditor:\n      subjects: []\n", false},
		{"absent", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			read := files(map[string]string{"acme/configs:" + definition.EnabledMarker("rowan"): test.patch})
			got, err := definition.ReadBack(t.Context(), read, readBackInstallation, readBackName, nil)
			require.NoError(t, err)
			require.Equal(t, test.want, got[inputPortalWorkloadToken])
		})
	}
}
