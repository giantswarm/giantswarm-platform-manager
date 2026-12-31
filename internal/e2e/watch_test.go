package e2e

// The rollout watch, a live tool: after the merge the actor's — or any
// signed-in person's — watch_action reads the installation's Flux objects
// through muster as that person, keeps the action rolling out while one is
// not Ready, and once every one is Ready runs the probes and carries the
// action to enabled, waiting for the customer or failed, the report into the
// review's thread; a stage waiting for the customer flips to enabled on the
// next watch or verify; a report the gateway did not take is posted by the
// next call.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fluxcd/pkg/chartutil"
	"github.com/giantswarm/gitops-commit/forge"
	"github.com/mark3labs/mcp-go/client"
	"github.com/opencontainers/go-digest"
	"gopkg.in/yaml.v3"
	"helm.sh/helm/v4/pkg/chart/common"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/giantswarm/giantswarm-platform-manager/internal/actions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/plan"
	"github.com/giantswarm/giantswarm-platform-manager/internal/tools"
	"github.com/giantswarm/giantswarm-platform-manager/internal/verify"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The HelmRelease the watch tests turn not Ready, and the anonymous probe
// they break.
const (
	helmReleaseKind = "HelmRelease"
	platformRelease = "agent-platform"
	edgeProbe       = "muster-protected-resource-metadata"
	modelConfig     = "default-model-config"
	accepted        = "Accepted"
	statusTrue      = "True"
	statusFalse     = "False"
	modelKeyMissing = "secret kagent-anthropic-key not found"
	liveDrift       = "live-drift"
	// The report's two lines on the customer's actions.
	openCustomerActions = "Open customer actions:"
	customerActionsDone = "Customer actions done: model-key."
)

func setAccepted(inst *fakeInstallation, status, msg string) {
	inst.edit("ModelConfig", kagentNamespace, modelConfig, func(obj map[string]any) {
		obj[statusKey] = map[string]any{conditionsKey: []any{map[string]any{typeKey: accepted, statusKey: status, message: msg}}}
	})
}

// rolledOut commits the enablement of rowan as alice, has carol approve
// and alice merge, and builds the fake installation from the action's inputs
// on record: an action in rolling out with a healthy installation behind it.
func rolledOut(t *testing.T, st *stack) (actions.Action, *client.Client) {
	t.Helper()
	a, aliceC := mergedRowan(t, st)
	populateStage(t, st.inst, a, rowan)
	return a, aliceC
}

// mergedRowan commits the enablement of rowan as alice, has carol approve
// and alice merge: an action in rolling out, nothing on the installation yet.
func mergedRowan(t *testing.T, st *stack) (actions.Action, *client.Client) {
	t.Helper()
	out, aliceC := commitRowan(t, st)
	name := out.Action.Name
	if _, text, isErr := decide(t, st.mcpClient(t, carolToken), tools.ToolApproveAction, map[string]any{tools.ArgAction: name}); isErr {
		t.Fatalf("approve: %s", text)
	}
	for _, pr := range st.remote.PullRequests() {
		st.remote.SetChecks(pr.PullRequest, forge.ChecksSuccess)
	}
	m, text, isErr := mergeCall(t, aliceC, name)
	if isErr || m.Action == nil || m.Action.Status.State != actions.StateRollingOut {
		t.Fatalf("merge: %v %s", isErr, text)
	}
	return *m.Action, aliceC
}

// populateStage fills inst as the action's inputs on record render
// installation, with the stage's merge applied by Flux (fluxApplied).
func populateStage(t *testing.T, inst *fakeInstallation, a actions.Action, installation string) {
	t.Helper()
	populateBeforeFlux(t, inst, a, installation)
	fluxApplied(inst, a, installation)
}

// fluxBehind fills inst as the action's inputs on record render
// installation, every object Ready, with Flux not yet on the stage's merge:
// the Konfiguration on the commit before the merge of the stage's configs
// pull request, the meta chart's release on the values from before it.
func fluxBehind(t *testing.T, st *stack, inst *fakeInstallation, a actions.Action, installation string) {
	t.Helper()
	populateBeforeFlux(t, inst, a, installation)
	for _, k := range a.StagePullRequests(installation) {
		pr := a.Status.PullRequests[k]
		if !strings.HasSuffix(pr.Repository, "-configs") {
			continue
		}
		parent := st.ghs.parentOf(pr.Repository, cmp.Or(pr.MergeCommit, pr.HeadSHA))
		if parent == "" {
			t.Fatalf("%s#%d: its merge has no parent on the history", pr.Repository, pr.Number)
		}
		inst.followConfigs(fluxNamespace, pr.Repository)
		inst.applyConfigs(fluxNamespace, konfiguration, parent)
	}
}

// populateBeforeFlux fills inst as the action's inputs on record render
// installation; the Konfiguration and the meta chart's release as they were
// before any merge of the tests.
func populateBeforeFlux(t *testing.T, inst *fakeInstallation, a actions.Action, installation string) {
	t.Helper()
	def, ok := installations.FindCapability(a.Spec.Capability)
	if !ok {
		t.Fatalf("capability %q", a.Spec.Capability)
	}
	values := a.InputsOnRecord(installation)
	if values == nil {
		t.Fatalf("action %s holds no inputs on record for %s", a.Name, installation)
	}
	in, err := def.Parse(values)
	if err != nil {
		t.Fatal(err)
	}
	res, err := def.Render(values, in.SuppliedMarkers(), render.ModeCompare)
	if err != nil {
		t.Fatal(err)
	}
	valuesFile := ""
	for _, files := range res.Files {
		for path, f := range files {
			if strings.HasSuffix(path, "/apps/"+def.Name+"/"+valuesFileKey+".patch") {
				valuesFile = string(f.Content)
			}
		}
	}
	inst.populate(t, installation, res, withKeptEntries(t, valuesFile, a.KeptOnRecord(installation)))
}

