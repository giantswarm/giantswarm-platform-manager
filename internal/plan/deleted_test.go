package plan

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/definitions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// A definition that stopped rendering an extras Secret file: its secrets
// kustomization lists the one file it still renders, while the record holds
// the old file too, listed beside an entry another owner added. A removal of
// kind deleted-file that names the old file deletes it, unlists it from the
// kustomization (the other owner's entry stays) and lists its Secret for a
// person to delete. Without the removal, or where another capability on
// record renders the file, the file and its entry stay and nothing is listed.
func TestBuildDeletesTheFilesARemovalNames(t *testing.T) {
	const (
		dir           = "management-clusters/rowan/extras/agent-platform/secrets/"
		kustomization = dir + "kustomization.yaml"
		old           = dir + "old-credentials.yaml"
		why           = "Removed: the old credentials' Secret is no longer read"
	)
	def := installations.Capability{
		Name:  "files",
		Parse: func(any) (render.Input, error) { return fakeInput{}, nil },
		Render: func(any, map[string]string, render.Mode) (*render.Result, error) {
			return &render.Result{Files: render.Fileset{renderedMCs: {
				kustomization:                {Content: []byte("resources:\n- new-credentials.yaml\n")},
				dir + "new-credentials.yaml": {Content: []byte(secretManifest("new-credentials"))},
			}}}, nil
		},
	}
	onRecord := map[string]string{
		kustomization:                "resources:\n- new-credentials.yaml\n- old-credentials.yaml\n- by-hand.yaml\n",
		dir + "new-credentials.yaml": secretManifest("new-credentials"),
		old:                          secretManifest("old-credentials"),
	}
	read := func(_ context.Context, repository, path string) (string, error) {
		if c, ok := onRecord[path]; ok && repository == acmeMCs {
			return c, nil
		}
		return "", gh.ErrNotFound
	}
	removal := []definitions.DeletedFile{{Path: "agent-platform/secrets/old-credentials.yaml", Reason: why}}
	rendersOld := func(context.Context) ([]Remaining, error) {
		return []Remaining{{Capability: "other", Result: &render.Result{Files: render.Fileset{renderedMCs: {old: {Content: []byte(secretManifest("old-credentials"))}}}}}}, nil
	}
	for _, c := range []struct {
		name      string
		deleted   []definitions.DeletedFile
		remaining func(context.Context) ([]Remaining, error)
		deletes   bool
	}{
		{name: "named by a removal", deleted: removal, deletes: true},
		{name: "no removal names it"},
		{name: "another capability renders it", deleted: removal, remaining: rendersOld},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := Build(context.Background(), Options{Definition: def, Installation: rowanInstallation(), Inputs: map[string]any{}, Content: true, Read: read,
				DeletedFiles: c.deleted, Remaining: c.remaining})
			require.Empty(t, p.Refused)
			byPath := map[string]File{}
			for _, f := range p.Files {
				byPath[f.Path] = f
			}
			k := byPath[kustomization]
			if !c.deletes {
				require.NotContains(t, byPath, old)
				require.Equal(t, ChangeUnchanged, k.Change, k.Content)
				require.Empty(t, p.Checklist)
				return
			}
			require.Equal(t, File{Repository: acmeMCs, Path: old, Change: ChangeDelete, Why: why, Current: secretManifest("old-credentials"),
				ListedIn: []string{kustomization + " resources[old-credentials.yaml]"}}, byPath[old])
			require.Equal(t, 1, p.Diff[ChangeDelete])
			require.Equal(t, ChangeUpdate, k.Change)
			require.Equal(t, "resources:\n  - new-credentials.yaml\n  - by-hand.yaml\n", k.Content)
			require.Equal(t, []Kept{{List: ListResources, Entry: "by-hand.yaml"}}, k.Kept)
			require.Equal(t, []Object{{Kind: kindSecret, Namespace: platformNS, Name: "old-credentials", Repository: acmeMCs}}, p.Checklist)
			require.Contains(t, Summary(p), "agent-platform: resources −old-credentials.yaml; removes old-credentials.yaml")
		})
	}
}

func secretManifest(name string) string {
	return "apiVersion: v1\nkind: " + kindSecret + "\nmetadata:\n  name: " + name + "\n  namespace: " + platformNS + "\ntype: Opaque\n"
}

