package installations

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
)

func TestReadNestedFederationSecrets(t *testing.T) {
	const root = "management-clusters/oak/extras/agent-platform/"
	const index = root + "federation/secrets/kustomization.yaml"
	const platform = root + "kustomization.yaml"
	capability, _ := FindCapability(AgentPlatform)
	marker := capability.EnabledMarker("oak")
	inst := Installation{Name: "oak", Repositories: Repositories{ManagementClusters: "giantswarm/acme-management-clusters", Configs: "giantswarm/acme-configs"}}
	unreadable := errors.New("unreadable")
	for _, tt := range []struct {
		name   string
		files  map[string]error
		nested bool
		err    error
	}{
		{name: "existing", files: map[string]error{platform: nil}},
		{name: "existing marker only", files: map[string]error{marker: nil}},
		{name: "adopted", files: map[string]error{platform: nil, index: nil}, nested: true},
		{name: "fresh", nested: true},
		{name: "unreadable index", files: map[string]error{index: unreadable}, err: unreadable},
		{name: "unreadable platform", files: map[string]error{platform: unreadable}, err: unreadable},
		{name: "unreadable marker", files: map[string]error{marker: unreadable}, err: unreadable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readNestedFederationSecrets(t.Context(), inst, func(_ context.Context, repo, path string) (string, error) {
				if path == marker {
					require.Equal(t, inst.Repositories.Configs, repo)
				} else {
					require.Equal(t, inst.Repositories.ManagementClusters, repo)
				}
				if err, ok := tt.files[path]; ok {
					return "", err
				}
				return "", gh.ErrNotFound
			})
			require.ErrorIs(t, err, tt.err)
			require.Equal(t, tt.nested, got)
		})
	}
}