// withKeptEntries is valuesFile as the commit wrote it: the entries it kept
// beside the render (plan.LiveKept) in their lists — a comma-joined list
// gains the entry after the render's, a YAML list one more item. The
// installation's values ConfigMap holds the merged file, so it carries them.
func withKeptEntries(t *testing.T, valuesFile string, kept []plan.Kept) string {
	t.Helper()
	kept = plan.LiveKept(kept)
	if len(kept) == 0 {
		return valuesFile
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(valuesFile), &doc); err != nil {
		t.Fatal(err)
	}
	for _, k := range kept {
		if k.Digest != "" {
			continue
		}
		parts := strings.Split(k.List, ".")
		parent := doc
		for _, p := range parts[:len(parts)-1] {
			next, ok := parent[p].(map[string]any)
			if !ok {
				t.Fatalf("the values file carries no %s for the kept entry %s", k.List, k.Entry)
			}
			parent = next
		}
		leaf := parts[len(parts)-1]
		switch list := parent[leaf].(type) {
		case string:
			parent[leaf] = list + "," + k.Entry
		case []any:
			parent[leaf] = append(list, k.Entry)
		default:
			t.Fatalf("the values file's %s is no list: %v", k.List, parent[leaf])
		}
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// fluxApplied has inst run the merge of installation's pull requests: the
// Konfiguration applied the merge commit of the stage's configs pull
// request, and the meta chart's HelmRelease ran a release with the values
// it wrote — what the watch proves before it decides the stage.
func fluxApplied(inst *fakeInstallation, a actions.Action, installation string) {
	for _, k := range a.StagePullRequests(installation) {
		pr := a.Status.PullRequests[k]
		if !strings.HasSuffix(pr.Repository, "-configs") {
			continue
		}
		inst.followConfigs(fluxNamespace, pr.Repository)
		// The Fake fast-forwards the base: the merge commit is the head.
		inst.applyConfigs(fluxNamespace, konfiguration, cmp.Or(pr.MergeCommit, pr.HeadSHA))
	}
	inst.release(fluxNamespace, platformRelease, valuesMerged)
}

func watchCall(t *testing.T, c *client.Client, name string) (tools.WatchResult, string, bool) {
	t.Helper()
	text, isErr := call(t, c, tools.ToolWatchAction, map[string]any{tools.ArgAction: name})
	var w tools.WatchResult
	if !isErr && json.Unmarshal([]byte(text), &w) != nil {
		t.Fatalf("decode %s: %s", tools.ToolWatchAction, text)
	}
	return w, text, isErr
}

func adminLive(t *testing.T, st *stack) *client.Client {
	t.Helper()
	return st.liveClient(t, st.dex.token(t, liveAdmin, []string{liveAudience}, time.Hour))
}

// thread is the first review's thread as the fake gateway holds it.
func thread(t *testing.T, st *stack) []string {
	t.Helper()
	posted := st.gateway.posted()
	if len(posted) != 1 {
		t.Fatalf("%d review(s) posted", len(posted))
	}
	var out []string
	for _, r := range posted[0].Results {
		out = append(out, fmt.Sprint(r["text"]))
	}
	return out
}

// outcomes lists, for each result in the thread of the one review posted, the
// outcome it closed the review with ("" for none).
func outcomes(t *testing.T, st *stack) []string {
	t.Helper()
	posted := st.gateway.posted()
	if len(posted) != 1 {
		t.Fatalf("%d review(s) posted", len(posted))
	}
	out := []string{}
	for _, r := range posted[0].Results {
		o, _ := r["outcome"].(string)
		out = append(out, o)
	}
	return out
}

// setReady turns the Ready condition of a HelmRelease of the fake installation.
func setReady(inst *fakeInstallation, name, status, msg, revision string) {
	inst.edit(helmReleaseKind, fluxNamespace, name, func(obj map[string]any) {
		st := obj[statusKey].(map[string]any)
		c := st[conditionsKey].([]any)[0].(map[string]any)
		c[statusKey], c[message] = status, msg
		st["lastAttemptedRevision"] = revision
	})
}

func stageOf(a *actions.Action, installation string) actions.InstallationRollout {
	for _, st := range a.Status.Rollout.Installations {
		if st.Name == installation {
			return st
		}
	}
	return actions.InstallationRollout{}
}

func probeOnRecord(a *actions.Action, installation, id string) (actions.Probe, bool) {
	for _, p := range a.Status.Probes {
		if p.Installation == installation && p.ID == id {
			return p, true
		}
	}
	return actions.Probe{}, false
}

// After the merge nothing but the watch moves the action: a HelmRelease not
// Ready keeps it rolling out with the object named, a person not connected
// to the installation reads nothing and claims nothing, and once every
// object is Ready the probes run and the stage is enabled — the report in
// the review's thread, the probes on record, list_installations enabled.
func TestWatchActionCarriesTheRolloutToEnabled(t *testing.T) {
	st := newStack(t)
	a, aliceC := rolledOut(t, st)
	admin := adminLive(t, st)
	if _, text, isErr := mergeCall(t, aliceC, a.Name); !isErr || !strings.Contains(text, tools.ToolWatchAction) {
		t.Fatalf("merge after the merge: %v %s", isErr, text)
	}

	// A stranger to the installation: nothing read, nothing decided — the
	// pull requests re-read with their own GitHub token all the same, no
	// note in the answer.
	w, text, isErr := watchCall(t, st.liveClient(t, st.dex.token(t, liveStranger, []string{liveAudience}, time.Hour)), a.Name)
	if isErr || w.Ready || w.State != actions.StateRollingOut || len(w.Objects) == 0 || w.Objects[0].Ready != "" || !strings.Contains(w.Objects[0].Message, "not connected to the installation in muster") || strings.Contains(w.Message, "not re-read") {
		t.Fatalf("the stranger's watch: %v %s", isErr, text)
	}
	// Named, not counted: muster's auth_required on the installation's
	// kubernetes server, the sign-in that fixes it, the checks it left unread.
	server := rowan + "-mcp-kubernetes"
	if len(w.NotRead) == 0 || w.NotRead[0].Cause != tools.CauseAuthRequired || w.NotRead[0].Server != server || w.NotRead[0].SignInURL == "" || w.NotRead[0].Checks < len(w.Objects) ||
		!strings.Contains(w.Message, "auth_required on muster server "+server) || !strings.Contains(w.Message, "muster auth login --server "+server) {
		t.Fatalf("the stranger's watch names no sign-in: %+v %s", w.NotRead, w.Message)
	}

	setReady(st.inst, platformRelease, statusFalse, "install retries exhausted", "4.44.1")
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.Ready || w.State != actions.StateRollingOut || w.Action.Status.State != actions.StateRollingOut || w.Report != "" || !strings.Contains(w.Next, tools.ToolWatchAction) {
		t.Fatalf("not Ready: %v %s", isErr, text)
	}
	var platform *actions.RolloutObject
	for i := range w.Objects {
		if w.Objects[i].Name == platformRelease {
			platform = &w.Objects[i]
		}
	}
	if platform == nil || platform.Kind != helmReleaseKind || platform.Namespace != fluxNamespace || platform.Ready != statusFalse || platform.Revision != "4.44.1" || !strings.Contains(platform.Message, "install retries exhausted") {
		t.Fatalf("the object: %+v", w.Objects)
	}
	if st := stageOf(w.Action, rowan); st.State != actions.StateRollingOut || !strings.Contains(st.Message, fmt.Sprintf("rolling out: %d of %d Ready; not Ready: HelmRelease %s/%s (Ready=False: install retries exhausted)", len(w.Objects)-1, len(w.Objects), fluxNamespace, platformRelease)) ||
		st.WatchedBy != liveAdmin || st.WatchedAt == nil || st.ReportedAt != nil || len(st.Objects) != len(w.Objects) {
		t.Fatalf("the stage on record: %+v", st)
	}
	if n := len(thread(t, st)); n != 1 {
		t.Fatalf("the thread got %d result(s) while rolling out, want the merge's alone", n)
	}
	for _, c := range st.muster.seen() {
		if c.Person == liveAdmin && c.Args[instanceArg] != rowan+"-mcp-kubernetes" {
			t.Fatalf("a read elsewhere: %+v", c)
		}
	}

	setReady(st.inst, platformRelease, statusTrue, "ok", "4.44.1")
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateEnabled || len(w.Red) != 0 || w.Action.Status.State != actions.StateEnabled || w.Action.Status.Result == nil || w.Action.Status.Result.State != actions.StateEnabled || w.Action.Status.Rollout.FinishedAt == nil {
		t.Fatalf("Ready: %v %s", isErr, text)
	}
	if !strings.Contains(w.Action.Status.Result.Message, rowan+" is enabled") || !strings.Contains(w.Message, "enabled") {
		t.Fatalf("the result: %+v %q", w.Action.Status.Result, w.Message)
	}
	stage := stageOf(w.Action, rowan)
	if stage.State != actions.StateEnabled || stage.ReportedAt == nil || !strings.HasPrefix(stage.Message, "verified: ") {
		t.Fatalf("the stage: %+v", stage)
	}
	for _, want := range []string{"*" + rowan + "* is *" + actions.StateEnabled + "*", "watched as " + liveAdmin, "Pull requests: ", acmeMCs + "#1", acmeConfigs + "#2", "Rollout: HelmRelease " + fluxNamespace + "/" + platformRelease + " Ready=True (4.44.1)", "Probes: ✅ ", customerActionsDone, "Done: the action is enabled"} {
		if !strings.Contains(w.Report, want) {
			t.Errorf("the report lacks %q:\n%s", want, w.Report)
		}
	}
	if strings.Contains(w.Report, "❌") || strings.Contains(w.Report, openCustomerActions) {
		t.Errorf("a red mark or an open customer action in a green report:\n%s", w.Report)
	}
	if th := thread(t, st); len(th) != 2 || th[1] != w.Report {
		t.Fatalf("the thread: %q", th)
	}
	// rowan is a customer installation: the Account Engineers' channel is
	// told now, once, that the change is applied — who, what, why, the
	// account engineer and the pull requests.
	noticed := st.gateway.noticed()
	if len(noticed) != 1 || noticed[0]["channel"] != noticeChannel || stage.NoticedAt == nil {
		t.Fatalf("the applied notice: %+v (noticedAt %v)", noticed, stage.NoticedAt)
	}
	applied := fmt.Sprint(noticed[0]["text"])
	for _, want := range []string{"*" + alice + "* enabled *agent-platform* on *" + rowan + "* (account engineer Ada Example): the change is applied and verified.", ">*Why:* " + commitReason, "*What changed*\n• agent-platform: new"} {
		if !strings.Contains(applied, want) {
			t.Errorf("the applied notice lacks %q:\n%s", want, applied)
		}
	}
	if prs, _ := noticed[0]["pullRequests"].([]any); len(prs) != 2 {
		t.Errorf("the applied notice's pull requests: %v", prs)
	}
	for _, id := range []string{"live-helmreleases-ready", edgeProbe, "live-model-configs"} {
		if p, ok := probeOnRecord(w.Action, rowan, id); !ok || p.Result != string(verify.AsDefined) {
			t.Errorf("probe %s on record: %+v (%v)", id, p, ok)
		}
	}
	// list_installations reads the files' state again — enabled, the marker
	// on the default branch since the merge — with the action's result as
	// the last action.
	li, _, _ := listInstallations(t, aliceC, map[string]any{tools.ArgInstallations: []any{rowan}})
	if r := find(t, li, rowan); r.Capabilities[0].State != installations.StateEnabled || r.Capabilities[0].LastAction == nil || r.Capabilities[0].LastAction.Name != a.Name || r.Capabilities[0].LastAction.Result != actions.StateEnabled {
		t.Fatalf("list_installations: %+v", r.Capabilities[0])
	}
	if _, text, isErr := mergeCall(t, aliceC, a.Name); !isErr || !strings.Contains(text, actions.StateEnabled) {
		t.Fatalf("merge an enabled action: %v %s", isErr, text)
	}

	// A re-read of the enabled action: the picture, no second report.
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Report != "" || len(thread(t, st)) != 2 || len(st.gateway.noticed()) != 1 {
		t.Fatalf("re-read: %v %s", isErr, text)
	}
	assertNoLeak(t, "the report", w.Report)
	assertNoLeak(t, "the server's log", st.logs.String())
}

// A child release Ready on its spec from before the merge is not yet the
// merged change (giantswarm-platform-manager#891, item 1): the meta chart's
// release ran the merged values and rewrote the kagent HelmRelease's spec,
// and until Flux reconciles it, its Ready=True speaks of the spec before.
// mcp-kubernetes answers the HelmRelease without metadata.generation; the
// watch reads it through the list filter, keeps the stage rolling out with
// the child named, and carries it to enabled once Flux has reconciled it.
func TestWatchActionWaitsForAChildReleaseFluxHasNotReconciled(t *testing.T) {
	const child = "kagent"
	st := newStack(t)
	a, _ := rolledOut(t, st)
	admin := adminLive(t, st)
	st.inst.changeSpec(fluxNamespace, child)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.Ready || w.State != actions.StateRollingOut || w.Action.Status.State != actions.StateRollingOut || w.Report != "" {
		t.Fatalf("the child not reconciled: %v %s", isErr, text)
	}
	stale := "rolling: Flux has not reconciled the last change of the spec yet: Ready=True is from generation 1, before the HelmRelease's spec changed"
	var kagent *actions.RolloutObject
	for i := range w.Objects {
		if w.Objects[i].Name == child {
			kagent = &w.Objects[i]
		}
	}
	if kagent == nil || kagent.Ready != "Unknown" || kagent.Message != stale {
		t.Fatalf("the child: %+v", w.Objects)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, fmt.Sprintf("not Ready: HelmRelease %s/%s (%s)", fluxNamespace, child, stale)) {
		t.Fatalf("the stage's message: %q", msg)
	}

	st.inst.reconcile(fluxNamespace, child)
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled || w.Report == "" {
		t.Fatalf("the child reconciled: %v %s", isErr, text)
	}
	reports := len(thread(t, st))

	// A later upgrade of the parent rewrites the child again: the enabled
	// stage keeps its state, with no new report, while Flux catches up.
	st.inst.changeSpec(fluxNamespace, child)
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Report != "" || len(thread(t, st)) != reports || !strings.Contains(stageOf(w.Action, rowan).Message, "while Flux reconciles a change") {
		t.Fatalf("an enabled stage while the child reconciles: %v %s", isErr, text)
	}
}

// muster registering no server for an installation the policy does not keep
// to browsing is a read refused, never green: the stage stays rolling out,
// every object unread, the missing server named with what connects it.
func TestWatchActionWaitsForAServerMusterDoesNotRegister(t *testing.T) {
	st := newStack(t)
	a, _ := rolledOut(t, st)
	st.muster.unserve(rowan)
	server := rowan + "-mcp-kubernetes"

	w, text, isErr := watchCall(t, adminLive(t, st), a.Name)
	if isErr || w.Ready || w.State != actions.StateRollingOut || w.Action.Status.State != actions.StateRollingOut || w.Report != "" || len(w.Objects) == 0 {
		t.Fatalf("the watch: %v %s", isErr, text)
	}
	for _, o := range w.Objects {
		if o.Ready != "" || !strings.Contains(o.Message, server) {
			t.Fatalf("an object read without its server: %+v", o)
		}
	}
	if len(w.NotRead) != 1 || w.NotRead[0].Cause != tools.CauseNoServer || w.NotRead[0].Server != server || !strings.Contains(w.Message, "no_server on muster server "+server) {
		t.Fatalf("the missing server: %+v %s", w.NotRead, w.Message)
	}
}

// The model key is the customer's: the default ModelConfig not Accepted is
// the one red dimension, so the stage — and the action — wait for the
// customer, the report names the open action, the next stage of a wave would
// wait too (merge_action says so). The key in, the next watch flips it to
// enabled; a report the gateway refused is posted by the call after.
func TestWatchActionWaitsForTheCustomerThenFlips(t *testing.T) {
	st := newStack(t)
	a, aliceC := rolledOut(t, st)
	admin := adminLive(t, st)
	setAccepted(st.inst, statusFalse, modelKeyMissing)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateWaitingForCustomer || len(w.Red) != 1 || !strings.Contains(w.Red[0], "live-model-configs") ||
		w.Action.Status.State != actions.StateWaitingForCustomer || w.Action.Status.Result == nil || w.Action.Status.Result.State != actions.StateWaitingForCustomer || w.Action.Status.Rollout.FinishedAt == nil {
		t.Fatalf("waiting: %v %s", isErr, text)
	}
	for _, want := range []string{"*" + rowan + "* is *" + actions.StateWaitingForCustomer + "*", "❌ live-model-configs (runtime): default-model-config: Accepted=False", openCustomerActions, "kagent-anthropic-key"} {
		if !strings.Contains(w.Report, want) {
			t.Errorf("the report lacks %q:\n%s", want, w.Report)
		}
	}
	if strings.Contains(w.Report, customerActionsDone) {
		t.Errorf("the open action listed done:\n%s", w.Report)
	}
	if th := thread(t, st); len(th) != 2 || th[1] != w.Report {
		t.Fatalf("the thread: %q", th)
	}
	if _, text, isErr := mergeCall(t, aliceC, a.Name); !isErr || !strings.Contains(text, "waits for the customer") {
		t.Fatalf("merge while waiting: %v %s", isErr, text)
	}
	li, _, _ := listInstallations(t, aliceC, map[string]any{tools.ArgInstallations: []any{rowan}})
	if r := find(t, li, rowan); r.Capabilities[0].State != installations.StateWaitingForCustomer {
		t.Fatalf("list_installations: %+v", r.Capabilities[0])
	}

	// The key is in; the gateway refuses the report: the state moves, the
	// answer says the thread was not told, the next call posts it.
	setAccepted(st.inst, statusTrue, "ok")
	st.gateway.setDown(true)
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled || w.Action.Status.Result.State != actions.StateEnabled || !strings.Contains(w.Message, "could not be told") || stageOf(w.Action, rowan).ReportedAt != nil {
		t.Fatalf("flipped with the gateway down: %v %s", isErr, text)
	}
	if len(thread(t, st)) != 2 {
		t.Fatal("a report landed while the gateway was down")
	}
	st.gateway.setDown(false)
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Report == "" || stageOf(w.Action, rowan).ReportedAt == nil {
		t.Fatalf("the re-post: %v %s", isErr, text)
	}
	if th := thread(t, st); len(th) != 3 || !strings.Contains(th[2], "*"+rowan+"* is *"+actions.StateEnabled+"*") || !strings.Contains(th[2], customerActionsDone) || strings.Contains(th[2], openCustomerActions) {
		t.Fatalf("the thread: %q", th)
	}
	if _, text, isErr := watchCall(t, admin, a.Name); isErr || len(thread(t, st)) != 3 {
		t.Fatalf("a further re-read posted again: %v %s", isErr, text)
	}
}

// verify_installation flips a stage waiting for the customer the same way:
// the action's result becomes enabled.
func TestVerifyInstallationFlipsWaitingToEnabled(t *testing.T) {
	st := newStack(t)
	a, aliceC := rolledOut(t, st)
	admin := adminLive(t, st)
	setAccepted(st.inst, statusFalse, modelKeyMissing)
	if w, text, isErr := watchCall(t, admin, a.Name); isErr || w.State != actions.StateWaitingForCustomer {
		t.Fatalf("waiting: %v %s", isErr, text)
	}
	if res := verifyLive(t, admin, rowan); res.State != installations.StateWaitingForCustomer {
		t.Fatalf("verify while waiting: %q", res.State)
	}
	setAccepted(st.inst, statusTrue, "ok")
	if res := verifyLive(t, admin, rowan); res.State != installations.StateEnabled {
		t.Fatalf("verify with the key in: %q", res.State)
	}
	got := getAction(t, aliceC, a.Name)
	if got.Status.State != actions.StateEnabled || got.Status.Result == nil || got.Status.Result.State != actions.StateEnabled || stageOf(&got, rowan).State != actions.StateEnabled {
		t.Fatalf("after the verify: %+v", got.Status)
	}
}

// A red probe that is not the customer's fails the action, naming it (the
// anonymous metadata probe and the live one read the same URL, so both are
// red); the
// report says so in the thread — and when the gateway no longer holds the
// review, the answer says the thread could not be told and the record
// stands. A failed action is over for the watch and the merge.
func TestWatchActionFailsNamingTheProbe(t *testing.T) {
	st := newStack(t)
	a, aliceC := rolledOut(t, st)
	admin := adminLive(t, st)
	text, isErr := call(t, aliceC, tools.ToolVerifyCapability, map[string]any{tools.ArgInstallation: rowan})
	var v verify.Result
	if isErr || json.Unmarshal([]byte(text), &v) != nil {
		t.Fatalf("verify rowan: %v %s", isErr, text)
	}
	u, err := url.Parse(dimension(t, feature(t, v, "tool-access"), edgeProbe).Probe.Requests[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	st.probes.answer(u.Host+u.Path, http.StatusNotFound)
	st.gateway.forget(a.Status.Approval.ReviewID)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateFailed || len(w.Red) != 2 || !strings.Contains(strings.Join(w.Red, "\n"), edgeProbe) || !strings.Contains(strings.Join(w.Red, "\n"), "404") ||
		w.Action.Status.State != actions.StateFailed || w.Action.Status.Result == nil || w.Action.Status.Result.State != actions.StateFailed || w.Action.Status.Rollout.FinishedAt == nil {
		t.Fatalf("failed: %v %s", isErr, text)
	}
	if msg := w.Action.Status.Result.Message; !strings.HasPrefix(msg, rowan+" failed: a probe is red: ") || !strings.Contains(msg, edgeProbe) || strings.Contains(msg, "stay open") {
		t.Fatalf("the result: %q", msg)
	}
	for _, want := range []string{"*" + rowan + "* is *" + actions.StateFailed + "*", "❌ " + edgeProbe + " (tool-access): ", "answered 404", "The action is failed."} {
		if !strings.Contains(w.Report, want) {
			t.Errorf("the report lacks %q:\n%s", want, w.Report)
		}
	}
	if !strings.Contains(w.Message, "could not be told") || !strings.Contains(w.Message, "no record of the review") || stageOf(w.Action, rowan).ReportedAt != nil {
		t.Fatalf("the gateway lost the review: %q", w.Message)
	}
	if p, ok := probeOnRecord(w.Action, rowan, edgeProbe); !ok || p.Result != string(verify.Drifted) || !strings.Contains(p.Message, "404") {
		t.Fatalf("the probe on record: %+v", p)
	}
	li, _, _ := listInstallations(t, aliceC, map[string]any{tools.ArgInstallations: []any{rowan}})
	if r := find(t, li, rowan); r.Capabilities[0].State != installations.StateFailed {
		t.Fatalf("list_installations: %+v", r.Capabilities[0])
	}
	// A failed stage is re-read: still red, the answer is failed with the
	// probe named; the report the gateway did not take is offered again.
	if w, text, isErr := watchCall(t, admin, a.Name); isErr || w.State != actions.StateFailed || w.Action.Status.State != actions.StateFailed || len(w.Red) == 0 || !strings.Contains(w.Report, "❌ "+edgeProbe) {
		t.Fatalf("watch a failed action: %v %s", isErr, text)
	}
	if _, text, isErr := mergeCall(t, aliceC, a.Name); !isErr || !strings.Contains(text, actions.StateFailed) {
		t.Fatalf("merge a failed action: %v %s", isErr, text)
	}
	assertNoLeak(t, "the server's log", st.logs.String())
}

// withoutMaxTokens takes M34's leaf out of rowan the way an action committed
// on the definition before M34 left it: the live values — the meta chart's
// ConfigMap and kagent's HelmRelease — lack
// kagent.providers.anthropic.config.maxTokens, which the definition of this
// version renders, and so do the values file on record and the one the
// merge wrote where record is true.
func withoutMaxTokens(t *testing.T, st *stack, a actions.Action, record bool) {
	t.Helper()
	const line = "        maxTokens: 32000\n"
	asOlderDefinition(t, st, a, record, func(content string) string { return strings.Replace(content, line, "", 1) })
	st.inst.edit(helmReleaseKind, fluxNamespace, "kagent", func(obj map[string]any) {
		config := obj["spec"].(map[string]any)["values"].(map[string]any)["providers"].(map[string]any)["anthropic"].(map[string]any)["config"].(map[string]any)
		delete(config, "maxTokens")
	})
}

// asOlderDefinition has rowan's values file read as edit leaves it: in the
// meta chart's values ConfigMap, and — where record is true — on record and
// in the commit the merge wrote, as an action committed on an older
// definition wrote it.
func asOlderDefinition(t *testing.T, st *stack, a actions.Action, record bool, edit func(string) string) {
	t.Helper()
	path := "installations/" + rowan + "/apps/" + a.Spec.Capability + "/" + valuesFileKey + ".patch"
	found := false
	for _, pr := range a.Status.PullRequests {
		content, ok := st.ghs.file(pr.Repository, path)
		if !ok {
			continue
		}
		older := edit(content)
		if older == content {
			t.Fatalf("the edit changes nothing of %s:%s", pr.Repository, path)
		}
		if record {
			st.ghs.addFiles(pr.Repository, map[string]string{path: older})
			st.ghs.rewriteAt(pr.Repository, cmp.Or(pr.MergeCommit, pr.HeadSHA), path, older)
		}
		st.inst.edit("ConfigMap", fluxNamespace, konfiguration, func(obj map[string]any) {
			obj["data"].(map[string]any)[valuesFileKey] = older
		})
		found = true
	}
	if !found {
		t.Fatalf("no repository of action %s holds %s", a.Name, path)
	}
}

// A definition released between the action's commit and its watch renders a
// leaf the commit never wrote (M34: kagent's maxTokens): the installation
// lacks it as the record does, and the watch judges the rollout by what the
// action committed — the stage is enabled, the leaf in the report as a
// planned change of the newer definition, never red — while verify_capability
// and verify_installation give the one difference one mark, planned, on the
// record and on the live half alike.
func TestWatchActionReadsALaterMigrationAsPlanned(t *testing.T) {
	const leaf, tag = "kagent.providers.anthropic.config.maxTokens", "M34"
	st := newStack(t)
	a, aliceC := rolledOut(t, st)
	admin := adminLive(t, st)
	withoutMaxTokens(t, st, a, true)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateEnabled || len(w.Red) != 0 || len(w.Planned) != 2 ||
		w.Action.Status.State != actions.StateEnabled || w.Action.Status.Result == nil || w.Action.Status.Result.State != actions.StateEnabled {
		t.Fatalf("enabled with the planned leaf: %v %s", isErr, text)
	}
	for _, p := range w.Planned {
		if !strings.Contains(p, "newer definition, not this action's: Added:") || !strings.Contains(p, tag) {
			t.Errorf("the planned dimension: %q", p)
		}
	}
	if w.Verify.Summary[verify.Planned] != 2 || w.Verify.Summary[verify.Drifted] != 0 {
		t.Errorf("the live result: %v", w.Verify.Summary)
	}
	for _, want := range []string{"*" + rowan + "* is *" + actions.StateEnabled + "*", "🔵 " + liveDrift + " (runtime): newer definition, not this action's: Added:", "🔵 live-kagent-provider-values (runtime): ", tag, "Done: the action is enabled."} {
		if !strings.Contains(w.Report, want) {
			t.Errorf("the report lacks %q:\n%s", want, w.Report)
		}
	}
	if strings.Contains(w.Report, "❌") {
		t.Errorf("the report is red:\n%s", w.Report)
	}
	if p, ok := probeOnRecord(w.Action, rowan, liveDrift); !ok || p.Result != string(verify.Planned) || !strings.Contains(p.Message, "1 planned change(s): Added:") || !strings.Contains(p.Message, tag) {
		t.Errorf("the probe on record: %+v", p)
	}

	text, isErr = call(t, aliceC, tools.ToolVerifyCapability, map[string]any{tools.ArgInstallation: rowan})
	var repo verify.Result
	if isErr || json.Unmarshal([]byte(text), &repo) != nil {
		t.Fatalf("verify rowan: %v %s", isErr, text)
	}
	live := verifyLive(t, admin, rowan)
	merged := verify.Merge(repo, live)
	if merged.State != installations.StateEnabled || merged.Summary[verify.Drifted] != 0 || merged.Summary[verify.Planned] != 3 {
		t.Errorf("merged: %q %v", merged.State, merged.Summary)
	}
	for _, id := range []string{"kagent-providers", liveDrift, "live-kagent-provider-values"} {
		d := anyDimension(t, merged, id)
		if d.Mark != verify.Planned || len(d.Differences) != 1 || d.Differences[0].Path != leaf || !strings.Contains(d.Differences[0].Planned, tag) || d.Differences[0].Rendered != "32000" {
			t.Errorf("%s: %+v", id, d)
		}
	}
	li, _, _ := listInstallations(t, aliceC, map[string]any{tools.ArgInstallations: []any{rowan}})
	if r := find(t, li, rowan); r.Capabilities[0].State != installations.StateEnabled {
		t.Fatalf("list_installations: %+v", r.Capabilities[0])
	}
}

// An entry a newer definition adds to a comma-joined list (M5: kagent in
// oidc-extra-audience) reads planned on the list's one leaf: the merge wrote
// the list without it, the installation runs that list, and the stage is
// enabled — the leaf the merge wrote holds the live value.
func TestWatchActionReadsALaterEntryOfAJoinedListAsPlanned(t *testing.T) {
	st := newStack(t)
	a, _ := rolledOut(t, st)
	admin := adminLive(t, st)
	withoutKagent := func(s string) string { return strings.Replace(s, ",kagent", "", 1) }
	asOlderDefinition(t, st, a, true, func(content string) string {
		lines := strings.Split(content, "\n")
		for i, line := range lines {
			if strings.Contains(line, "oidc-extra-audience: ") {
				lines[i] = withoutKagent(line)
			}
		}
		return strings.Join(lines, "\n")
	})
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled || w.Verify.Summary[verify.Planned] == 0 {
		t.Fatalf("the list the merge wrote: %v %s", isErr, text)
	}
}

// A leaf a newer definition plans to change reads planned in the drift
// check whether the action wrote it or not; the merge wrote it here, so
// values that lack it are not the merged ones (giantswarm-platform-manager
// #936, item 1): the stage waits for them, never enabled on the planned
// mark alone.
func TestWatchActionWaitsForAPlannedLeafTheMergeWrote(t *testing.T) {
	st := newStack(t)
	a, _ := rolledOut(t, st)
	admin := adminLive(t, st)
	withoutMaxTokens(t, st, a, false)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateRollingOut || w.Action.Status.State != actions.StateRollingOut || w.Verify.Summary[verify.Planned] == 0 {
		t.Fatalf("the merged leaf missing live: %v %s", isErr, text)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, "and the values it reads are not the merged ones yet") {
		t.Fatalf("the stage's message: %q", msg)
	}
}

// A HelmRelease whose upgrade Flux gave up on — Helm's wait timed out on a
// pod that never started, Released=False, the release rolled back — will
// not become Ready on its own: the watch fails the stage on the release's
// probe, naming Flux's verdict, instead of reading it rolling out for good.
// The release upgraded and Ready again, the re-read recovers the stage.
func TestWatchActionFailsAReleaseFluxGaveUpOn(t *testing.T) {
	const upgradeFailed = "Helm upgrade failed for release agent-platform/agent-platform with chart agent-platform@4.44.1: context deadline exceeded"
	st := newStack(t)
	a, _ := rolledOut(t, st)
	admin := adminLive(t, st)
	conditions := func(ready, readyMessage, released, releasedReason, releasedMessage string) {
		st.inst.edit(helmReleaseKind, fluxNamespace, platformRelease, func(obj map[string]any) {
			obj[statusKey].(map[string]any)[conditionsKey] = []any{
				map[string]any{typeKey: "Ready", statusKey: ready, message: readyMessage},
				map[string]any{typeKey: "Released", statusKey: released, "reason": releasedReason, message: releasedMessage},
			}
		})
	}
	conditions(statusFalse, "Helm rollback to previous release agent-platform/agent-platform.v3 succeeded", statusFalse, "UpgradeFailed", upgradeFailed)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.Ready || w.State != actions.StateFailed || w.Action.Status.State != actions.StateFailed || w.Action.Status.Result == nil ||
		!strings.Contains(strings.Join(w.Red, "\n"), "Released=False (UpgradeFailed): "+upgradeFailed) {
		t.Fatalf("the failed release: %v %s", isErr, text)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.HasPrefix(msg, "a probe is red: ") || !strings.Contains(msg, platformRelease) {
		t.Fatalf("the stage names the release: %q", msg)
	}
	conditions(statusTrue, "Helm upgrade succeeded", statusTrue, "UpgradeSucceeded", "upgraded")
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled || !strings.Contains(w.Report, "Recovered: the stage had failed (a probe is red: ") {
		t.Fatalf("the recovery: %v %s", isErr, text)
	}
}

// configsMerge is the merge commit of stage installation's pull request on
// its configs repository, as the action records it.
func configsMerge(t *testing.T, a *actions.Action, installation string) (actions.PullRequest, string) {
	t.Helper()
	for _, k := range a.StagePullRequests(installation) {
		if pr := a.Status.PullRequests[k]; strings.HasSuffix(pr.Repository, "-configs") {
			return pr, cmp.Or(pr.MergeCommit, pr.HeadSHA)
		}
	}
	t.Fatalf("%s has no configs pull request", installation)
	return actions.PullRequest{}, ""
}

// Every HelmRelease Ready is not yet the merged change (giantswarm-platform-
// manager#888): after the merge the releases stay Ready on the values from
// before until Flux reconciles them. The watch keeps the stage rolling out,
// naming what it waits for, while the Konfiguration has not applied a commit
// that contains the merge, and while the meta chart's release runs a release
// from before the merge or one with the values from before it (a chart-only
// upgrade); a release with the merged values carries it to enabled.
func TestWatchActionWaitsForFluxToApplyTheMerge(t *testing.T) {
	st := newStack(t)
	a, aliceC := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	pr, merge := configsMerge(t, &a, rowan)
	release := helmReleaseKind + " " + fluxNamespace + "/" + platformRelease
	rollingOut := func(step string, want ...string) {
		t.Helper()
		w, text, isErr := watchCall(t, admin, a.Name)
		if isErr || !w.Ready || w.State != actions.StateRollingOut || w.Action.Status.State != actions.StateRollingOut || w.Report != "" {
			t.Fatalf("%s: %v %s", step, isErr, text)
		}
		msg := stageOf(w.Action, rowan).Message
		for _, s := range want {
			if !strings.Contains(msg, s) {
				t.Errorf("%s: the stage's message lacks %q: %q", step, s, msg)
			}
		}
	}

	// Every object Ready, Flux on the commit before the merge.
	behind := st.ghs.parentOf(pr.Repository, merge)
	rollingOut("before Flux",
		fmt.Sprintf("Konfiguration %s/%s applied %s, not yet %s#%d's merge %s", fluxNamespace, konfiguration, behind[:12], pr.Repository, pr.Number, merge[:12]),
		release+" runs release v10, deployed at 2026-09-23T15:00:00Z, before "+fmt.Sprintf("%s#%d's merge", pr.Repository, pr.Number))
	if _, text, isErr := mergeCall(t, aliceC, a.Name); !isErr || !strings.Contains(text, rowan+" is "+actions.StateRollingOut) {
		t.Fatalf("merge before the merged revision runs: %v %s", isErr, text)
	}

	// The Konfiguration on a commit after the merge, the release not
	// reconciled yet: the release is what the stage waits for.
	later := st.ghs.commitByHand(pr.Repository, "README.md", "a later change\n")
	st.inst.applyConfigs(fluxNamespace, konfiguration, later)
	rollingOut("the Konfiguration applied", release+" runs release v10")
	if got := getAction(t, aliceC, a.Name); strings.Contains(stageOf(&got, rowan).Message, "Konfiguration") {
		t.Errorf("the Konfiguration on a later commit is still waited for: %q", stageOf(&got, rowan).Message)
	}

	// Two releases after the merge with the values from before: Flux's
	// history keeps v12 and v11 alone, and the stage's record of v10, the
	// release that ran at the merge, still tells the values are old.
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	rollingOut("two chart-only releases", release+" runs release v12 with the values of release v10 from before")

	st.inst.release(fluxNamespace, platformRelease, valuesMerged)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled || w.Report == "" {
		t.Fatalf("the merged values released: %v %s", isErr, text)
	}
}

// A release history that keeps no release from before the merge proves
// nothing: two chart-only upgrades after the merge, before any watch, leave
// Flux's history with v12 and v11 alone, both on the values from before, and
// no release that ran at the merge is on record. The stage stays rolling
// out, saying what is not known — even once a release with other values
// runs, since nothing tells what it is compared with.
func TestWatchActionNeedsTheReleaseThatRanAtTheMerge(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	_, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	unknown := helmReleaseKind + " " + fluxNamespace + "/" + platformRelease + " runs release v%d since "
	for _, step := range []struct {
		name    string
		digest  string
		version int
	}{{"two chart-only releases", "", 12}, {"a release with other values", valuesMerged, 13}} {
		if step.digest != "" {
			st.inst.release(fluxNamespace, platformRelease, step.digest)
		}
		w, text, isErr := watchCall(t, admin, a.Name)
		if isErr || !w.Ready || w.State != actions.StateRollingOut || w.Action.Status.State != actions.StateRollingOut {
			t.Fatalf("%s: %v %s", step.name, isErr, text)
		}
		if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, fmt.Sprintf(unknown, step.version)) || !strings.Contains(msg, "neither in its history nor on record") {
			t.Fatalf("%s: the stage's message: %q", step.name, msg)
		}
	}
}

// The release that ran at the merge is recorded on the first read after the
// merge, Ready or not: a meta chart release not Ready yet, then two releases
// with the values from before that leave Flux's history without it — the
// record still tells their values are old.
func TestWatchActionRecordsTheReleaseThatRanAtTheMergeWhileNotReady(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	setReady(st.inst, platformRelease, statusFalse, "upgrading", "4.44.1")
	if w, text, isErr := watchCall(t, admin, a.Name); isErr || w.Ready || w.State != actions.StateRollingOut {
		t.Fatalf("not Ready: %v %s", isErr, text)
	}
	_, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	setReady(st.inst, platformRelease, statusTrue, "upgraded", "4.50.0")
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateRollingOut {
		t.Fatalf("two chart-only releases: %v %s", isErr, text)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, "runs release v12 with the values of release v10 from before") {
		t.Fatalf("the stage's message: %q", msg)
	}
}

// Flux's release times are whole seconds: a release with other values in
// the merge's own second ran before Flux could apply the merge, and proves
// nothing.
func TestWatchActionCountsAReleaseInTheMergesSecondBeforeIt(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	pr, merge := configsMerge(t, &a, rowan)
	if pr.MergedAt == nil {
		t.Fatalf("%s#%d records no merge time", pr.Repository, pr.Number)
	}
	st.inst.releaseAt(fluxNamespace, platformRelease, valuesMerged, pr.MergedAt.Truncate(time.Second))
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateRollingOut {
		t.Fatalf("a release in the merge's second: %v %s", isErr, text)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, "runs release v11, deployed at "+pr.MergedAt.UTC().Truncate(time.Second).Format(time.RFC3339)+", before") {
		t.Fatalf("the stage's message: %q", msg)
	}
}

// An enablement that brings the meta chart's HelmRelease for the first time:
// before the merge there is no HelmRelease, so no release ran at the merge.
// The stage waits while the HelmRelease is missing, and is enabled once Flux
// created it and its release v1 runs with the values the ConfigMap it reads
// holds: the merged ones.
func TestWatchActionProvesAFirstInstallByItsFirstRelease(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	hr := st.inst.take(helmReleaseKind, fluxNamespace, platformRelease)
	if w, text, isErr := watchCall(t, admin, a.Name); isErr || w.Ready || w.State != actions.StateRollingOut {
		t.Fatalf("no HelmRelease yet: %v %s", isErr, text)
	}
	_, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.install(hr, valuesMerged)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("the first release: %v %s", isErr, text)
	}
}

// A first install whose values ConfigMap does not hold the merged values
// yet: v1 runs, and the drift check finds the values it reads are not the
// merged ones. The stage waits for them instead of failing on the drift.
func TestWatchActionWaitsForAFirstInstallsMergedValues(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	hr := st.inst.take(helmReleaseKind, fluxNamespace, platformRelease)
	_, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.staleValues(t, fluxNamespace)
	st.inst.install(hr, valuesBefore)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateRollingOut || w.Action.Status.State != actions.StateRollingOut {
		t.Fatalf("a first install of other values: %v %s", isErr, text)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, "runs release v1, its first since the merge, and the values it reads are not the merged ones yet") {
		t.Fatalf("the stage's message: %q", msg)
	}
}

// A first install whose values ConfigMap the person may not read: what is not
// read is not checked, so the stage stays rolling out past the bound, never
// failed on it.
func TestWatchActionKeepsAnUnreadFirstInstallRollingOut(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	hr := st.inst.take(helmReleaseKind, fluxNamespace, platformRelease)
	_, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.install(hr, valuesMerged)
	st.inst.forbid("ConfigMap", fluxNamespace, platformValuesConfigMap)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateRollingOut || !strings.Contains(stageOf(w.Action, rowan).Message, "the values "+helmReleaseKind+" "+fluxNamespace+"/"+platformRelease+" reads not read") {
		t.Fatalf("the values not read: %v %s", isErr, text)
	}
	status := w.Action.Status
	hourAgo := time.Now().Add(-time.Hour)
	for k := range status.PullRequests {
		status.PullRequests[k].MergedAt = &hourAgo
	}
	if _, err := actions.New(st.dyn, actionsNamespace).UpdateStatus(t.Context(), w.Action, status); err != nil {
		t.Fatal(err)
	}
	if w, text, isErr = watchCall(t, admin, a.Name); isErr || w.State != actions.StateRollingOut || w.Action.Status.State != actions.StateRollingOut {
		t.Fatalf("past the bound: %v %s", isErr, text)
	}
}

// A first install whose v1 failed and whose upgrade to v2 runs: the history
// keeps the failed v1, since no release before it ran, and the stage is
// enabled — v1's own status is not asked.
func TestWatchActionProvesAFirstInstallWhoseV1Failed(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	hr := st.inst.take(helmReleaseKind, fluxNamespace, platformRelease)
	_, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.install(hr, valuesMerged)
	st.inst.releaseAt(fluxNamespace, platformRelease, valuesMerged, time.Now().Add(2*time.Second))
	st.inst.failRelease(fluxNamespace, platformRelease, 1)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("a failed v1, then v2: %v %s", isErr, text)
	}
}

// A first install whose values ConfigMap the manager that owns its data
// changed afterwards in its metadata alone — konfigure rewrites its revision
// label on every commit of the configs repository: v1 runs the merged
// values, and the stage is enabled.
func TestWatchActionProvesAFirstInstallAfterAMetadataChange(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	hr := st.inst.take(helmReleaseKind, fluxNamespace, platformRelease)
	_, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.install(hr, valuesMerged)
	st.inst.relabelValues(fluxNamespace, time.Now().Add(3*time.Second))
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("a first install, then a label: %v %s", isErr, text)
	}
}

// A HelmRelease older than the merge whose release Flux uninstalled and
// installed again after it: Helm counts from v1 again and Flux clears the
// history at the install, so the history keeps no release from before the
// merge. A release ran at the merge all the same: its values are not known,
// and the stage is not proven.
func TestWatchActionTakesNoReinstallForAFirstInstall(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	_, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.reinstall(fluxNamespace, platformRelease, valuesBefore)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateRollingOut {
		t.Fatalf("a reinstall: %v %s", isErr, text)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, "runs release v1 since ") || !strings.Contains(msg, "neither in its history nor on record") {
		t.Fatalf("the stage's message: %q", msg)
	}
}

// A HelmRelease created after the merge whose history keeps no release v1:
// it took over a Helm release that ran at the merge (Flux clears the history
// and upgrades a release it does not manage yet), or Flux truncated its
// history. Its object is new, but a release may have run at the merge: the
// stage is not proven.
func TestWatchActionTakesNoTruncatedHistoryForAFirstInstall(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	_, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	at := time.Now().Add(time.Second)
	st.inst.recreate(fluxNamespace, platformRelease, at)
	st.inst.releaseVersion(fluxNamespace, platformRelease, valuesBefore, 11, at)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateRollingOut {
		t.Fatalf("a history without v1: %v %s", isErr, text)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, "runs release v11 since ") || !strings.Contains(msg, "neither in its history nor on record") {
		t.Fatalf("the stage's message: %q", msg)
	}
}

// A merge that rewrites the values file with the values it had — a comment,
// the layout — composes the same values, and Flux runs no release for it:
// the stage asks no new release of the meta chart's HelmRelease and is
// enabled once the Konfiguration applied the merge.
func TestWatchActionAsksNoReleaseOfAMergeThatKeepsTheValues(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	pr, merge := configsMerge(t, &a, rowan)
	path := "installations/" + rowan + "/apps/" + installations.AgentPlatform + "/" + valuesFileKey + ".patch"
	after := st.ghs.fileAt(pr.Repository, merge, path)
	if after == "" {
		t.Fatalf("the merge wrote no %s", path)
	}
	st.ghs.rewriteBefore(pr.Repository, merge, path, "# the values before the merge, as the merge left them\n"+after)
	fluxBehind(t, st, st.inst, a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("the values kept: %v %s", isErr, text)
	}
}

// carryTheValuesRead has the newest release of the meta chart's HelmRelease
// run with the values it reads now: its configDigest is the one
// helm-controller records for them, composed and digested as Flux does.
func carryTheValuesRead(t *testing.T, inst *fakeInstallation) {
	t.Helper()
	hr, ok := inst.get(helmReleaseKind, fluxNamespace, platformRelease)
	if !ok {
		t.Fatalf("no HelmRelease %s/%s", fluxNamespace, platformRelease)
	}
	cm, ok := inst.get("ConfigMap", fluxNamespace, "agent-platform-konfiguration")
	if !ok {
		t.Fatal("no values ConfigMap")
	}
	raw, _ := cm[dataKey].(map[string]any)[valuesFileKey].(string)
	values, err := common.ReadValues([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	inline, _ := hr[specKey].(map[string]any)["values"].(map[string]any)
	// The fake holds Go values; Flux reads the object as JSON.
	b, err := json.Marshal(inline)
	if err != nil {
		t.Fatal(err)
	}
	inline = nil
	if err := json.Unmarshal(b, &inline); err != nil {
		t.Fatal(err)
	}
	carried := chartutil.DigestValues(digest.Canonical, chartutil.MergeMaps(values, inline)).String()
	inst.edit(helmReleaseKind, fluxNamespace, platformRelease, func(obj map[string]any) {
		var newest map[string]any
		for _, h := range obj[statusKey].(map[string]any)["history"].([]any) {
			if entry := h.(map[string]any); newest == nil || entry["version"].(int) > newest["version"].(int) {
				newest = entry
			}
		}
		newest["configDigest"] = carried
	})
}

// A merge that changes the values file but not the values the HelmRelease
// composes from it — an override the configs' defaults now set the same way
// — runs no Helm release either: helm-controller finds the release that ran
// at the merge in sync with the values. The stage waits for the Konfiguration
// to apply the merge, then is enabled on the release from before it.
func TestWatchActionAsksNoReleaseOfAMergeTheRunningReleaseCarries(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	pr, merge := configsMerge(t, &a, rowan)
	carryTheValuesRead(t, st.inst)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateRollingOut {
		t.Fatalf("before Flux applied the merge: %v %s", isErr, text)
	}
	behind := st.ghs.parentOf(pr.Repository, merge)
	if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, fmt.Sprintf("Konfiguration %s/%s applied %s", fluxNamespace, konfiguration, behind[:12])) {
		t.Fatalf("the stage's message: %q", msg)
	}

	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("the merge applied, the release in sync: %v %s", isErr, text)
	}
}

// The meta chart's HelmRelease as konfigure's Flux renders it: its values
// from the ConfigMap and from an optional Secret, whose values the person may
// not read. konfigureSecret is that Secret.
const (
	konfigureSecret = "agent-platform-konfiguration"
	kindSecret      = "Secret"
	managerKey      = "manager"
	operationKey    = "operation"
)

// readTheKonfigureSecret has the meta chart's HelmRelease read konfigure's
// Secret too, as it does on an installation, and leaves it no larger than it
// is there: its managed fields helm-controller's write of the status alone,
// at written, and no last-applied configuration. helm-controller's last check
// composed the values of the newest release (lastAttemptedConfigDigest).
func readTheKonfigureSecret(t *testing.T, inst *fakeInstallation, written string) {
	t.Helper()
	inst.put(kindSecret, fluxNamespace, konfigureSecret, map[string]any{dataKey: map[string]any{"secret-values.yaml": "********"}})
	inst.edit(helmReleaseKind, fluxNamespace, platformRelease, func(obj map[string]any) {
		spec := obj[specKey].(map[string]any)
		spec["valuesFrom"] = append(spec["valuesFrom"].([]any), map[string]any{kindKey: kindSecret, nameKey: konfigureSecret, "valuesKey": "secret-values.yaml", "optional": true})
		meta := obj[metadataKey].(map[string]any)
		delete(meta, "annotations")
		meta[managedFieldsKey] = []any{map[string]any{managerKey: "helm-controller", operationKey: "Update", "subresource": statusKey, "time": written}}
		status := obj[statusKey].(map[string]any)
		status["lastAttemptedConfigDigest"] = newestRelease(obj)["configDigest"]
	})
}

// newestRelease is the newest entry of a HelmRelease's history.
func newestRelease(obj map[string]any) map[string]any {
	var newest map[string]any
	for _, h := range obj[statusKey].(map[string]any)["history"].([]any) {
		if entry := h.(map[string]any); newest == nil || entry["version"].(int) > newest["version"].(int) {
			newest = entry
		}
	}
	return newest
}

// fluxCheckedAt has helm-controller finish another check of the meta chart's
// HelmRelease at written, composing values of digest: it writes the status,
// which leaves it as it was but the composed digest.
func fluxCheckedAt(inst *fakeInstallation, written, digest string) {
	inst.edit(helmReleaseKind, fluxNamespace, platformRelease, func(obj map[string]any) {
		obj[metadataKey].(map[string]any)[managedFieldsKey].([]any)[0].(map[string]any)["time"] = written
		obj[statusKey].(map[string]any)["lastAttemptedConfigDigest"] = digest
	})
}

// fluxInSyncStage is a stage whose merge changed the values file but not the
// values the meta chart's HelmRelease composes, the HelmRelease reading
// konfigure's Secret, the Konfiguration on the merge: the release from before
// the merge runs, and helm-controller's last check, at 10:00:00, found it in
// sync.
func fluxInSyncStage(t *testing.T) (*stack, actions.Action, *client.Client) {
	t.Helper()
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	_, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	readTheKonfigureSecret(t, st.inst, "2026-12-15T10:00:00Z")
	return st, a, admin
}

// watchRollingOut watches a's stage of rowan and wants it rolling out on
// the release from before the merge.
func watchRollingOut(t *testing.T, admin *client.Client, a actions.Action, step string) actions.Action {
	t.Helper()
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateRollingOut {
		t.Fatalf("%s: %v %s", step, isErr, text)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, helmReleaseKind+" "+fluxNamespace+"/"+platformRelease+" runs release v10") {
		t.Fatalf("%s: the stage's message: %q", step, msg)
	}
	return *w.Action
}

// A merge that leaves the values the HelmRelease composes as they were runs
// no release, and where the HelmRelease reads a Secret its values cannot be
// composed as the person. helm-controller's own check proves it: the first
// watch records its last finished check, and once a later check has finished
// (so started after that watch) with the values sources at the same
// versions and the newest release in sync, the stage is enabled.
func TestWatchActionProvesAMergeFluxFindsInSync(t *testing.T) {
	st, a, admin := fluxInSyncStage(t)
	got := watchRollingOut(t, admin, a, "the first watch")
	if seen := stageOf(&got, rowan).FluxChecks; len(seen) != 1 || seen[0].Written != "2026-12-15T10:00:00Z" || !strings.Contains(seen[0].Sources, "Secret/"+konfigureSecret+"=") {
		t.Fatalf("the check on record: %+v", seen)
	}
	watchRollingOut(t, admin, a, "no later check")

	fluxCheckedAt(st.inst, "2026-12-15T10:10:00Z", valuesBefore)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("a later check in sync: %v %s", isErr, text)
	}
}