func TestBuildMovesTheFederationInventory(t *testing.T) {
	const root = "management-clusters/rowan/extras/"
	const legacyInventory = "agent-platform-federation-kustomization.yaml"
	const nestedInventory = "agent-platform/federation-kustomization.yaml"
	const legacyRemoteApps = "agent-platform/tunnelport/remoteapps.yaml"
	const tunnelportIndex = "agent-platform/tunnelport/kustomization.yaml"
	const federationIndex = "agent-platform/federation/kustomization.yaml"
	const remoteApps = "agent-platform/federation/remoteapps.yaml"
	const rootKustomization = root + "kustomization.yaml"
	const fluxObject = "apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nmetadata:\n  name: agent-platform-federation\n  namespace: flux-giantswarm\nspec:\n  path: ./"
	const remoteApp = "apiVersion: access.giantswarm.io/v1alpha1\nkind: RemoteApp\nmetadata:\n  name: dex-oak\n  namespace: agent-platform\n"
	definition := installations.Capability{
		Name:          "federation",
		EnabledMarker: func(string) string { return "installations/rowan/marker.yaml" },
		Parse:         func(any) (render.Input, error) { return fakeInput{}, nil },
		Render: func(any, map[string]string, render.Mode) (*render.Result, error) {
			return &render.Result{
				Files: render.Fileset{renderedMCs: {
					root + nestedInventory: {Content: []byte(fluxObject + root + "agent-platform/federation\n")},
					root + federationIndex: {Content: []byte("resources:\n  - remoteapps.yaml\n")},
					root + remoteApps:      {Content: []byte(remoteApp)},
				}},
				Includes: []render.Include{{Repository: renderedMCs, Path: rootKustomization, Resource: dDir}},
			}, nil
		},
	}
	onRecord := map[string]string{
		rootKustomization:       "resources:\n  - ./agent-platform/\n  - ./agent-platform-federation-kustomization.yaml\n  - ./by-hand/\n",
		root + legacyInventory:  fluxObject + root + "agent-platform-federation\n",
		root + tunnelportIndex:  "resources:\n  - remoteapps.yaml\n  - custom.yaml\n",
		root + legacyRemoteApps: remoteApp,
	}
	read := func(_ context.Context, repository, path string) (string, error) {
		if content, ok := onRecord[path]; ok && repository == acmeMCs {
			return content, nil
		}
		return "", gh.ErrNotFound
	}
	deleted := []definitions.DeletedFile{{Path: legacyInventory}, {Path: legacyRemoteApps}}
	p := Build(t.Context(), Options{Definition: definition, Installation: rowanInstallation(), Inputs: map[string]any{}, Content: true, Read: read, DeletedFiles: deleted})
	require.Empty(t, p.Refused)
	require.Empty(t, p.Checklist)
	files := map[string]File{}
	for _, file := range p.Files {
		files[file.Path] = file
	}
	require.Equal(t, ChangeDelete, files[root+legacyInventory].Change)
	require.Equal(t, ChangeCreate, files[root+nestedInventory].Change)
	require.Equal(t, ChangeDelete, files[root+legacyRemoteApps].Change)
	require.Equal(t, ChangeCreate, files[root+remoteApps].Change)
	require.Equal(t, remoteApp, files[root+remoteApps].Content)
	require.Equal(t, "resources:\n  - custom.yaml\n", files[root+tunnelportIndex].Content)
	require.Equal(t, "resources:\n  - remoteapps.yaml\n", files[root+federationIndex].Content)
	require.Equal(t, "resources:\n  - ./agent-platform/\n  - ./by-hand/\n", files[rootKustomization].Content)

	result, err := definition.Render(nil, nil, render.ModeCompare)
	require.NoError(t, err)
	d := Disable(t.Context(), DisableOptions{Definition: definition, Installation: rowanInstallation(), Result: result,
		Read: read, DeletedFiles: deleted, List: func(context.Context, string, string) ([]string, error) { return nil, nil }})
	require.True(t, d.Removes(acmeMCs, root+legacyInventory))
	require.Contains(t, d.Files, Removal{Repository: acmeMCs, Path: rootKustomization, Change: ChangeUpdate,
		Current: onRecord[rootKustomization], Content: "resources:\n  - ./by-hand/\n"})
	require.Contains(t, d.Checklist, Object{Kind: "Kustomization", Namespace: "flux-giantswarm", Name: "agent-platform-federation"})
}
