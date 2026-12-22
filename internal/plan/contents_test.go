package plan

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// A contents-only plan writes the same text as the full one, the entries
// other owners keep in a shared file included.
func TestContentsOnlyPlansTheSameContents(t *testing.T) {
	const kustomization = "management-clusters/hazel/extras/agent-platform/kustomization.yaml"
	def := pairDefinition(nil)
	def.Render = func(any, map[string]string, render.Mode) (*render.Result, error) {
		return &render.Result{Files: render.Fileset{hubMCs: {
			kustomization: {Content: []byte("resources:\n  - ours.yaml\n")},
			"management-clusters/hazel/extras/agent-platform/ours.yaml": {Content: []byte("kind: ConfigMap\n")},
		}}}, nil
	}
	read := func(_ context.Context, repository, path string) (string, error) {
		if repository == hubMCs && path == kustomization {
			return "resources:\n  - ours.yaml\n  - ./theirs\n", nil
		}
		return "", gh.ErrNotFound
	}
	contents := func(only bool) map[string]string {
		p := Build(t.Context(), Options{Definition: def, Installation: hazel, Hub: hazel, Installations: byName, Read: read, Content: true, ContentsOnly: only})
		require.Empty(t, p.Refused)
		out := map[string]string{}
		for _, f := range p.Files {
			out[f.Path] = f.Content
		}
		return out
	}
	full := contents(false)
	require.Contains(t, full[kustomization], "./theirs")
	require.Equal(t, full, contents(true))
}
