package agentplatform

import (
	"testing"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// TestValkeyProbeFollowsTheRename probes the platform Valkey's Deployment by
// the name the meta chart the installation resolves gives it: valkey from
// valkeyRenameChart on, muster-valkey before (giantswarm/giantswarm#39636).
func TestValkeyProbeFollowsTheRename(t *testing.T) {
	probed := func(t *testing.T, input map[string]any, secrets map[string]string) string {
		t.Helper()
		result, err := Render(input, secrets, render.ModeCommit)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range result.Probes {
			if p.ID == platformWorkloadsDimension && p.Resource == "Deployment" && (p.Name == "valkey" || p.Name == "muster-valkey") {
				return p.Name
			}
		}
		t.Fatal("no probe reads the platform Valkey's Deployment")
		return ""
	}
	cases := []struct {
		name   string
		mutate func(m map[string]any)
		want   string
	}{
		{"release candidates followed", func(map[string]any) {}, "valkey"},
		{"stable releases only", func(m map[string]any) {
			delete(m["installation"].(map[string]any), "collectionsStage")
			m[keyCredentialAPI] = map[string]any{keyEnabled: false}
		}, "muster-valkey"},
		{"a chart hold below the rename", func(m map[string]any) {
			m["versions"] = map[string]any{"chart": "~4.193.0"}
			m[keyCredentialAPI] = map[string]any{keyEnabled: false}
		}, "muster-valkey"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := probed(t, credentialAPIInput(t, c.mutate), nil); got != c.want {
				t.Fatalf("probes Deployment %s, want %s", got, c.want)
			}
		})
	}
	t.Run("the 3 line", func(t *testing.T) {
		input, secrets := loadInput(t, shapePublicCustomer)
		if got := probed(t, input, secrets); got != "muster-valkey" {
			t.Fatalf("probes Deployment %s, want muster-valkey", got)
		}
	})
}
