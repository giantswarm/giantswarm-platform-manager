package verify

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The attribution renders once per perturbed input, so a comparison whose
// files all match the record renders once, and one with a difference still
// names its input.
func TestCompareAttributesOnlyAFileThatChanges(t *testing.T) {
	const (
		repo = "acme/management-clusters"
		path = "management-clusters/hazel/extras/agent-platform/muster.yaml"
	)
	content := func(domain string) string {
		return "kind: ConfigMap\nmetadata:\n  name: muster\ndomain: " + domain + "\n"
	}
	for _, test := range []struct {
		name, onRecord string
		renders        func(t *testing.T, n int)
		diffs          []Difference
	}{
		{name: "unchanged", onRecord: content("a.example"), renders: func(t *testing.T, n int) { require.Equal(t, 1, n) }},
		{name: "changed", onRecord: content("b.example"), renders: func(t *testing.T, n int) { require.Greater(t, n, 1) },
			diffs: []Difference{{File: repo + ":" + path, Path: factDomain, Rendered: "a.example", Current: "b.example", Input: factDomain, Line: 4, CurrentLine: 4}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			renders := 0
			def := installations.Capability{Name: installations.AgentPlatform,
				Parse: func(any) (render.Input, error) { return noInput{}, nil },
				Render: func(raw any, _ map[string]string, _ render.Mode) (*render.Result, error) {
					renders++
					domain, _ := raw.(map[string]any)[factDomain].(string)
					return &render.Result{Files: render.Fileset{"giantswarm/acme-management-clusters": {path: {Content: []byte(content(domain))}}}}, nil
				}}
			values := map[string]any{factDomain: "a.example"}
			opts := Options{Definition: def,
				Installation: installations.Installation{Name: "hazel", Customer: "acme", Repositories: installations.Repositories{Configs: "acme/configs", ManagementClusters: repo}},
				Inputs:       Inputs{Values: values, Typed: values},
				Read: func(_ context.Context, repository, p string) (string, error) {
					if repository == repo && p == path {
						return test.onRecord, nil
					}
					return "", gh.ErrNotFound
				}}
			c, _, err := compare(t.Context(), opts, nil, nil)
			require.NoError(t, err)
			test.renders(t, renders)
			require.Equal(t, test.diffs, c.files[repo+":"+path].diffs)
		})
	}
}
