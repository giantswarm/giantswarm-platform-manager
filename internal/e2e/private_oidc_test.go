package e2e

import (
	"slices"
	"strings"
	"testing"

	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/tools"
	"github.com/giantswarm/giantswarm-platform-manager/internal/verify"
)

const (
	allowPrivateIPOIDCPath = "muster.muster.oauth.server.dex.allowPrivateIPOIDC"
	allowPrivateIPOIDCOn   = "allowPrivateIPOIDC: true"
)

func TestReconcileDropsAllowPrivateIPOIDCTheSharedDefaultDerives(t *testing.T) {
	st := newStack(t)
	fixtures(st.ghs)
	sopsFixtures(t, st.ghs)
	st.ghs.addFile(acmeConfigs, installations.ConfigPatchPath(birch), "codename: birch\nbase: acme.test\nmanagementCluster:\n  private: \"true\"\n")
	marker := installations.Capabilities()[0].EnabledMarker(birch)
	st.ghs.addFile(acmeConfigs, marker, "muster:\n  muster:\n    oauth:\n      server:\n        dex:\n          "+allowPrivateIPOIDCOn+"\n")
	seedRemote(t, st)
	c := st.mcpClient(t, aliceToken)
	// The helpers set the call's mode on the arguments: fresh ones per call.
	args := func() map[string]any {
		return map[string]any{tools.ArgInstallation: birch, tools.ArgInputs: minimalInputs(nil)}
	}

	out, text, isErr := dryRun(t, c, tools.ToolReconcileCapability, args())
	if isErr {
		t.Fatal(text)
	}
	entry := findEntry(t, out, birch)
	if entry.Refused != "" {
		t.Fatalf("refused: %s", entry.Refused)
	}
	if inst, _ := entry.Inputs["installation"].(map[string]any); inst[argPrivate] != true {
		t.Fatalf("birch is not private on the inputs: %v", entry.Inputs["installation"])
	}
	diffs := allDifferences(verify.Result{Features: entry.Features})
	i := slices.IndexFunc(diffs, func(d verify.Difference) bool { return d.Path == allowPrivateIPOIDCPath })
	if i < 0 || !strings.Contains(diffs[i].Planned, "· M49") {
		t.Errorf("the flag on record is not a planned removal: %+v", diffs)
	}
	if content := fileOf(t, entry.Installation, acmeConfigs+":"+marker).Content; strings.Contains(content, "allowPrivateIPOIDC") {
		t.Errorf("the rendered patch keeps the flag:\n%s", content)
	}

	committed, text, isErr := commitCall(t, c, tools.ToolReconcileCapability, args())
	if isErr || committed.Action == nil {
		t.Fatal(text)
	}
	branch := branchPrefix + committed.Action.Name + "/" + birch
	if content := string(st.remote.Files(repoOf(t, acmeConfigs), branch)[marker]); strings.Contains(content, "allowPrivateIPOIDC") {
		t.Errorf("the committed patch keeps the flag:\n%s", content)
	}
}

func TestReconcileRefusesATunnelledInstallationNotMarkedPrivate(t *testing.T) {
	st := newStack(t)
	fixtures(st.ghs)
	sopsFixtures(t, st.ghs)
	st.ghs.addFile(acmeConfigs, installations.ConfigPatchPath(birch), "codename: birch\nbase: acme.test\n")
	seedRemote(t, st)
	c := st.mcpClient(t, aliceToken)

	out, text, isErr := dryRun(t, c, tools.ToolReconcileCapability, map[string]any{tools.ArgInstallation: birch, tools.ArgInputs: minimalInputs(nil)})
	if isErr {
		t.Fatal(text)
	}
	want := installations.ConfigPatchPath(birch) + " does not set managementCluster.private: true"
	i := slices.IndexFunc(out.Skipped, func(s tools.Skipped) bool { return s.Name == birch })
	if i < 0 || !slices.ContainsFunc(out.Skipped[i].Errors, func(e string) bool { return strings.Contains(e, want) }) {
		t.Fatalf("birch is not refused for %q: skipped %+v", want, out.Skipped)
	}
}