// Nothing but a later check that composed the values the sources hold now
// and found the release in sync proves the merge: a source written after the
// check on record, a status written by anything but such a check, a check
// under way, a check that found other values, or the HelmRelease's spec
// changed each keep the stage rolling out; a source written records the
// check of the next watch instead, which a later check then proves.
func TestWatchActionTakesOnlyALaterInSyncFluxCheck(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(inst *fakeInstallation)
		// unreconciled says the watch stops before the release: Flux has not
		// reconciled the HelmRelease's last spec change.
		unreconciled bool
	}{
		{"the Secret written", func(inst *fakeInstallation) {
			inst.edit(kindSecret, fluxNamespace, konfigureSecret, func(map[string]any) {})
			fluxCheckedAt(inst, "2026-12-15T10:10:00Z", valuesBefore)
		}, false},
		{"the ConfigMap written", func(inst *fakeInstallation) {
			inst.edit("ConfigMap", fluxNamespace, "agent-platform-konfiguration", func(map[string]any) {})
			fluxCheckedAt(inst, "2026-12-15T10:10:00Z", valuesBefore)
		}, false},
		{"a status write that is no check", func(inst *fakeInstallation) {
			fluxCheckedAt(inst, "2026-12-15T10:10:00Z", valuesBefore)
			inst.edit(helmReleaseKind, fluxNamespace, platformRelease, func(obj map[string]any) {
				obj[statusKey].(map[string]any)["lastHandledReconcileAt"] = "2026-12-15T10:09:00Z"
			})
		}, false},
		{"a check under way", func(inst *fakeInstallation) {
			fluxCheckedAt(inst, "2026-12-15T10:10:00Z", valuesBefore)
			inst.edit(helmReleaseKind, fluxNamespace, platformRelease, func(obj map[string]any) {
				status := obj[statusKey].(map[string]any)
				status[conditionsKey] = append(status[conditionsKey].([]any), map[string]any{typeKey: "Reconciling", statusKey: statusTrue, message: "Fulfilling prerequisites"})
			})
		}, false},
		{"a check that found other values", func(inst *fakeInstallation) {
			fluxCheckedAt(inst, "2026-12-15T10:10:00Z", valuesMerged)
		}, false},
		{"the spec changed", func(inst *fakeInstallation) {
			fluxCheckedAt(inst, "2026-12-15T10:10:00Z", valuesBefore)
			inst.edit(helmReleaseKind, fluxNamespace, platformRelease, func(obj map[string]any) {
				meta := obj[metadataKey].(map[string]any)
				meta[generationKey] = meta[generationKey].(int) + 1
			})
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, a, admin := fluxInSyncStage(t)
			watchRollingOut(t, admin, a, "the first watch")
			c.change(st.inst)
			if !c.unreconciled {
				watchRollingOut(t, admin, a, c.name)
				return
			}
			w, text, isErr := watchCall(t, admin, a.Name)
			if isErr || w.State != actions.StateRollingOut || !strings.Contains(stageOf(w.Action, rowan).Message, "has not reconciled the last change of the spec") {
				t.Fatalf("%s: %v %s", c.name, isErr, text)
			}
		})
	}
}

