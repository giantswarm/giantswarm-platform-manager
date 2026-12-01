package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
)

func TestMergeInputsReplacesTypedMaps(t *testing.T) {
	definition, found := installations.FindCapability(installations.AgentPlatform)
	require.True(t, found)
	const (
		modelManager = "system:serviceaccount:model-manager:model-manager"
		skillManager = "system:serviceaccount:skill-manager:skill-manager"
		modelPrefix  = "tenant-credential-model-"
		managersKey  = "managers"
	)
	onRecord := map[string]any{
		modelManager: []any{modelPrefix},
		skillManager: []any{"tenant-credential-skill-"},
	}
	installation := installations.Installation{Name: "aspen", Repositories: installations.Repositories{Configs: "acme/configs"}}
	read := func(_ context.Context, repository, path string) (string, error) {
		if repository == installation.Repositories.Configs && path == definition.EnabledMarker(installation.Name) {
			return "components:\n  credential-api:\n    enabled: true\ncredential-api:\n  managers:\n    " + modelManager + ":\n      - tenant-credential-model-\n    " + skillManager + ":\n      - tenant-credential-skill-\n", nil
		}
		return "", gh.ErrNotFound
	}
	for _, scenario := range []struct {
		name  string
		typed map[string]any
		want  any
	}{
		{name: "omitted", want: onRecord},
		{name: "empty section", typed: map[string]any{}, want: onRecord},
		{name: "clear", typed: map[string]any{managersKey: map[string]any{}}, want: map[string]any{}},
		{name: "remove one", typed: map[string]any{managersKey: map[string]any{modelManager: []any{modelPrefix}}}, want: map[string]any{modelManager: []any{modelPrefix}}},
		{name: "replace prefixes", typed: map[string]any{managersKey: map[string]any{modelManager: []any{"tenant-credential-other-"}}}, want: map[string]any{modelManager: []any{"tenant-credential-other-"}}},
		{name: "null", typed: map[string]any{managersKey: nil}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			var typed map[string]any
			if scenario.typed != nil {
				typed = map[string]any{"credentialApi": scenario.typed}
			}
			merged, back, err := mergeInputs(t.Context(), definition, installations.Report{Installation: installation}, read, typed, nil)
			require.NoError(t, err)
			section := merged["credentialApi"].(map[string]any)
			require.Equal(t, true, section["enabled"])
			require.Equal(t, scenario.want, section[managersKey])
			require.Equal(t, onRecord, back["credentialApi.managers"])
		})
	}
}