// A values source written after the check on record makes the next watch
// record the check it finds, with the sources' new versions: a check after
// that one proves the merge.
func TestWatchActionRecordsTheFluxCheckAgainAfterASourceWrite(t *testing.T) {
	st, a, admin := fluxInSyncStage(t)
	watchRollingOut(t, admin, a, "the first watch")
	st.inst.edit(kindSecret, fluxNamespace, konfigureSecret, func(map[string]any) {})
	fluxCheckedAt(st.inst, "2026-12-15T10:10:00Z", valuesBefore)
	got := watchRollingOut(t, admin, a, "the Secret written")
	if seen := stageOf(&got, rowan).FluxChecks; len(seen) != 1 || seen[0].Written != "2026-12-15T10:10:00Z" {
		t.Fatalf("the check on record: %+v", seen)
	}
	fluxCheckedAt(st.inst, "2026-12-15T10:20:00Z", valuesBefore)
	if w, text, isErr := watchCall(t, admin, a.Name); isErr || w.State != actions.StateEnabled {
		t.Fatalf("a check after the one recorded again: %v %s", isErr, text)
	}
}

// A merge Flux never applies does not keep the stage rolling out for good:
// past the bound after the last merge, the stage fails on what it waits for,
// as on a release Flux gave up on, the report naming it; the re-read once
// Flux applied the merge recovers it.
func TestWatchActionFailsAMergeFluxNeverApplies(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateRollingOut {
		t.Fatalf("within the bound: %v %s", isErr, text)
	}
	status := w.Action.Status
	hourAgo := time.Now().Add(-time.Hour)
	for k := range status.PullRequests {
		status.PullRequests[k].MergedAt = &hourAgo
	}
	if _, err := actions.New(st.dyn, actionsNamespace).UpdateStatus(t.Context(), w.Action, status); err != nil {
		t.Fatal(err)
	}

	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateFailed || w.Action.Status.State != actions.StateFailed || len(w.Red) != 2 {
		t.Fatalf("past the bound: %v %s", isErr, text)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.HasPrefix(msg, "a probe is red: the installation is not proven to run the merged revision 30m0s after the last merge: Konfiguration ") {
		t.Fatalf("the stage's message: %q", msg)
	}
	if !strings.Contains(w.Report, "❌ not yet on the merged revision: Konfiguration "+fluxNamespace+"/"+konfiguration) || !strings.Contains(w.Report, "❌ not yet on the merged revision: "+helmReleaseKind+" "+fluxNamespace+"/"+platformRelease) {
		t.Fatalf("the report:\n%s", w.Report)
	}

	fluxApplied(st.inst, *w.Action, rowan)
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled || !strings.Contains(w.Report, "Recovered: the stage had failed (a probe is red: the installation is not proven to run the merged revision") {
		t.Fatalf("Flux applied the merge: %v %s", isErr, text)
	}
}

// pastTheBound puts the merges of action a's pull requests an hour back on
// its record: the stage's last merge longer ago than the rollout's bound.
func pastTheBound(t *testing.T, st *stack, a *actions.Action) {
	t.Helper()
	status := a.Status
	status.PullRequests = slices.Clone(status.PullRequests)
	hourAgo := time.Now().Add(-time.Hour)
	for k := range status.PullRequests {
		status.PullRequests[k].MergedAt = &hourAgo
	}
	if _, err := actions.New(st.dyn, actionsNamespace).UpdateStatus(t.Context(), a, status); err != nil {
		t.Fatal(err)
	}
}

// storedAction is action name as the cluster stores it, read without GitHub.
func storedAction(t *testing.T, st *stack, name string) *actions.Action {
	t.Helper()
	a, err := actions.New(st.dyn, actionsNamespace).Get(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// A Konfiguration on a commit GitHub does not know (giantswarm-platform-
// manager#936, item 2) is read, not a failed read: the merge commit is
// readable as the person, so the comparison's 404 is the applied commit's.
// The stage waits naming the commit and fails on it past the bound; a
// transient GitHub error on the way answers "call again" and is not counted,
// past the bound too.
func TestWatchActionCountsACommitGitHubDoesNotKnow(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	pr, merge := configsMerge(t, &a, rowan)
	unknown := strings.Repeat("ab", 20)
	st.inst.applyConfigs(fluxNamespace, konfiguration, unknown)
	waits := fmt.Sprintf("Konfiguration %s/%s applied %s, a commit GitHub cannot compare on %s with %s#%d's merge %s", fluxNamespace, konfiguration, unknown[:12], pr.Repository, pr.Repository, pr.Number, merge[:12])

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateRollingOut || !strings.Contains(stageOf(w.Action, rowan).Message, waits) {
		t.Fatalf("within the bound: %v %s", isErr, text)
	}
	pastTheBound(t, st, w.Action)

	st.ghs.failCompare(pr.Repository, true)
	if _, text, isErr := watchCall(t, admin, a.Name); !isErr || !strings.Contains(text, "call again") {
		t.Fatalf("a transient error past the bound: %v %s", isErr, text)
	}
	if got := storedAction(t, st, a.Name); got.Status.State != actions.StateRollingOut || stageOf(got, rowan).State != actions.StateRollingOut {
		t.Fatalf("a transient error was counted: %s, stage %+v", got.Status.State, stageOf(got, rowan))
	}
	st.ghs.failCompare(pr.Repository, false)

	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateFailed || w.Action.Status.State != actions.StateFailed {
		t.Fatalf("past the bound: %v %s", isErr, text)
	}
	if msg := stageOf(w.Action, rowan).Message; !strings.HasPrefix(msg, "a probe is red: the installation is not proven to run the merged revision 30m0s after the last merge: ") || !strings.Contains(msg, waits) {
		t.Fatalf("the stage's message: %q", msg)
	}
}

// A repository the person may not read answers 404 to every read, the merge
// commit's too (giantswarm-platform-manager#936, item 2): the merge is read
// first, so the 404 is not taken for a commit GitHub does not know. Nothing
// is decided and nothing counted — past the bound the stage stays rolling
// out, never failed.
func TestWatchActionCountsNothingTheConfigsRepositoryHidesFromThePerson(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	pr, _ := configsMerge(t, &a, rowan)
	pastTheBound(t, st, &a)
	st.ghs.hide(pr.Repository)
	if _, text, isErr := watchCall(t, admin, a.Name); !isErr || !strings.Contains(text, "call again") {
		t.Fatalf("a repository the person may not read: %v %s", isErr, text)
	}
	if got := storedAction(t, st, a.Name); got.Status.State != actions.StateRollingOut || stageOf(got, rowan).State != actions.StateRollingOut {
		t.Fatalf("a read the person may not make was counted: %s, stage %+v", got.Status.State, stageOf(got, rowan))
	}
}

// A release after the merge with values of another digest is not yet the
// merged change (giantswarm-platform-manager#936, item 1): Flux ran it on an
// earlier change before the Konfiguration applied the merge, and the
// ConfigMap the HelmRelease reads does not hold the merged values. The stage
// waits for them; once the apply wrote them and Flux upgraded, it is enabled.
func TestWatchActionWaitsForTheMergedValuesAfterAReleaseOfOthers(t *testing.T) {
	const valuesEarlier = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	st := newStack(t)
	a, _ := mergedRowan(t, st)
	admin := adminLive(t, st)
	fluxBehind(t, st, st.inst, a, rowan)
	pr, merge := configsMerge(t, &a, rowan)
	merged := ""
	st.inst.edit("ConfigMap", fluxNamespace, platformValuesConfigMap, func(obj map[string]any) {
		merged = obj[dataKey].(map[string]any)[platformValuesKey].(string)
	})
	st.inst.staleValues(t, fluxNamespace)
	st.inst.release(fluxNamespace, platformRelease, valuesEarlier)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateRollingOut || w.Action.Status.State != actions.StateRollingOut {
		t.Fatalf("a release of other values: %v %s", isErr, text)
	}
	want := fmt.Sprintf("%s %s/%s runs release v11 since %s#%d's merge", helmReleaseKind, fluxNamespace, platformRelease, pr.Repository, pr.Number)
	if msg := stageOf(w.Action, rowan).Message; !strings.Contains(msg, want) || !strings.Contains(msg, "and the values it reads are not the merged ones yet") {
		t.Fatalf("the stage's message: %q", msg)
	}

	st.inst.edit("ConfigMap", fluxNamespace, platformValuesConfigMap, func(obj map[string]any) {
		obj[dataKey].(map[string]any)[platformValuesKey] = merged
	})
	st.inst.release(fluxNamespace, platformRelease, valuesMerged)
	if w, text, isErr = watchCall(t, admin, a.Name); isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("the merged values released: %v %s", isErr, text)
	}
}

// The stricter proof keeps no healthy stage rolling out where the values
// carry an entry the commit kept beside the render (the risk of
// giantswarm-platform-manager#936, item 1): an audience of the kagent UI the
// installation trusts besides, in the values the HelmRelease reads. Not on
// the action's record, the values are not
// the merged ones and the stage waits; on record as kept, the drift check
// lays it over the render, and the stage is enabled.
func TestWatchActionEndsAStageWhoseValuesCarryAKeptEntry(t *testing.T) {
	const handKept = "hand-kept"
	st := newStack(t)
	a, _ := rolledOut(t, st)
	admin := adminLive(t, st)
	edited := 0
	st.inst.edit("ConfigMap", fluxNamespace, platformValuesConfigMap, func(obj map[string]any) {
		data := obj[dataKey].(map[string]any)
		lines := strings.Split(data[platformValuesKey].(string), "\n")
		for i, line := range lines {
			if !strings.Contains(line, "oidc-extra-audience: ") {
				continue
			}
			value, comment, _ := strings.Cut(line, " #")
			lines[i], edited = value+","+handKept, edited+1
			if comment != "" {
				lines[i] += " #" + comment
			}
		}
		data[platformValuesKey] = strings.Join(lines, "\n")
	})
	if edited != 1 {
		t.Fatalf("%d of the values' oidc-extra-audience edited, want one", edited)
	}

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateRollingOut || !strings.Contains(stageOf(w.Action, rowan).Message, "the values it reads are not the merged ones yet") {
		t.Fatalf("an entry the record does not keep: %v %s", isErr, text)
	}

	kept := storedAction(t, st, a.Name)
	kept.Spec.KeptByInstallation = map[string][]plan.Kept{rowan: {{List: plan.ListExtraAudience, Entry: handKept}}}
	if _, err := st.dyn.Resource(actions.GVR).Namespace(actionsNamespace).Update(t.Context(), actions.Unstructured(*kept), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if w, text, isErr = watchCall(t, admin, a.Name); isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("the entry kept on record: %v %s", isErr, text)
	}
}

// A one-installation action that failed on a probe reads enabled after a
// green re-read: the result is rewritten, the report names the recovery.
func TestWatchActionRecoversAFailedStage(t *testing.T) {
	st := newStack(t)
	a, aliceC := rolledOut(t, st)
	admin := adminLive(t, st)
	restore := redEdgeProbe(t, st, aliceC, rowan)
	if w, text, isErr := watchCall(t, admin, a.Name); isErr || w.State != actions.StateFailed || w.Action.Status.Result.State != actions.StateFailed {
		t.Fatalf("the stop: %v %s", isErr, text)
	}
	restore()
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled || w.Action.Status.Result == nil || w.Action.Status.Result.State != actions.StateEnabled ||
		!strings.HasPrefix(w.Action.Status.Result.Message, rowan+" is enabled: verified: ") || !strings.Contains(w.Report, "Recovered: the stage had failed (a probe is red: ") {
		t.Fatalf("the recovery: %v %s", isErr, text)
	}
	li, _, _ := listInstallations(t, aliceC, map[string]any{tools.ArgInstallations: []any{rowan}})
	if r := find(t, li, rowan); r.Capabilities[0].State != installations.StateEnabled {
		t.Fatalf("list_installations: %+v", r.Capabilities[0])
	}
}

// The first call after the merges by hand is the watch: it re-reads the pull
// requests as the person with the GitHub token muster puts on the call as the
// bearer — get_action's own read, nothing looped back through muster — and
// watches the action that is rolling out now, no note in the answer.
func TestWatchActionReadsThePullRequestsAsThePerson(t *testing.T) {
	st := newStack(t)
	out, _ := commitRowan(t, st)
	mergeAllOutside(t, st)
	populateStage(t, st.inst, *out.Action, rowan)

	w, text, isErr := watchCall(t, adminLive(t, st), out.Action.Name)
	if isErr || !w.Ready || w.State != actions.StateEnabled || strings.Contains(w.Message, "not re-read") {
		t.Fatalf("the watch as the first read: %v %s", isErr, text)
	}
	if ap := w.Action.Status.Approval; ap == nil || ap.Decision != actions.DecisionMergedWithoutApproval || ap.DecidedBy != dave {
		t.Fatalf("the approval: %+v", w.Action.Status.Approval)
	}
	for _, pr := range w.Action.Status.PullRequests {
		if pr.State != actions.PullRequestMerged || pr.MergedBy != dave {
			t.Fatalf("pull request on record: %+v", pr)
		}
	}
	// The re-read ran as the admin's GitHub token: alice's.
	if w.Action.Status.SyncedBy != alice || !strings.Contains(st.logs.String(), "action_resynced") || strings.Contains(st.logs.String(), "action_resync_skipped") {
		t.Fatalf("synced by %q; log:\n%s", w.Action.Status.SyncedBy, st.logs.String())
	}
	if th := thread(t, st); len(th) != 2 || !strings.Contains(th[0], "Merged outside the manager by "+dave) || !strings.Contains(th[1], "*"+rowan+"* is *"+actions.StateEnabled+"*") {
		t.Fatalf("the thread: %q", th)
	}
	if got := outcomes(t, st); !slices.Equal(got, []string{"Merged outside the manager by " + dave, ""}) {
		t.Fatalf("the merge by hand closes the review, the rollout's result does not: %q", got)
	}
}

// olderCommitMode is rowan's merged document in the organizations' commit
// mode as a manager before installation.repositories stored it — without
// the fact — and the same document with the repository that manager wrote,
// giantswarm/<customer>-management-clusters, to render the installation's
// objects from (the render's name is pinned by
// TestOrganizationsCommitReplaysADocumentWithoutTheRepositories).
func olderCommitMode(t *testing.T, st *stack) (stored, rendered map[string]any) {
	t.Helper()
	out, text, isErr := dryRun(t, st.mcpClient(t, aliceToken), tools.ToolEnableCapability, map[string]any{tools.ArgInstallation: rowan, tools.ArgInputs: kagentEnabled()})
	if isErr {
		t.Fatalf("dry run: %s", text)
	}
	copyOf := func() map[string]any {
		b, err := json.Marshal(findPlan(t, out, rowan).Inputs)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		inst := m["installation"].(map[string]any)
		inst["chartLine"], inst["podCertificateRequest"] = "4", true
		org := m["organizations"].(map[string]any)
		org[enabledKey] = true
		org[organizationsCommit] = map[string]any{enabledKey: true}
		return m
	}
	stored, rendered = copyOf(), copyOf()
	delete(stored["installation"].(map[string]any), "repositories")
	rendered["installation"].(map[string]any)["repositories"] = map[string]any{"managementClusters": "giantswarm/acme-management-clusters"}
	return stored, rendered
}

// An Action an older manager stored in the organizations' commit mode
// carries no installation.repositories: the watch's render is not refused,
// it reads the rollout's Flux objects and judges the stage by them —
// enabled with nothing red.
func TestWatchActionReplaysCommitModeAnOlderManagerStored(t *testing.T) {
	st := newStack(t)
	fixtures(st.ghs)
	stored, rendered := olderCommitMode(t, st)
	seedRowanLive(t, st, rendered, stored, map[string]any{"organizations": map[string]any{enabledKey: true, organizationsCommit: map[string]any{enabledKey: true}}}, "")

	w, text, isErr := watchCall(t, adminLive(t, st), liveAction)
	if isErr || w.Verify == nil {
		t.Fatalf("the replay of the stored inputs: %v %s", isErr, text)
	}
	if w.Verify.Refused != "" || len(w.Objects) == 0 || !w.Ready || w.State != actions.StateEnabled || len(w.Red) != 0 {
		t.Fatalf("the replay of the stored inputs: refused %q, %d Flux object(s), ready %v, state %q, red %v", w.Verify.Refused, len(w.Objects), w.Ready, w.State, w.Red)
	}
}

// storedAsRefused has installation's inputs on record of action name turn
// the organizations' switch on, which the 3 chart line of the fixtures
// refuses: a document the render of this manager refuses, as a later
// definition may refuse one an older manager stored.
func storedAsRefused(t *testing.T, st *stack, name, installation string) {
	t.Helper()
	storeOrganizationsSwitch(t, st, name, installation, true)
}

// storeOrganizationsSwitch sets the organizations' switch in installation's
// inputs on record of action name.
func storeOrganizationsSwitch(t *testing.T, st *stack, name, installation string, on bool) {
	t.Helper()
	a, err := actions.New(st.dyn, actionsNamespace).Get(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	in := a.InputsOnRecord(installation)
	if in == nil {
		t.Fatalf("action %s holds no inputs on record for %s", name, installation)
	}
	in["organizations"].(map[string]any)[enabledKey] = on
	if _, err := st.dyn.Resource(actions.GVR).Namespace(actionsNamespace).Update(t.Context(), actions.Unstructured(*a), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// refusedSwitch is what the render's refusal of storedAsRefused names.
const refusedSwitch = "organizations.enabled"

// A render the inputs on record are refused by reads no Flux object, and
// nothing it reads moves the stage: the action stays rolling out, and the
// stage's message on the Action says why, once however often it is watched,
// until a read of the inputs renders.
func TestARefusedRenderMovesNoStage(t *testing.T) {
	st := newStack(t)
	a, aliceC := rolledOut(t, st)
	admin := adminLive(t, st)
	storedAsRefused(t, st, a.Name, rowan)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.Verify == nil || !strings.Contains(w.Verify.Refused, refusedSwitch) || w.State != actions.StateRollingOut || w.Ready || len(w.Objects) != 0 {
		t.Fatalf("the watch of a refused render: %v state %q, %d Flux object(s): %s", isErr, w.State, len(w.Objects), text)
	}
	got := getAction(t, aliceC, a.Name)
	stage := stageOf(&got, rowan)
	if got.Status.State != actions.StateRollingOut || stage.State != actions.StateRollingOut || !strings.Contains(stage.Message, refusedSwitch) {
		t.Fatalf("after the refused watch: %s, stage %s: %q", got.Status.State, stage.State, stage.Message)
	}
	if _, text, isErr := watchCall(t, admin, a.Name); isErr {
		t.Fatalf("the second watch of a refused render: %s", text)
	}
	if again := getAction(t, aliceC, a.Name); stageOf(&again, rowan).Message != stage.Message {
		t.Fatalf("the second refused watch changed the stage's message:\n%q\n%q", stage.Message, stageOf(&again, rowan).Message)
	}

	storeOrganizationsSwitch(t, st, a.Name, rowan, false)
	if res := verifyLive(t, admin, rowan); res.Refused != "" {
		t.Fatalf("verify of the inputs restored: refused %q", res.Refused)
	}
	read := getAction(t, aliceC, a.Name)
	if stage := stageOf(&read, rowan); stage.State != actions.StateRollingOut || strings.Contains(stage.Message, refusedSwitch) {
		t.Fatalf("after a verify that renders: stage %s: %q", stage.State, stage.Message)
	}
}

// probesOf are the probe entries of installation on a's record.
func probesOf(a actions.Action, installation string) []actions.Probe {
	var out []actions.Probe
	for _, p := range a.Status.Probes {
		if p.Installation == installation {
			out = append(out, p)
		}
	}
	return out
}

// verify_installation of a render the inputs on record are refused by
// answers the refusal, leaves a stage waiting for the customer waiting, keeps
// the probe results the last read recorded and says on the stage why; the
// refusal of inputs the caller hands over writes nothing on the Action.
func TestVerifyInstallationRefusedRenderKeepsTheWait(t *testing.T) {
	st := newStack(t)
	a, aliceC := rolledOut(t, st)
	admin := adminLive(t, st)
	setAccepted(st.inst, statusFalse, modelKeyMissing)
	if w, text, isErr := watchCall(t, admin, a.Name); isErr || w.State != actions.StateWaitingForCustomer {
		t.Fatalf("waiting: %v %s", isErr, text)
	}
	waiting := getAction(t, aliceC, a.Name)
	probes, stage := probesOf(waiting, rowan), stageOf(&waiting, rowan)
	if len(probes) == 0 {
		t.Fatal("the watch recorded no probe")
	}
	setAccepted(st.inst, statusTrue, "ok")

	refused := waiting.InputsOnRecord(rowan)
	refused["organizations"].(map[string]any)[enabledKey] = true
	if res := verifyLiveWith(t, admin, rowan, verify.Inputs{Source: "handed over", Values: refused}); !strings.Contains(res.Refused, refusedSwitch) {
		t.Fatalf("verify of refused inputs handed over: refused %q", res.Refused)
	}
	if after := getAction(t, aliceC, a.Name); !reflect.DeepEqual(probesOf(after, rowan), probes) || !reflect.DeepEqual(stageOf(&after, rowan), stage) {
		t.Fatalf("the refusal of inputs handed over changed the Action: probes %+v, stage %+v", probesOf(after, rowan), stageOf(&after, rowan))
	}

	storedAsRefused(t, st, a.Name, rowan)
	if res := verifyLive(t, admin, rowan); !strings.Contains(res.Refused, refusedSwitch) {
		t.Fatalf("verify of a refused render: refused %q, state %q", res.Refused, res.State)
	}
	got := getAction(t, aliceC, a.Name)
	if stage := stageOf(&got, rowan); got.Status.State != actions.StateWaitingForCustomer || stage.State != actions.StateWaitingForCustomer || !strings.Contains(stage.Message, refusedSwitch) {
		t.Fatalf("after the verify: %s, stage %s: %q", got.Status.State, stage.State, stage.Message)
	}
	if kept := probesOf(got, rowan); !reflect.DeepEqual(kept, probes) {
		t.Fatalf("the refused verify replaced the probes on record:\n%+v\n%+v", probes, kept)
	}
}

// A stage failed on a red probe keeps the probe's cause in its message when
// a refused render is noted after it, so the watch still re-reads it; once
// the inputs render and the probe is green, the recovery names the red
// probe, not the refusal.
func TestARefusedRenderKeepsAProbeFailureReRead(t *testing.T) {
	st := newStack(t)
	a, aliceC := rolledOut(t, st)
	admin := adminLive(t, st)
	restore := redEdgeProbe(t, st, aliceC, rowan)
	if w, text, isErr := watchCall(t, admin, a.Name); isErr || w.State != actions.StateFailed {
		t.Fatalf("the red probe: %v %s", isErr, text)
	}
	storedAsRefused(t, st, a.Name, rowan)
	for n := range 2 {
		w, text, isErr := watchCall(t, admin, a.Name)
		if isErr || w.State != actions.StateFailed || w.Action == nil || !strings.Contains(stageOf(w.Action, rowan).Message, refusedSwitch) {
			t.Fatalf("refused watch %d of a stage failed on a probe: %v %s", n+1, isErr, text)
		}
	}

	storeOrganizationsSwitch(t, st, a.Name, rowan, false)
	restore()
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || !strings.Contains(w.Report, "Recovered") || !strings.Contains(w.Report, edgeProbe) || strings.Contains(w.Report, refusedSwitch) {
		t.Fatalf("the recovery: %v %s", isErr, text)
	}
}

// mergedRowanAsAdmin commits the enablement of rowan as alice and has carol
// approve; then fills the installation as the inputs on record render it,
// before any merge, lets prepare change it, and merges as the live admin:
// merge_action reads the releases running right before the merge as the
// person who merges.
func mergedRowanAsAdmin(t *testing.T, st *stack, prepare func()) (actions.Action, *client.Client) {
	t.Helper()
	out, _ := commitRowan(t, st)
	name := out.Action.Name
	if _, text, isErr := decide(t, st.mcpClient(t, carolToken), tools.ToolApproveAction, map[string]any{tools.ArgAction: name}); isErr {
		t.Fatalf("approve: %s", text)
	}
	for _, pr := range st.remote.PullRequests() {
		st.remote.SetChecks(pr.PullRequest, forge.ChecksSuccess)
	}
	admin := adminLive(t, st)
	populateBeforeFlux(t, st.inst, *out.Action, rowan)
	prepare()
	m, text, isErr := mergeCall(t, admin, name)
	if isErr || m.Action == nil || m.Action.Status.State != actions.StateRollingOut {
		t.Fatalf("merge: %v %s", isErr, text)
	}
	return *m.Action, admin
}

// The merge records the release each HelmRelease runs just before it: two
// releases after the merge, before any watch — a chart-only upgrade, then
// the merged values — leave Flux's history without the release that ran at
// the merge, and the record still proves the merge.
func TestMergeRecordsTheReleaseThatRunsAtTheMerge(t *testing.T) {
	st := newStack(t)
	a, admin := mergedRowanAsAdmin(t, st, func() {})
	release := fluxNamespace + "/" + platformRelease
	bases := stageOf(&a, rowan).Baselines
	if len(bases) != len(a.StagePullRequests(rowan)) {
		t.Fatalf("one baseline per merged pull request: %+v", bases)
	}
	for _, b := range bases {
		if b.Release != release || b.Version != 10 || b.ConfigDigest != valuesBefore {
			t.Fatalf("the baselines the merge recorded: %+v", bases)
		}
	}

	pr, merge := configsMerge(t, &a, rowan)
	st.inst.followConfigs(fluxNamespace, pr.Repository)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	st.inst.release(fluxNamespace, platformRelease, valuesMerged)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled {
		t.Fatalf("the merged values released: %v %s", isErr, text)
	}
}

// A merge that finds no HelmRelease records that no release ran at it: a
// first install, then two upgrades before any watch, leave Flux's history
// without the install's v1 (installedAfter has nothing to read), and the
// record still proves the merge once the merged values run.
func TestMergeRecordsNoReleaseForAFirstInstall(t *testing.T) {
	st := newStack(t)
	var hr map[string]any
	a, admin := mergedRowanAsAdmin(t, st, func() {
		hr = st.inst.take(helmReleaseKind, fluxNamespace, platformRelease)
	})
	release := fluxNamespace + "/" + platformRelease
	bases := stageOf(&a, rowan).Baselines
	if len(bases) != len(a.StagePullRequests(rowan)) {
		t.Fatalf("one baseline per merged pull request: %+v", bases)
	}
	for _, b := range bases {
		if b.Release != release || b.Version != 0 || b.ConfigDigest != "" || b.Deployed != nil {
			t.Fatalf("the baselines the merge recorded: %+v", bases)
		}
	}

	pr, merge := configsMerge(t, &a, rowan)
	st.inst.followConfigs(fluxNamespace, pr.Repository)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.install(hr, valuesMerged)
	st.inst.releaseAt(fluxNamespace, platformRelease, valuesMerged, time.Now().Add(2*time.Second))
	st.inst.releaseAt(fluxNamespace, platformRelease, valuesMerged, time.Now().Add(3*time.Second))
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("a first install, then two upgrades: %v %s", isErr, text)
	}
}

// A HelmRelease the merging person may not read is not missing: the merge
// records nothing for it, so no later release is taken for a first install.
func TestMergeRecordsNothingForAnUnreadHelmRelease(t *testing.T) {
	st := newStack(t)
	a, _ := mergedRowanAsAdmin(t, st, func() {
		st.inst.take(helmReleaseKind, fluxNamespace, platformRelease)
		st.inst.forbid(helmReleaseKind, fluxNamespace, platformRelease)
	})
	if bases := stageOf(&a, rowan).Baselines; len(bases) != 0 {
		t.Fatalf("the merge recorded baselines of a HelmRelease it could not read: %+v", bases)
	}
}

// mergedOutsideAsAdmin commits the enablement of rowan as alice; then fills
// the installation as the inputs on record render it, before any merge, has
// dave merge every pull request outside the manager, lets afterMerge change
// the installation, and has the live admin read the action first: the
// resync that starts the stage reads the release histories as the person
// whose identity the call forwards.
func mergedOutsideAsAdmin(t *testing.T, st *stack, afterMerge func()) (actions.Action, *client.Client) {
	t.Helper()
	out, _ := commitRowan(t, st)
	populateBeforeFlux(t, st.inst, *out.Action, rowan)
	mergeAllOutside(t, st)
	afterMerge()
	admin := adminLive(t, st)
	a := getAction(t, admin, out.Action.Name)
	if a.Status.State != actions.StateRollingOut || stageOf(&a, rowan).State != actions.StateRollingOut {
		t.Fatalf("after the merges by hand: %+v", a.Status)
	}
	return a, admin
}

// A stage merged outside the manager has the release that ran at the merge
// recorded by the resync that starts it (giantswarm-platform-manager#1107),
// also when Flux ran a release between the merge and the resync: the history
// still keeps the release from before the merge, v10, and that one is the
// baseline, not v11 that runs. Two releases after the resync, before any
// watch — a chart-only upgrade, then the merged values — leave Flux's history
// without v10, and the record still proves the merge.
func TestResyncRecordsTheReleaseThatRanAtAnOutsideMerge(t *testing.T) {
	st := newStack(t)
	a, admin := mergedOutsideAsAdmin(t, st, func() {
		st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	})
	bases := stageOf(&a, rowan).Baselines
	if len(bases) != len(a.StagePullRequests(rowan)) {
		t.Fatalf("one baseline per merged pull request: %+v", bases)
	}
	for _, b := range bases {
		if b.Release != fluxNamespace+"/"+platformRelease || b.Version != 10 || b.ConfigDigest != valuesBefore {
			t.Fatalf("the baselines the resync recorded: %+v", bases)
		}
	}

	pr, merge := configsMerge(t, &a, rowan)
	st.inst.followConfigs(fluxNamespace, pr.Repository)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	st.inst.release(fluxNamespace, platformRelease, valuesMerged)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("the merged values released: %v %s", isErr, text)
	}
}

// A resync whose read of the release histories fails — a HelmRelease the
// person may not read — records no release that ran at the merge and starts
// the stage all the same: the first watch reads the history again.
func TestResyncRecordsNothingForAnUnreadHelmRelease(t *testing.T) {
	st := newStack(t)
	a, _ := mergedOutsideAsAdmin(t, st, func() {
		st.inst.forbid(helmReleaseKind, fluxNamespace, platformRelease)
	})
	if bases := stageOf(&a, rowan).Baselines; len(bases) != 0 {
		t.Fatalf("the resync recorded baselines of a HelmRelease it could not read: %+v", bases)
	}
	if ap := a.Status.Approval; ap == nil || ap.Decision != actions.DecisionMergedWithoutApproval || ap.DecidedBy != dave {
		t.Fatalf("the approval: %+v", a.Status.Approval)
	}
	if logs := st.logs.String(); !strings.Contains(logs, "action_resync_baseline_skipped") || strings.Contains(logs, "action_resync_failed") {
		t.Fatalf("the read of the release histories did not fail alone; log:\n%s", logs)
	}
}

// A resync whose read of the release histories failed reads them again on
// the next read of the record while the stage rolls out, before any watch,
// and records the release that ran at the merge then
// (giantswarm-platform-manager#1112): a later chart-only release does not
// make it the baseline.
func TestResyncReadsTheReleaseThatRanAtTheMergeAgain(t *testing.T) {
	st := newStack(t)
	a, admin := mergedOutsideAsAdmin(t, st, func() {
		st.inst.forbid(helmReleaseKind, fluxNamespace, platformRelease)
	})
	if bases := stageOf(&a, rowan).Baselines; len(bases) != 0 {
		t.Fatalf("the resync recorded baselines of a HelmRelease it could not read: %+v", bases)
	}
	st.inst.allow(helmReleaseKind, fluxNamespace, platformRelease)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	a = getAction(t, admin, a.Name)
	bases := stageOf(&a, rowan).Baselines
	if len(bases) != len(a.StagePullRequests(rowan)) {
		t.Fatalf("one baseline per merged pull request: %+v", bases)
	}
	for _, b := range bases {
		if b.Release != fluxNamespace+"/"+platformRelease || b.Version != 10 || b.ConfigDigest != valuesBefore {
			t.Fatalf("the baselines the second resync recorded: %+v", bases)
		}
	}
}

// Pull requests merged on GitHub, outside merge_action, and Flux makes two
// releases before the manager can read the history (giantswarm-platform-manager#1112):
// the release that ran at the merge is on record nowhere. The first watch that
// reads the merged values as the ones the HelmRelease reads records when, and
// the stage waits for a release deployed well after it; past the bound it
// fails. A release inside the margin proves nothing; the next one past it was
// made from the merged values, and the stage recovers to enabled.
func TestWatchActionRecoversAnOutsideMergeWhoseReleaseFluxDropped(t *testing.T) {
	st := newStack(t)
	a, admin := mergedOutsideAsAdmin(t, st, func() {
		st.inst.forbid(helmReleaseKind, fluxNamespace, platformRelease)
	})
	st.inst.allow(helmReleaseKind, fluxNamespace, platformRelease)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	pr, merge := configsMerge(t, &a, rowan)
	st.inst.followConfigs(fluxNamespace, pr.Repository)
	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)

	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || !w.Ready || w.State != actions.StateRollingOut {
		t.Fatalf("the release that ran at the merge dropped: %v %s", isErr, text)
	}
	stage := stageOf(w.Action, rowan)
	if len(stage.Baselines) != 0 || len(stage.ValuesSeen) != 1 || !strings.Contains(stage.Message, "it reads the merged values since ") {
		t.Fatalf("the stage: %+v", stage)
	}
	seen := stage.ValuesSeen[0].At

	pastTheBound(t, st, w.Action)
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateFailed || w.Action.Status.State != actions.StateFailed {
		t.Fatalf("past the bound: %v %s", isErr, text)
	}
	if got := stageOf(w.Action, rowan).ValuesSeen; len(got) != 1 || !got[0].At.Equal(seen) {
		t.Fatalf("the values seen moved: %+v", got)
	}

	st.inst.release(fluxNamespace, platformRelease, valuesMerged)
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateFailed {
		t.Fatalf("a release inside the margin: %v %s", isErr, text)
	}

	st.inst.releaseAt(fluxNamespace, platformRelease, valuesMerged, seen.Add(2*time.Minute))
	w, text, isErr = watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled || !strings.Contains(w.Report, "Recovered: the stage had failed") {
		t.Fatalf("a release past the margin: %v %s", isErr, text)
	}
}

// A watch that sees the release that ran at the merge records it also when
// it ends without a decision — GitHub not answering whether the
// Konfiguration's commit contains the merge — and a refused render after it
// keeps the record: two chart-only releases leave Flux's history without
// it, and the record still proves the merge.
func TestWatchActionRecordsTheReleaseThatRanAtTheMergeOnAnError(t *testing.T) {
	st := newStack(t)
	a, aliceC := mergedRowan(t, st)
	admin := adminLive(t, st)
	if bases := stageOf(&a, rowan).Baselines; len(bases) != 0 {
		t.Fatalf("a merge as a person not connected to the installation recorded baselines: %+v", bases)
	}
	fluxBehind(t, st, st.inst, a, rowan)
	pr, merge := configsMerge(t, &a, rowan)
	st.inst.applyConfigs(fluxNamespace, konfiguration, st.ghs.commitByHand(pr.Repository, "README.md", "a later change\n"))
	st.ghs.failCompare(pr.Repository, true)
	if _, text, isErr := watchCall(t, admin, a.Name); !isErr || !strings.Contains(text, "call again") {
		t.Fatalf("GitHub's comparison failing: %v %s", isErr, text)
	}
	st.ghs.failCompare(pr.Repository, false)
	recorded := func(step string) {
		t.Helper()
		got := getAction(t, aliceC, a.Name)
		bases := stageOf(&got, rowan).Baselines
		if len(bases) != len(a.StagePullRequests(rowan)) {
			t.Fatalf("%s: one baseline per merged pull request: %+v", step, bases)
		}
		for _, b := range bases {
			if b.Release != fluxNamespace+"/"+platformRelease || b.Version != 10 || b.ConfigDigest != valuesBefore {
				t.Fatalf("%s: the baselines on record: %+v", step, bases)
			}
		}
	}
	recorded("after the watch that ended with an error")

	storedAsRefused(t, st, a.Name, rowan)
	if w, text, isErr := watchCall(t, admin, a.Name); isErr || w.Verify == nil || w.Verify.Refused == "" {
		t.Fatalf("the refused render: %v %s", isErr, text)
	}
	recorded("after the refused render")
	storeOrganizationsSwitch(t, st, a.Name, rowan, false)

	st.inst.applyConfigs(fluxNamespace, konfiguration, merge)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	st.inst.release(fluxNamespace, platformRelease, valuesBefore)
	st.inst.release(fluxNamespace, platformRelease, valuesMerged)
	w, text, isErr := watchCall(t, admin, a.Name)
	if isErr || w.State != actions.StateEnabled || w.Action.Status.State != actions.StateEnabled {
		t.Fatalf("the merged values released: %v %s", isErr, text)
	}
}
