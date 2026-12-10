package verify

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/giantswarm/giantswarm-platform-manager/definitions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/plan"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// A live path walks maps, greedy over keys that contain dots, indexes lists,
// crosses into a YAML document stored in a string field, and picks an
// argument by its prefix.
func TestResolveWalksLiveObjects(t *testing.T) {
	obj := map[string]any{
		"data": map[string]any{"config.yaml": "aggregator:\n  oauth:\n    server:\n      trustedAudiences: [a, b]\n      dex: {clientId: muster-x}\n"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
			map[string]any{"args": []any{"--provider=oidc", "--oidc-extra-audience=x,y"}},
		}}}, "values": map[string]any{"providers": map[string]any{"anthropic": map[string]any{"apiKeySecretRef": "k"}}}},
	}
	cases := []struct {
		path, prefix string
		want         any
		ok           bool
	}{
		{"data.config.yaml:aggregator.oauth.server.dex.clientId", "", "muster-x", true},
		{"data.config.yaml:aggregator.oauth.server.trustedAudiences", "", []any{"a", "b"}, true},
		{"spec.template.spec.containers[0].args[args]", "--oidc-extra-audience=", "x,y", true},
		{"spec.template.spec.containers[0].args[args]", "--missing=", nil, false},
		{"spec.values.providers.anthropic.apiKeySecretRef", "", "k", true},
		{"spec.values.nothing", "", nil, false},
		{"data.config.yaml:aggregator.nothing", "", nil, false},
		{"spec.template.spec.containers[3]", "", nil, false},
	}
	for _, c := range cases {
		got, ok := resolve(obj, c.path, c.prefix)
		if ok != c.ok {
			t.Errorf("%s: ok %v, want %v (%v)", c.path, ok, c.ok, got)
			continue
		}
		if !ok {
			continue
		}
		flatGot, flatWant := map[string]string{}, map[string]string{}
		flatten(got, "", flatGot)
		flatten(c.want, "", flatWant)
		if len(diffPaths(flatWant, flatGot)) > 0 {
			t.Errorf("%s: got %v, want %v", c.path, got, c.want)
		}
	}
}

func TestSubtreeIsTheLeavesUnderAPath(t *testing.T) {
	flat := map[string]string{"a.b": "1", "a.c[0]": "2", "a.c[1]": "3", "ab": "x", "d": "4"}
	got := subtree(flat, "a")
	if len(got) != 3 || got["b"] != "1" || got["c[0]"] != "2" || got["c[1]"] != "3" {
		t.Errorf("subtree a: %v", got)
	}
	if got := subtree(flat, "d"); len(got) != 1 || got[""] != "4" {
		t.Errorf("subtree d: %v", got)
	}
	if got := subtree(flat, "zz"); len(got) != 0 {
		t.Errorf("subtree zz: %v", got)
	}
}

// Merge takes, per dimension, the side that checked it; a live dimension is
// the live side's whatever it says; drifted and waiting for the customer
// come from either side.
func TestMergeTakesTheCheckedSide(t *testing.T) {
	repo := Result{State: installations.StateEnabled, Caller: "alice", Features: []Feature{{ID: "f", Dimensions: []Dimension{
		{ID: "file", Kind: definitions.KindConfigMap, Mark: AsDefined},
		{ID: "live-a", Kind: definitions.KindLive, Mark: NotChecked, Reason: ReasonAuthority},
		{ID: "live-b", Kind: definitions.KindLive, Mark: NotChecked, Reason: ReasonAuthority},
		{ID: "probe", Kind: definitions.KindProbe, Mark: Drifted},
	}}}}
	live := Result{State: installations.StateWaitingForCustomer, Caller: "alice@example.test", Features: []Feature{{ID: "f", Dimensions: []Dimension{
		{ID: "file", Kind: definitions.KindConfigMap, Mark: NotChecked, Reason: ReasonRepositorySide},
		{ID: "live-a", Kind: definitions.KindLive, Mark: Drifted},
		{ID: "live-b", Kind: definitions.KindLive, Mark: NotChecked, Reason: ReasonNoProbe},
		{ID: "probe", Kind: definitions.KindProbe, Mark: NotChecked, Reason: ReasonRepositorySide},
	}}}}
	out := Merge(repo, live)
	dims := map[string]Dimension{}
	for _, d := range out.Features[0].Dimensions {
		dims[d.ID] = d
	}
	if dims["file"].Mark != AsDefined || dims["probe"].Mark != Drifted {
		t.Errorf("the repository side's checked dimensions stand: %+v %+v", dims["file"], dims["probe"])
	}
	if dims["live-a"].Mark != Drifted || dims["live-b"].Reason != ReasonNoProbe {
		t.Errorf("the live side's word on live dimensions: %+v %+v", dims["live-a"], dims["live-b"])
	}
	if out.Features[0].Mark != Drifted || out.Summary[Drifted] != 2 || out.Summary[NotChecked] != 1 {
		t.Errorf("roll-up %q summary %v", out.Features[0].Mark, out.Summary)
	}
	if out.State != installations.StateWaitingForCustomer || out.Caller != "alice" || out.LiveCaller != "alice@example.test" {
		t.Errorf("state %q caller %q live caller %q", out.State, out.Caller, out.LiveCaller)
	}
	live.State = installations.StateDrifted
	repo.State = installations.StateWaitingForCustomer
	if out := Merge(repo, live); out.State != installations.StateDrifted {
		t.Errorf("drifted wins over waiting: %q", out.State)
	}
}

// The model-key action is done where the live read finds the default
// ModelConfig Accepted: verify and the dry run (both Merge and
// HoldCustomerActions) sort it by the same marks the watch does.
func TestMergeHoldsCustomerActionsAgainstTheLiveMarks(t *testing.T) {
	const (
		modelKey       = "live-model-configs"
		runtimeFeature = "runtime"
	)
	actions := []plan.CustomerAction{
		{Installation: "rowan", Action: "create the model key Secret", Why: "theirs", Dimension: modelKey},
		{Installation: "rowan", Action: "an action no dimension reads", Why: "theirs"},
	}
	repo := Result{CustomerActions: actions, Features: []Feature{{ID: runtimeFeature, Dimensions: []Dimension{
		{ID: modelKey, Kind: definitions.KindLive, Mark: NotChecked, Reason: ReasonAuthority},
	}}}}
	liveWith := func(m Mark) Result {
		return Result{Features: []Feature{{ID: runtimeFeature, Dimensions: []Dimension{{ID: modelKey, Kind: definitions.KindLive, Mark: m}}}}}
	}
	for _, c := range []struct {
		mark Mark
		done bool
	}{{AsDefined, true}, {Drifted, false}, {NotChecked, false}} {
		out := Merge(repo, liveWith(c.mark))
		if got := out.CustomerActions[0].Done; got != c.done {
			t.Errorf("live %q: model-key action done %v, want %v", c.mark, got, c.done)
		}
		if out.CustomerActions[1].Done {
			t.Errorf("live %q: an action no dimension reads is never done", c.mark)
		}
		if got := liveWith(c.mark).HoldCustomerActions(actions)[0].Done; got != c.done {
			t.Errorf("live %q: HoldCustomerActions done %v, want %v", c.mark, got, c.done)
		}
	}
	if repo.CustomerActions[0].Done {
		t.Error("Merge leaves the repository result's actions as they were")
	}
}

func TestDeepMergeReplacesEverythingButMaps(t *testing.T) {
	base := map[string]any{"a": map[string]any{"x": 1, "y": []any{1}}, "b": "old"}
	deepMerge(base, map[string]any{"a": map[string]any{"y": []any{2, 3}, "z": true}, "b": map[string]any{"n": 1}})
	flat := map[string]string{}
	flatten(base, "", flat)
	want := map[string]string{"a.x": "1", "a.y[2]": "2", "a.y[3]": "3", "a.z": "true", "b.n": "1"}
	if d := diffPaths(want, flat); len(d) > 0 {
		t.Errorf("merged %v, differs at %v", flat, d)
	}
}

// discoveryCluster is a Cluster whose discovery lists what it is told, each
// resource at one version as mcp-kubernetes lists it, and reads nothing else.
type discoveryCluster struct {
	listed []APIResource
	err    error
}

func (c discoveryCluster) Get(context.Context, string, string, string, Shape) (map[string]any, error) {
	return nil, errors.New("not read")
}
func (c discoveryCluster) List(context.Context, string, string, string, Shape) ([]map[string]any, error) {
	return nil, errors.New("not read")
}
func (c discoveryCluster) APIResources(context.Context, string) ([]APIResource, error) {
	return c.listed, c.err
}
func (c discoveryCluster) AtGeneration(context.Context, string, string, string, int64) (bool, error) {
	return false, errors.New("not read")
}

// An APIServed probe reads discovery: the API listed at any one of the
// versions the probe expects is as defined; listed at none — not served, or
// served at a version the probe does not expect — the check is red and reads
// rolling: the record enables what the apiserver has not caught up with. A
// refusal of the read is not checked with the reason, as any probe's.
func TestAPIServedProbeReadsRolling(t *testing.T) {
	const ga, beta = "v1", "v1beta1"
	pcr := func(version string) APIResource {
		return APIResource{Name: "podcertificaterequests", Group: "certificates.k8s.io", Version: version}
	}
	csr := APIResource{Name: "certificatesigningrequests", Group: "certificates.k8s.io", Version: ga}
	both := []string{ga, beta}
	for _, c := range []struct {
		name     string
		versions []string
		listed   []APIResource
		err      error
		mark     Mark
		message  string
	}{
		{"one version, served", []string{beta}, []APIResource{pcr(beta)}, nil, AsDefined, "served: certificates.k8s.io/v1beta1 podcertificaterequests"},
		{"one version, served at another", []string{beta}, []APIResource{pcr(ga)}, nil, Drifted, Rolling + "certificates.k8s.io/v1beta1 podcertificaterequests is not served yet"},
		{"one version, not served", []string{beta}, nil, nil, Drifted, Rolling + "certificates.k8s.io/v1beta1 podcertificaterequests is not served yet"},
		{"v1 or v1beta1, served at v1 only", both, []APIResource{csr, pcr(ga)}, nil, AsDefined, "served: certificates.k8s.io/v1 podcertificaterequests"},
		{"v1 or v1beta1, served at v1beta1 only", both, []APIResource{csr, pcr(beta)}, nil, AsDefined, "served: certificates.k8s.io/v1beta1 podcertificaterequests"},
		{"v1 or v1beta1, served at neither", both, []APIResource{csr}, nil, Drifted, Rolling + "certificates.k8s.io/v1 or v1beta1 podcertificaterequests is not served yet"},
		{"forbidden", both, nil, &Forbidden{Person: "p", Reason: "no"}, NotChecked, "forbidden for p: no"},
	} {
		probe := render.Probe{ID: "live-api", Feature: "runtime", Kind: render.APIServed, Resource: "podcertificaterequests.certificates.k8s.io", Expect: render.Expectation{Versions: c.versions, Note: "the note"}}
		x := &executor{opts: LiveOptions{Cluster: discoveryCluster{listed: c.listed, err: c.err}}}
		check, diffs, auth := x.run(context.Background(), probe)
		if check.Mark != c.mark || check.Message != c.message || check.Note != "the note" || check.Kind != string(render.APIServed) || check.Resource != probe.Resource || len(diffs) != 0 || auth != nil {
			t.Errorf("%s: %+v (diffs %d, auth %v)", c.name, check, len(diffs), auth)
		}
	}
}

// An HTTP probe that expects any of several statuses (Dex's login page or
// its redirect to the one connector) is as defined on each of them and
// drifted on another.
func TestHTTPProbeAcceptsAnyOfTheStatuses(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://dex.example/auth/local")
		w.WriteHeader(status)
	}))
	defer srv.Close()
	probe := render.Probe{ID: "live-dex-auth-per-client", Kind: render.HTTP, URL: srv.URL + "/auth", Expect: render.Expectation{Statuses: []int{200, 302}}}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, c := range []struct {
		status  int
		mark    Mark
		message string
	}{
		{http.StatusOK, AsDefined, "200"},
		{http.StatusFound, AsDefined, "302"},
		{http.StatusBadRequest, Drifted, "400, expected one of [200 302]"},
	} {
		status = c.status
		check := liveHTTP(client, probe)
		if check.Mark != c.mark || check.Message != c.message {
			t.Errorf("%d: %q %q, want %q %q", c.status, check.Mark, check.Message, c.mark, c.message)
		}
	}
}

// The names and keys of the recording cluster's objects.
const (
	testNamespace     = "ns"
	kindHelmRelease   = "HelmRelease"
	kindDeployment    = "Deployment"
	kindConfigMap     = "ConfigMap"
	keySpec           = "spec"
	keyStatus         = "status"
	keyData           = "data"
	keyMetadata       = "metadata"
	keyName           = "name"
	keyConditions     = "conditions"
	keyType           = "type"
	keyMessage        = "message"
	keyReason         = "reason"
	kindSecret        = "Secret"
	conditionTrue     = "True"
	proxyWorkload     = "proxy"
	kindKonfiguration = "Konfiguration.konfigure.giantswarm.io"
	keyApplied        = "lastAppliedRevision"
	conditionReady    = "Ready"
	fluxGiantswarm    = "flux-giantswarm"
	metaRelease       = "agent-platform"
	testRelease       = "rel"
	renderedLeaf      = "kagent.replicas"
	definitionNote    = "what a match means"
)

// recordingCluster serves the objects and the pods it holds and records how
// much each read asked for: the shape of every Get and List.
type recordingCluster struct {
	objects map[string]map[string]any // resource/namespace/name
	pods    []map[string]any
	err     error
	shapes  []Shape
	// generations are the generations each AtGeneration asked for;
	// generationErr is its answer, where set.
	generations   []int64
	generationErr error
}

func (c *recordingCluster) Get(_ context.Context, namespace, resource, name string, shape Shape) (map[string]any, error) {
	c.shapes = append(c.shapes, shape)
	if c.err != nil {
		return nil, c.err
	}
	obj, ok := c.objects[resource+"/"+namespace+"/"+name]
	if !ok {
		return nil, ErrNotFound
	}
	return obj, nil
}

func (c *recordingCluster) List(_ context.Context, _, _, _ string, shape Shape) ([]map[string]any, error) {
	c.shapes = append(c.shapes, shape)
	return c.pods, c.err
}

func (c *recordingCluster) APIResources(context.Context, string) ([]APIResource, error) {
	return nil, errors.New("not read")
}

func (c *recordingCluster) AtGeneration(_ context.Context, namespace, resource, name string, generation int64) (bool, error) {
	c.generations = append(c.generations, generation)
	if err := cmp.Or(c.generationErr, c.err); err != nil {
		return false, err
	}
	g, ok := generationOf(dig(c.objects[resource+"/"+namespace+"/"+name], keyMetadata, "generation"))
	return ok && g == generation, nil
}

// A Flux object Ready on a generation before its spec's last change — a
// child HelmRelease a parent release's upgrade rewrote, which Flux has not
// reconciled yet — reads rolling, not as defined: its Ready speaks of the
// spec before. The generation Flux observed is the lower of the condition's
// and the status's; an object that reports neither, a condition off its
// expected status and an object of another controller are read as before,
// with no read of the generation.
func TestAFluxConditionFromAnEarlierGenerationReadsRolling(t *testing.T) {
	const kagent = "kagent"
	hr := func(generation, condition, status any, ready string) map[string]any {
		cond := map[string]any{keyType: conditionReady, keyStatus: ready, keyMessage: "ok"}
		if condition != nil {
			cond["observedGeneration"] = condition
		}
		st := map[string]any{keyConditions: []any{cond}}
		if status != nil {
			st["observedGeneration"] = status
		}
		return map[string]any{keyMetadata: map[string]any{keyName: kagent, "generation": generation}, keyStatus: st}
	}
	const helmRelease = "HelmRelease.helm.toolkit.fluxcd.io"
	ready := conditionReady + "=" + conditionTrue
	stale := "rolling: Flux has not reconciled the last change of the spec yet: Ready=True is from generation 4, before the HelmRelease's spec changed"
	for _, c := range []struct {
		name        string
		resource    string
		kind        render.ProbeKind
		obj         map[string]any
		err         error
		mark        Mark
		message     string
		generations []int64
	}{
		{"reconciled", helmRelease, render.HelmReleaseReady, hr(5, 5.0, 5.0, conditionTrue), nil, AsDefined, ready, []int64{5}},
		{"the spec changed since", helmRelease, render.HelmReleaseReady, hr(5, 4.0, 4.0, conditionTrue), nil, Drifted, stale, []int64{4}},
		{"the status behind the condition", helmRelease, render.HelmReleaseReady, hr(5, 5.0, 4.0, conditionTrue), nil, Drifted, stale, []int64{4}},
		{"the condition behind the status", kindHelmRelease, render.HelmReleaseReady, hr(5, 4.0, 5.0, conditionTrue), nil, Drifted, stale, []int64{4}},
		{"a Kustomization", "Kustomization.kustomize.toolkit.fluxcd.io", render.Condition, hr(3, 2.0, 2.0, conditionTrue), nil, Drifted,
			Unreconciled + "Ready=True is from generation 2, before the Kustomization's spec changed", []int64{2}},
		{"no observed generation", helmRelease, render.HelmReleaseReady, hr(5, nil, nil, conditionTrue), nil, AsDefined, ready, nil},
		{"not Ready", helmRelease, render.HelmReleaseReady, hr(5, 4.0, 4.0, "False"), nil, Drifted, "Ready=False: ok", nil},
		{"another controller's object", "ModelConfig.kagent.dev", render.Condition, hr(5, 4.0, 4.0, conditionTrue), nil, AsDefined, ready, nil},
		{"the generation not read", helmRelease, render.HelmReleaseReady, hr(5, 5.0, 5.0, conditionTrue), &Forbidden{Person: "p", Reason: "no list"}, NotChecked, "forbidden for p: no list", []int64{5}},
	} {
		cluster := &recordingCluster{objects: map[string]map[string]any{c.resource + "/" + testNamespace + "/" + kagent: c.obj}, generationErr: c.err}
		probe := render.Probe{ID: "live-helmreleases-ready", Kind: c.kind, Resource: c.resource, Namespace: testNamespace, Name: kagent, Expect: render.Expectation{Condition: conditionReady, ConditionStatus: conditionTrue}}
		x := &executor{opts: LiveOptions{Cluster: cluster}}
		check, _, _ := x.run(context.Background(), probe)
		if check.Mark != c.mark || check.Message != c.message || !reflect.DeepEqual(cluster.generations, c.generations) {
			t.Errorf("%s: %q %q, generations read %v; want %q %q, %v", c.name, check.Mark, check.Message, cluster.generations, c.mark, c.message, c.generations)
		}
	}
}

// Every check asks for what it reads, so the answer stays within what
// mcp-kubernetes relays: a readiness check for the object's Readiness shape
// — the conditions and the revision are in it — a drift probe for its
// Configuration, the ConfigMaps a HelmRelease reads its values from too.
func TestChecksAskForWhatTheyRead(t *testing.T) {
	conditions := func(condition string) map[string]any {
		return map[string]any{keyConditions: []any{map[string]any{keyType: condition, keyStatus: conditionTrue, keyMessage: "ok"}}}
	}
	key := func(resource, name string) string { return resource + "/" + testNamespace + "/" + name }
	cluster := &recordingCluster{
		objects: map[string]map[string]any{
			key(kindHelmRelease, testRelease): {keySpec: map[string]any{"valuesFrom": []any{map[string]any{"kind": kindConfigMap, "name": valuesKey}}, valuesKey: map[string]any{"kagent": map[string]any{"replicas": "2"}}},
				keyStatus: map[string]any{keyConditions: conditions(conditionReady)[keyConditions], keyApplied: "1.2.3"}},
			key(kindConfigMap, valuesKey):      {keyData: map[string]any{"values.yaml": "kagent:\n  replicas: \"2\"\n", "x": "2"}},
			key(kindDeployment, proxyWorkload): {keySpec: map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": proxyWorkload}}}, keyStatus: conditions("Available")},
			key("Secret", "credential"):        {keyData: map[string]any{"k": "***"}},
			key(kindSecret, "loaded"):          secretWrittenAt(written),
			key(kindKonfiguration, "konfiguration"): {keySpec: map[string]any{"sources": map[string]any{"flux": map[string]any{"gitRepository": map[string]any{keyName: "configs"}}}},
				keyStatus: map[string]any{keyApplied: "abc"}},
			key(gitRepositoryResource, "configs"): {keyStatus: map[string]any{"artifact": map[string]any{"revision": "main@sha1:abc"}}},
		},
		pods: []map[string]any{podStartedAt(proxyWorkload+"-0", proxyWorkload, started)},
	}
	x := &executor{opts: LiveOptions{Cluster: cluster}, lv: &liveRender{values: map[string]string{renderedLeaf: "2"}}}
	for _, c := range []struct {
		name   string
		probe  render.Probe
		shapes []Shape
	}{
		{"HelmReleaseReady", render.Probe{Kind: render.HelmReleaseReady, Namespace: testNamespace, Resource: kindHelmRelease, Name: testRelease}, []Shape{Readiness}},
		{"Condition", render.Probe{Kind: render.Condition, Namespace: testNamespace, Resource: kindDeployment, Name: proxyWorkload, Expect: render.Expectation{Condition: "Available", ConditionStatus: conditionTrue}}, []Shape{Readiness}},
		{"ResourcePresent", render.Probe{Kind: render.ResourcePresent, Namespace: testNamespace, Resource: "Secret", Name: "credential", Expect: render.Expectation{Keys: []string{"k"}}}, []Shape{Readiness}},
		{"PodsRunning", render.Probe{Kind: render.PodsRunning, Namespace: testNamespace, Name: "app=" + proxyWorkload}, []Shape{Readiness}},
		{"Drift of a HelmRelease's values", render.Probe{Kind: render.Drift, Namespace: testNamespace, Resource: kindHelmRelease, Name: testRelease}, []Shape{Configuration, Configuration}},
		{"Drift of a place", render.Probe{Kind: render.Drift, Namespace: testNamespace, Resource: "ConfigMap", Name: valuesKey, Expect: render.Expectation{Compare: []render.Comparison{{Live: "data.x", Rendered: renderedLeaf}}}}, []Shape{Configuration}},
		{"SourceFollowed", render.Probe{Kind: render.SourceFollowed, Namespace: testNamespace, Resource: kindKonfiguration, Name: "konfiguration"}, []Shape{Readiness, Readiness}},
		{"SecretLoaded", render.Probe{Kind: render.SecretLoaded, Namespace: testNamespace, Resource: kindSecret, Name: "loaded", Expect: render.Expectation{Pods: "app=" + proxyWorkload, Container: proxyWorkload}}, []Shape{Manifest, Readiness}},
	} {
		cluster.shapes = nil
		check, diffs, auth := x.run(context.Background(), c.probe)
		if check.Mark != AsDefined || len(diffs) != 0 || auth != nil {
			t.Errorf("%s: %+v (diffs %d, auth %v)", c.name, check, len(diffs), auth)
		}
		if !reflect.DeepEqual(cluster.shapes, c.shapes) {
			t.Errorf("%s asked for %v, want %v", c.name, cluster.shapes, c.shapes)
		}
		if c.probe.Kind == render.HelmReleaseReady && check.Revision != "1.2.3" {
			t.Errorf("%s: revision %q from the readiness shape", c.name, check.Revision)
		}
	}
}

// A HelmRelease not Ready is failed when Flux's verdict on its last release
// is: Released=False after a failed upgrade — rolled back, or retried and in
// progress again — or Stalled=True; the message names the verdict. An upgrade
// in progress over a good release, a release waiting on a dependency and a
// Ready one are not failed.
func TestHelmReleaseReadyNamesAFailedRelease(t *testing.T) {
	condition := func(kind, status, reason, message string) any {
		return map[string]any{keyType: kind, keyStatus: status, keyReason: reason, keyMessage: message}
	}
	const upgradeFailed = "Helm upgrade failed for release backstage/backstage with chart backstage@2.66.1: context deadline exceeded"
	progressing := condition(conditionReady, "Unknown", "Progressing", "Running 'upgrade' action with timeout of 10m0s")
	for _, c := range []struct {
		name       string
		conditions []any
		mark       Mark
		failed     bool
		message    string
	}{
		{"an upgrade in progress over a good release", []any{progressing, condition("Released", conditionTrue, "UpgradeSucceeded", "upgraded")},
			Drifted, false, "Ready=Unknown (Progressing): Running 'upgrade' action with timeout of 10m0s"},
		{"waiting on a dependency", []any{condition(conditionReady, "False", "DependencyNotReady", "dependency 'flux-giantswarm/cnpg' is not ready")},
			Drifted, false, "Ready=False (DependencyNotReady): dependency 'flux-giantswarm/cnpg' is not ready"},
		{"an upgrade rolled back", []any{condition(conditionReady, "False", "RollbackSucceeded", "Helm rollback to previous release backstage/backstage.v7 succeeded"),
			condition("Released", "False", "UpgradeFailed", upgradeFailed), condition("Remediated", conditionTrue, "RollbackSucceeded", "rolled back")},
			Drifted, true, "Ready=False (RollbackSucceeded): Helm rollback to previous release backstage/backstage.v7 succeeded; Released=False (UpgradeFailed): " + upgradeFailed},
		{"a retry in progress after a failed upgrade", []any{progressing, condition("Released", "False", "UpgradeFailed", upgradeFailed)},
			Drifted, true, "Ready=Unknown (Progressing): Running 'upgrade' action with timeout of 10m0s; Released=False (UpgradeFailed): " + upgradeFailed},
		{"retries exhausted", []any{condition(conditionReady, "False", "UpgradeFailed", upgradeFailed), condition("Stalled", conditionTrue, "RetriesExceeded", "Failed to upgrade after 11 attempt(s)"),
			condition("Released", "False", "UpgradeFailed", upgradeFailed)},
			Drifted, true, "Ready=False (UpgradeFailed): " + upgradeFailed + "; Stalled=True (RetriesExceeded): Failed to upgrade after 11 attempt(s)"},
		{conditionReady, []any{condition(conditionReady, conditionTrue, "UpgradeSucceeded", "upgraded"), condition("Released", conditionTrue, "UpgradeSucceeded", "upgraded")},
			AsDefined, false, "Ready=True"},
	} {
		cluster := &recordingCluster{objects: map[string]map[string]any{
			kindHelmRelease + "/" + testNamespace + "/" + testRelease: {keyStatus: map[string]any{keyConditions: c.conditions}},
		}}
		x := &executor{opts: LiveOptions{Cluster: cluster}}
		check, _, _ := x.run(context.Background(), render.Probe{Kind: render.HelmReleaseReady, Namespace: testNamespace, Resource: kindHelmRelease, Name: testRelease})
		if check.Mark != c.mark || check.Failed != c.failed || check.Message != c.message {
			t.Errorf("%s: %s failed=%v %q, want %s failed=%v %q", c.name, check.Mark, check.Failed, check.Message, c.mark, c.failed, c.message)
		}
	}
}

// A Condition probe reads the condition it names and no other: the 4 line's
// ModelConfig is Accepted with its key Secret missing, so its ResolvedRefs
// probe is drifted and names the controller's reason and message, Accepted
// alone would read as defined; once the Secret resolves it is as defined.
func TestConditionProbeReadsTheNamedCondition(t *testing.T) {
	const (
		modelConfig = "ModelConfig.api.kagent.dev"
		missing     = "secret kagent-anthropic-key not found"
		accepted    = "Accepted"
		resolved    = "ResolvedRefs"
	)
	condition := func(kind, status, reason, message string) any {
		return map[string]any{keyType: kind, keyStatus: status, keyReason: reason, keyMessage: message}
	}
	acceptedTrue := condition(accepted, conditionTrue, accepted, "ModelConfig configuration accepted")
	for _, c := range []struct {
		name, condition string
		conditions      []any
		mark            Mark
		message         string
	}{
		{"ResolvedRefs False", resolved, []any{acceptedTrue, condition(resolved, "False", "APIKeySecretNotFound", missing)},
			Drifted, "ResolvedRefs=False (APIKeySecretNotFound): " + missing},
		{"Accepted beside ResolvedRefs False", accepted, []any{acceptedTrue, condition(resolved, "False", "APIKeySecretNotFound", missing)},
			AsDefined, "Accepted=True"},
		{"ResolvedRefs True", resolved, []any{acceptedTrue, condition(resolved, conditionTrue, resolved, "all references resolved")},
			AsDefined, "ResolvedRefs=True"},
		{"no ResolvedRefs", resolved, []any{acceptedTrue}, Drifted, "no ResolvedRefs condition"},
		{"a False without a reason", accepted, []any{map[string]any{keyType: accepted, keyStatus: "False", keyMessage: missing}},
			Drifted, "Accepted=False: " + missing},
	} {
		cluster := &recordingCluster{objects: map[string]map[string]any{
			modelConfig + "/" + testNamespace + "/default-model-config": {keyStatus: map[string]any{keyConditions: c.conditions}},
		}}
		x := &executor{opts: LiveOptions{Cluster: cluster}}
		probe := render.Probe{Kind: render.Condition, Namespace: testNamespace, Resource: modelConfig, Name: "default-model-config",
			Expect: render.Expectation{Condition: c.condition, ConditionStatus: conditionTrue}}
		check, _, _ := x.run(context.Background(), probe)
		if check.Mark != c.mark || check.Message != c.message {
			t.Errorf("%s: %s %q, want %s %q", c.name, check.Mark, check.Message, c.mark, c.message)
		}
	}
}

// An AnyCondition probe is defined when one object of the namespace has the
// condition, whatever the others say: the default ModelConfig without its key
// beside a model the customer added with theirs is as defined. With none
// there, it names each object's verdict, or the namespace holding none.
func TestAnyConditionProbeNeedsOneObject(t *testing.T) {
	const (
		modelConfig = "ModelConfig.api.kagent.dev"
		resolved    = "ResolvedRefs"
		missing     = "secret kagent-anthropic-key not found"
	)
	object := func(name, status string) map[string]any {
		obj := map[string]any{"metadata": map[string]any{"name": name}}
		if status != "" {
			obj[keyStatus] = map[string]any{keyConditions: []any{map[string]any{keyType: resolved, keyStatus: status, keyReason: "APIKeySecretNotFound", keyMessage: missing}}}
		}
		return obj
	}
	for _, c := range []struct {
		name    string
		objects []map[string]any
		mark    Mark
		message string
	}{
		{"the default unresolved, the customer's resolved", []map[string]any{object("default-model-config", "False"), object("vertex-claude", conditionTrue)},
			AsDefined, "ResolvedRefs=True on vertex-claude"},
		{"none resolved", []map[string]any{object("default-model-config", "False"), object("fresh", "")},
			Drifted, "default-model-config: ResolvedRefs=False (APIKeySecretNotFound): " + missing + "; fresh: no ResolvedRefs condition"},
		{"none there", nil, Drifted, "no ModelConfig in " + testNamespace},
	} {
		x := &executor{opts: LiveOptions{Cluster: &recordingCluster{pods: c.objects}}}
		probe := render.Probe{Kind: render.AnyCondition, Namespace: testNamespace, Resource: modelConfig,
			Expect: render.Expectation{Condition: resolved, ConditionStatus: conditionTrue}}
		check, _, _ := x.run(t.Context(), probe)
		if check.Mark != c.mark || check.Message != c.message {
			t.Errorf("%s: %s %q, want %s %q", c.name, check.Mark, check.Message, c.mark, c.message)
		}
	}
}

// A NoneNames probe is defined when no object holds the value at the path;
// otherwise it names each that does, with the HelmRelease its Flux labels
// name where it has one.
func TestNoneNamesProbeNamesTheHolders(t *testing.T) {
	const old = "default-model-config"
	agent := func(namespace, name, model, release string) map[string]any {
		meta := map[string]any{keyName: name, "namespace": namespace}
		if release != "" {
			meta["labels"] = map[string]any{fluxReleaseName: release, fluxReleaseNamespace: "flux-giantswarm"}
		}
		return map[string]any{"metadata": meta, keySpec: map[string]any{"modelConfig": map[string]any{keyName: model}}}
	}
	for _, c := range []struct {
		name    string
		objects []map[string]any
		mark    Mark
		message string
	}{
		{"every agent on its own model", []map[string]any{agent("kagent", "sre", "anthropic", "sre")}, AsDefined, "no Agent names " + old},
		{"none there", nil, AsDefined, "no Agent names " + old},
		{"two on the old one", []map[string]any{agent("org-acme", "helper", old, ""), agent("kagent", "sre", "anthropic", "sre"), agent("kagent", "claude-code", old, "claude-code")},
			Drifted, "Agent naming " + old + ": kagent/claude-code (HelmRelease flux-giantswarm/claude-code), org-acme/helper"},
	} {
		x := &executor{opts: LiveOptions{Cluster: &recordingCluster{pods: c.objects}}}
		probe := render.Probe{Kind: render.NoneNames, Resource: "Agent.api.kagent.dev",
			Expect: render.Expectation{Path: "spec.modelConfig.name", Value: old}}
		check, _, _ := x.run(t.Context(), probe)
		if check.Mark != c.mark || check.Message != c.message {
			t.Errorf("%s: %s %q, want %s %q", c.name, check.Mark, check.Message, c.mark, c.message)
		}
	}
}

// When a Secret's data was written and when the containers that read it
// started, in the fixtures of the SecretLoaded checks.
const (
	written = "2026-09-23T16:21:23Z"
	started = "2026-09-23T16:44:13Z"
	earlier = "2026-09-23T16:20:00Z"
	later   = "2026-09-23T17:00:00Z"
)

// managedFields is a managed-fields entry of manager at the time, owning the
// fields of fieldsV1.
func managedFields(manager, at string, fieldsV1 map[string]any) map[string]any {
	return map[string]any{"manager": manager, "operation": "Apply", "time": at, "fieldsV1": fieldsV1}
}

// dataFields and labelFields are the fields an entry owns: a Secret's data,
// its labels only.
var (
	dataFields  = map[string]any{"f:data": map[string]any{"f:secret": map[string]any{}}}
	labelFields = map[string]any{"f:metadata": map[string]any{"f:labels": map[string]any{"f:team": map[string]any{}}}}
)

// secretWrittenAt is a Secret, its values masked as the kubernetes tool
// answers them, whose data the managed-fields entries say was written at.
func secretWrittenAt(at string, more ...map[string]any) map[string]any {
	entries := []any{managedFields("kustomize-controller", at, dataFields)}
	for _, m := range more {
		entries = append(entries, m)
	}
	return map[string]any{keyMetadata: map[string]any{"managedFields": entries}, keyData: map[string]any{"secret": "***REDACTED***"}}
}

// podStartedAt is a pod whose container of the name runs since at; an empty
// at is a container that waits to start.
func podStartedAt(pod, container, at string) map[string]any {
	state := map[string]any{"waiting": map[string]any{keyReason: "CrashLoopBackOff"}}
	if at != "" {
		state = map[string]any{"running": map[string]any{"startedAt": at}}
	}
	return map[string]any{keyMetadata: map[string]any{keyName: pod}, keyStatus: map[string]any{"phase": "Running",
		"containerStatuses": []any{map[string]any{keyName: "sidecar", "state": map[string]any{"running": map[string]any{"startedAt": later}}}, map[string]any{keyName: container, "state": state}}}}
}

// A Secret a container reads only at its start is loaded when every running
// container started at or after the Secret's data last changed — the time
// of the managed-fields entry that owns the data — and holds the value from
// before when one started earlier, which the check names with the pod, the
// Secret and both times: a rotated client secret Dex has not read since.
// A later write of the labels alone moves nothing; the stringData a Secret
// was written with counts as its data. A container not running reads the
// Secret when it starts; with none running, or no entry saying when the data
// changed, the check claims nothing; with no pod, the workload is not there.
func TestSecretLoadedHoldsTheContainersToTheSecretsLastChange(t *testing.T) {
	const object, container = "dex-client-mcp-capi", "dex"
	probe := render.Probe{Kind: render.SecretLoaded, Namespace: "giantswarm", Resource: kindSecret, Name: object,
		Expect: render.Expectation{Pods: "app.kubernetes.io/name=dex", Container: container, Note: definitionNote}}
	for _, c := range []struct {
		name    string
		secret  map[string]any
		pods    []map[string]any
		mark    Mark
		message string
	}{
		{"Dex restarted after the rotation", secretWrittenAt(written), []map[string]any{podStartedAt("dex-a", container, started)}, AsDefined,
			"container dex of 1 pod(s) started after Secret giantswarm/dex-client-mcp-capi changed its data at " + written},
		{"Dex started with the write", secretWrittenAt(written), []map[string]any{podStartedAt("dex-a", container, written)}, AsDefined,
			"container dex of 1 pod(s) started after Secret giantswarm/dex-client-mcp-capi changed its data at " + written},
		{"a rotation Dex has not read", secretWrittenAt(written), []map[string]any{podStartedAt("dex-a", container, earlier)}, Drifted,
			"container dex of dex-a (at " + earlier + ") started before Secret giantswarm/dex-client-mcp-capi changed its data at " + written + ": it holds the value from before"},
		{"one replica of two restarted", secretWrittenAt(written), []map[string]any{podStartedAt("dex-a", container, started), podStartedAt("dex-b", container, earlier)}, Drifted,
			"container dex of dex-b (at " + earlier + ") started before Secret giantswarm/dex-client-mcp-capi changed its data at " + written + ": it holds the value from before"},
		{"the latest data write counts", secretWrittenAt(earlier, managedFields("kubectl", later, dataFields)), []map[string]any{podStartedAt("dex-a", container, started)}, Drifted,
			"container dex of dex-a (at " + started + ") started before Secret giantswarm/dex-client-mcp-capi changed its data at " + later + ": it holds the value from before"},
		{"a later label change moves nothing", secretWrittenAt(written, managedFields("kubectl", later, labelFields)), []map[string]any{podStartedAt("dex-a", container, started)}, AsDefined,
			"container dex of 1 pod(s) started after Secret giantswarm/dex-client-mcp-capi changed its data at " + written},
		{"stringData is the data", map[string]any{keyMetadata: map[string]any{"managedFields": []any{managedFields("kubectl", later, map[string]any{"f:stringData": map[string]any{}})}}}, []map[string]any{podStartedAt("dex-a", container, started)}, Drifted,
			"container dex of dex-a (at " + started + ") started before Secret giantswarm/dex-client-mcp-capi changed its data at " + later + ": it holds the value from before"},
		{"a container not running is not counted", secretWrittenAt(written), []map[string]any{podStartedAt("dex-a", container, started), podStartedAt("dex-b", container, "")}, AsDefined,
			"container dex of 1 pod(s) started after Secret giantswarm/dex-client-mcp-capi changed its data at " + written},
		{"no container running", secretWrittenAt(written), []map[string]any{podStartedAt("dex-a", container, "")}, NotChecked,
			"container dex runs in none of the 1 pod(s) app.kubernetes.io/name=dex selects: it reads the Secret when it starts"},
		{"no record of the data's change", map[string]any{keyData: map[string]any{"secret": "***REDACTED***"}}, nil, NotChecked,
			"no managed-fields entry of Secret giantswarm/dex-client-mcp-capi owns its data: when it changed is not known"},
		{"no Dex pod", secretWrittenAt(written), nil, Drifted, "no pod matches app.kubernetes.io/name=dex"},
	} {
		cluster := &recordingCluster{objects: map[string]map[string]any{kindSecret + "/giantswarm/" + object: c.secret}, pods: c.pods}
		x := &executor{opts: LiveOptions{Cluster: cluster}}
		check, diffs, auth := x.run(context.Background(), probe)
		if check.Mark != c.mark || check.Message != c.message || check.Note != definitionNote || check.Name != object || len(diffs) != 0 || auth != nil {
			t.Errorf("%s: %+v (diffs %d, auth %v), want %q %q", c.name, check, len(diffs), auth, c.mark, c.message)
		}
	}
	// Dex's Secret missing is the client unable to sign in at all.
	x := &executor{opts: LiveOptions{Cluster: &recordingCluster{}}}
	if check, _, _ := x.run(context.Background(), probe); check.Mark != Drifted || !strings.HasPrefix(check.Message, "does not exist") {
		t.Errorf("no Secret: %+v", check)
	}
}

// A Konfiguration follows the GitRepository its spec names: on the artifact's
// commit it is as defined; behind within its reconciliation interval and the
// slack since the artifact changed it reads rolling; behind for longer it
// lags; a revision it attempted and failed is drifted at once with Ready's
// message. Where the artifact's time or the interval cannot be read, the
// check claims nothing.
func TestSourceFollowedHoldsAKonfigurationToItsSource(t *testing.T) {
	const (
		head, previous = "6aeb7ac319a0d15007a8d4342dbbd7f2fadb9c63", "bb6b2318711ded5267e40b43411d52f77dcdb726"
		moved          = "2026-10-02T17:37:42Z"
		source         = "GitRepository flux-giantswarm/giantswarm-config"
	)
	probe := render.Probe{Kind: render.SourceFollowed, Namespace: fluxGiantswarm, Resource: kindKonfiguration, Name: "agent-platform-konfiguration"}
	movedAt, err := time.Parse(time.RFC3339, moved)
	if err != nil {
		t.Fatal(err)
	}
	behind := "applied bb6b2318711d, " + source + " is at 6aeb7ac319a0"
	for _, c := range []struct {
		name               string
		applied, attempted string
		interval, updated  string
		after              time.Duration
		mark               Mark
		message            string
	}{
		{"on the source's commit", head, head, "1m", moved, time.Hour, AsDefined, "applied " + source + "'s revision 6aeb7ac319a0"},
		{"behind within the interval", previous, previous, "1m", moved, 13 * time.Second, Drifted,
			Rolling + behind + " since " + moved + " (13s ago); it reconciles every 1m0s"},
		{"behind within the slack", previous, previous, "1m", moved, 90 * time.Second, Drifted,
			Rolling + behind + " since " + moved + " (1m30s ago); it reconciles every 1m0s"},
		{"behind past the interval", previous, previous, "1m", moved, 10 * time.Minute, Drifted,
			behind + " since " + moved + " (10m0s ago): past its 1m0s reconciliation interval"},
		{"the source's commit failed", previous, head, "1m", moved, 13 * time.Second, Drifted,
			behind + " and failed to apply it: Attempted revision: " + head},
		{"never applied", "", "", "1m", moved, 10 * time.Minute, Drifted,
			"applied no revision, " + source + " is at 6aeb7ac319a0 since " + moved + " (10m0s ago): past its 1m0s reconciliation interval"},
		{"the artifact's time unknown", previous, previous, "1m", "", time.Hour, NotChecked, behind + "; when the source moved is not known"},
		{"the interval unreadable", previous, previous, "often", moved, time.Hour, NotChecked, behind + `; its reconciliation interval "often" is not a duration`},
	} {
		kfg := map[string]any{
			keySpec: map[string]any{"reconciliation": map[string]any{"interval": c.interval},
				"sources": map[string]any{"flux": map[string]any{"gitRepository": map[string]any{keyName: "giantswarm-config", "namespace": fluxGiantswarm}}}},
			keyStatus: map[string]any{keyApplied: c.applied, "lastAttemptedRevision": c.attempted,
				keyConditions: []any{map[string]any{keyType: conditionReady, keyStatus: "False", keyMessage: "Attempted revision: " + c.attempted}}},
		}
		repo := map[string]any{keyStatus: map[string]any{"artifact": map[string]any{"revision": "main@sha1:" + head, "lastUpdateTime": c.updated}}}
		cluster := &recordingCluster{objects: map[string]map[string]any{
			kindKonfiguration + "/flux-giantswarm/agent-platform-konfiguration": kfg,
			gitRepositoryResource + "/flux-giantswarm/giantswarm-config":        repo,
		}}
		x := &executor{opts: LiveOptions{Cluster: cluster}}
		got := check(probe)
		if err := x.sourceFollowed(context.Background(), &got, probe, movedAt.Add(c.after)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got.Mark != c.mark || got.Message != c.message || got.Revision != c.applied {
			t.Errorf("%s: %+v, want %q %q", c.name, got, c.mark, c.message)
		}
		if !reflect.DeepEqual(cluster.shapes, []Shape{Readiness, Readiness}) {
			t.Errorf("%s asked for %v", c.name, cluster.shapes)
		}
	}
	// A Konfiguration without a Flux source has nothing to follow.
	x := &executor{opts: LiveOptions{Cluster: &recordingCluster{objects: map[string]map[string]any{
		kindKonfiguration + "/flux-giantswarm/agent-platform-konfiguration": {keySpec: map[string]any{}}}}}}
	if got, _, _ := x.run(context.Background(), probe); got.Mark != Drifted || got.Message != "names no Flux GitRepository source" {
		t.Errorf("no source: %+v", got)
	}
}

// A read mcp-kubernetes refuses to answer whole is not checked with the
// refusal in plain words — the sizes, whose limit it is — never the tool's
// JSON; the object stays named by the check.
func TestTooLargeReadsNotCheckedInPlainWords(t *testing.T) {
	cluster := &recordingCluster{err: &TooLarge{Bytes: 139264, Limit: 131072}}
	x := &executor{opts: LiveOptions{Cluster: cluster}}
	check, diffs, auth := x.run(context.Background(), render.Probe{Kind: render.HelmReleaseReady, Namespace: fluxGiantswarm, Resource: kindHelmRelease, Name: metaRelease})
	const want = "the object is larger than mcp-kubernetes answers (136 KiB, the limit is 128 KiB): the check asks for too much"
	if check.Mark != NotChecked || check.Message != want || check.Name != metaRelease || len(diffs) != 0 || auth != nil {
		t.Errorf("%+v (diffs %d, auth %v)", check, len(diffs), auth)
	}
}

// A rendered leaf the live object lacks under a key the capability's
// migrations name is the planned addition it is on the record — a
// definition released after the installation's values were written — not
// drift: the check and its differences read planned with the migration's
// reason, on the whole values and on a compared place alike. A leaf the
// live object holds with another value, or lacks under no key, is drift.
func TestLiveDriftUnderAMigrationKeyIsPlanned(t *testing.T) {
	const kagentKey, anthropicKey, configKey, maxTokens = "kagent", "anthropic", "config", "maxTokens"
	const leaf, reason = kagentKey + ".providers." + anthropicKey + "." + configKey + "." + maxTokens, "Added: the cap · M34"
	lv := &liveRender{values: map[string]string{renderedLeaf: "2", leaf: "32000"},
		file: &fileDiff{path: "management-clusters/x/apps/agent-platform/" + configMapPatch, kind: definitions.KindConfigMap},
		migs: readMigrations([]definitions.Migration{{Key: "configmap:" + leaf, Reason: reason}}, nil)}
	withProviders := func(providers map[string]any) *recordingCluster {
		// The meta chart's values hold kagent's providers under kagent, and
		// kagent's own HelmRelease forwards them flat at spec.values.providers.
		values := map[string]any{kagentKey: map[string]any{"replicas": "2"}}
		if providers != nil {
			values[kagentKey].(map[string]any)["providers"] = providers
			values["providers"] = providers
		}
		return &recordingCluster{objects: map[string]map[string]any{kindHelmRelease + "/" + testNamespace + "/" + testRelease: {keySpec: map[string]any{valuesKey: values}}}}
	}
	whole := render.Probe{Kind: render.Drift, Namespace: testNamespace, Resource: kindHelmRelease, Name: testRelease}
	place := render.Probe{Kind: render.Drift, Namespace: testNamespace, Resource: kindHelmRelease, Name: testRelease,
		Expect: render.Expectation{Compare: []render.Comparison{{Live: "spec.values.providers", Rendered: "kagent.providers"}}}}
	capped := map[string]any{anthropicKey: map[string]any{configKey: map[string]any{maxTokens: "32000"}}}
	uncapped := map[string]any{anthropicKey: map[string]any{configKey: map[string]any{}}}
	other := map[string]any{anthropicKey: map[string]any{configKey: map[string]any{maxTokens: "8192"}}}
	for _, c := range []struct {
		name    string
		probe   render.Probe
		cluster *recordingCluster
		mark    Mark
		message string
		planned string
	}{
		{"the leaf absent from the values", whole, withProviders(nil), Planned, "1 planned change(s)", reason},
		{"the leaf absent from the place", place, withProviders(uncapped), Planned, "1 planned change(s)", reason},
		{"the place itself absent", place, withProviders(nil), Drifted, "1 difference(s)", ""},
		{"the leaf with another value", whole, withProviders(other), Drifted, "1 difference(s)", ""},
		{"the leaf present", place, withProviders(capped), AsDefined, "equal to the render", ""},
	} {
		x := &executor{opts: LiveOptions{Cluster: c.cluster}, lv: lv}
		check, diffs, _ := x.run(context.Background(), c.probe)
		if check.Mark != c.mark || check.Message != c.message {
			t.Errorf("%s: %q %q, want %q %q", c.name, check.Mark, check.Message, c.mark, c.message)
		}
		if c.mark == AsDefined {
			continue
		}
		if len(diffs) != 1 || diffs[0].Planned != c.planned {
			t.Errorf("%s: %+v", c.name, diffs)
		}
		if c.mark == Planned && (diffs[0].Path != leaf || diffs[0].Rendered != "32000" || diffs[0].Current != "") {
			t.Errorf("%s: the difference: %+v", c.name, diffs[0])
		}
	}
	// A leaf absent under no key stays drift.
	lv.values[kagentKey+".newLeaf"] = "x"
	x := &executor{opts: LiveOptions{Cluster: withProviders(capped)}, lv: lv}
	if check, diffs, _ := x.run(context.Background(), whole); check.Mark != Drifted || len(diffs) != 1 || diffs[0].Planned != "" || diffs[0].Path != kagentKey+".newLeaf" {
		t.Errorf("an unnamed leaf: %+v %+v", check, diffs)
	}
	// Without a values file on the render nothing is planned.
	x = &executor{opts: LiveOptions{Cluster: withProviders(nil)}, lv: &liveRender{values: lv.values, migs: lv.migs}}
	if check, _, _ := x.run(context.Background(), whole); check.Mark != Drifted {
		t.Errorf("without the file: %+v", check)
	}
}

// A live value off the render that is what the action's commit left at its
// leaf is the render's change since the commit (giantswarm-platform-manager
// #1102): planned, out of date, naming the action. A value off the commit,
// and a leaf the live values lack that the commit wrote — empty, or with
// entries beneath it — stay drift; so does a leaf of the commit the render
// no longer carries, the old leaf of a renamed key, that the live values do
// not hold as the commit left it — an empty mapping it wrote is held by the
// entries another values source merges under it. A leaf an input drives
// reads out of date with the action's own inputs alone: handed over, it
// differs by input, and the commit's leaves the render lacks are not held.
func TestLiveDriftHeldAgainstTheCommit(t *testing.T) {
	const action, input = "reconcile-x-abc123", "some.input"
	// The leaves, and the values the render, the commit and the live values
	// hold at them.
	const (
		changed, off, empty, beneath, driven = "value-changed", "value-off", "written-empty", "written-beneath", "input-driven"
		renamed, before, after, merged       = "renamed", "before", "after", "merged-mapping"
		valueNew, valueOld, valueOff         = "new", "old", "off-commit"
	)
	rendered := map[string]string{changed: valueNew, off: valueNew, renamed + "." + after: "v", empty: "x", beneath: "x", driven: valueNew}
	committed := map[string]string{changed: valueOld, off: valueOld, renamed + "." + before: "v", empty: "", beneath + ".a": "1", driven: valueOld, merged: "{}"}
	withOldKey := func(old any) *recordingCluster {
		values := map[string]any{changed: valueOld, off: valueOff, driven: valueOld, merged: map[string]any{"memory": "256Mi"}}
		if old != nil {
			values[renamed] = map[string]any{before: old}
		}
		return &recordingCluster{objects: map[string]map[string]any{kindHelmRelease + "/" + testNamespace + "/" + testRelease: {keySpec: map[string]any{valuesKey: values}}}}
	}
	whole := render.Probe{Kind: render.Drift, Namespace: testNamespace, Resource: kindHelmRelease, Name: testRelease}
	run := func(c *recordingCluster, own bool) map[string]Difference {
		t.Helper()
		x := &executor{opts: LiveOptions{Cluster: c, CommittedBy: action, OwnInputs: own},
			lv: &liveRender{values: rendered, committed: committed, driven: map[string]string{valuesKey + "#" + driven: input}}}
		check, diffs, _ := x.run(context.Background(), whole)
		if check.Mark != Drifted {
			t.Errorf("the check: %+v", check)
		}
		out := map[string]Difference{}
		for _, d := range diffs {
			out[d.Path] = d
		}
		return out
	}
	outOfDate := func(d Difference) bool {
		return strings.HasPrefix(d.Planned, "Out of date") && strings.Contains(d.Planned, "action "+action+" committed") && strings.Contains(d.Planned, "reconcile again")
	}

	got := run(withOldKey("v"), true)
	for path, want := range map[string]bool{changed: true, off: false, renamed + "." + after: true, empty: false, beneath: false, driven: true, beneath + ".a": false} {
		d, ok := got[path]
		if !ok || outOfDate(d) != want || !want && d.Planned != "" {
			t.Errorf("%s: out of date %v, want %v: %+v (%v)", path, outOfDate(d), want, d, ok)
		}
	}
	if d := got[beneath+".a"]; d.Committed != "1" || d.Current != "" {
		t.Errorf("the leaf the commit wrote beneath one the render changed: %+v", d)
	}
	if _, ok := got[renamed+"."+before]; ok || len(got) != 7 {
		t.Errorf("the renamed key's old leaf held as the commit left it, and the empty mapping merged over, are no difference: %+v", got)
	}
	handed := run(withOldKey(nil), false)
	if d := handed[driven]; d.Planned != "" || d.Input != input {
		t.Errorf("an input's leaf with inputs handed over: %+v", d)
	}
	if _, ok := handed[renamed+"."+before]; ok || len(handed) != 6 {
		t.Errorf("with inputs handed over the commit's leaves the render lacks are not held: %+v", handed)
	}
	for current, old := range map[string]any{valueOff: valueOff, "": nil} {
		if d, ok := run(withOldKey(old), true)[renamed+"."+before]; !ok || d.Planned != "" || d.Committed != "v" || d.Current != current {
			t.Errorf("the renamed key's old leaf %q: %+v (%v)", current, d, ok)
		}
	}
}

// hangingCluster answers every read of one object never (until the context
// ends) and every other read at once.
type hangingCluster struct {
	recordingCluster
	hang string // resource/namespace/name
}

func (c *hangingCluster) Get(ctx context.Context, namespace, resource, name string, shape Shape) (map[string]any, error) {
	if resource+"/"+namespace+"/"+name == c.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.recordingCluster.Get(ctx, namespace, resource, name, shape)
}

// A read that does not answer within its bound is not checked, naming what
// did not answer and the bound; the checks that follow are read while the
// budget lasts and left unread, naming the read that hung, once it is
// spent — the call answers what it has, never the caller's deadline. Every
// check is logged with its duration. The test runs on synctest's clock: a
// read that hangs takes exactly its bound and one that answers takes none,
// however loaded the machine is; a read left unbounded hangs the bubble and
// fails the test.
func TestLiveReadsAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const hung, after, okRelease = "hung", "after", "answers"
		ready := func(name string) map[string]any {
			return map[string]any{keyStatus: map[string]any{keyConditions: []any{map[string]any{keyType: conditionReady, keyStatus: conditionTrue, keyMessage: "ok"}}}, keyMetadata: map[string]any{keyName: name}}
		}
		key := func(name string) string { return kindHelmRelease + "/" + testNamespace + "/" + name }
		cluster := &hangingCluster{hang: key(hung), recordingCluster: recordingCluster{objects: map[string]map[string]any{
			key(okRelease): ready(okRelease), key(hung): ready(hung), key(after): ready(after),
		}}}
		var logs strings.Builder
		bounded := func() LiveOptions {
			return LiveOptions{Cluster: cluster, Installation: "x", ReadTimeout: 30 * time.Millisecond, ReadBudget: 50 * time.Millisecond, Log: slog.New(slog.NewTextHandler(&logs, nil))}
		}
		probe := func(name string) render.Probe {
			return render.Probe{ID: "live-" + name, Kind: render.HelmReleaseReady, Namespace: testNamespace, Resource: kindHelmRelease, Name: name}
		}
		x := &executor{opts: bounded()}
		if c, _, _ := x.run(context.Background(), probe(okRelease)); c.Mark != AsDefined {
			t.Fatalf("a read that answers: %+v", c)
		}
		c, _, _ := x.run(context.Background(), probe(hung))
		if c.Mark != NotChecked || c.Message != "no answer within 30ms from "+kindHelmRelease+" "+testNamespace+"/"+hung {
			t.Errorf("the read that hung: %+v", c)
		}
		// The budget has 20 ms left: the next read is bounded by them and
		// hangs them away; the one after is not started.
		c, _, _ = x.run(context.Background(), probe(hung))
		if c.Mark != NotChecked || c.Message != "no answer within 20ms from "+kindHelmRelease+" "+testNamespace+"/"+hung {
			t.Errorf("the read bounded by the rest of the budget: %+v", c)
		}
		c, _, _ = x.run(context.Background(), probe(after))
		if c.Mark != NotChecked || c.Message != "not read: the live verify's read budget of 50ms is spent; the last read that did not answer: "+kindHelmRelease+" "+testNamespace+"/"+hung {
			t.Errorf("a read after the budget: %+v", c)
		}
		// A caller's own context ending is not a read that hung.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if c, _, _ := (&executor{opts: LiveOptions{Cluster: cluster, ReadTimeout: time.Second}}).run(ctx, probe(hung)); c.Mark != NotChecked || !strings.Contains(c.Message, "context canceled") {
			t.Errorf("the caller's context: %+v", c)
		}
		// The whole dimension answers, and every check is logged with its duration.
		x = &executor{opts: bounded(), lv: &liveRender{probes: []render.Probe{probe(okRelease), probe(hung), probe(after)}}}
		logs.Reset()
		dim := x.dimension(context.Background(), definitions.Dimension{ID: "live-" + hung, Kind: definitions.KindLive})
		if dim.Mark != NotChecked || !strings.HasPrefix(dim.Reason, "no answer within 30ms from ") {
			t.Errorf("the dimension: %+v", dim)
		}
		for _, want := range []string{"msg=live_check", "probe=live-" + hung, "duration_ms=", "mark=\"not checked\""} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("the log lacks %q:\n%s", want, logs.String())
			}
		}
	})
}

// A read muster refuses because it registers no server for the installation
// is not checked: by design on an installation the hub keeps to browsing,
// whose servers it never registers, so no gap; on any other, the missing
// server named and a gap.
func TestNoServerIsByDesignOnABrowseOnlyInstallation(t *testing.T) {
	const server = "elver-mcp-kubernetes"
	probe := render.Probe{ID: "live-releases", Kind: render.HelmReleaseReady, Namespace: testNamespace, Resource: kindHelmRelease, Name: "agent-platform"}
	dim := definitions.Dimension{ID: probe.ID, Kind: definitions.KindLive}
	cluster := &recordingCluster{err: &NoServer{Server: server}}
	browsing := &executor{opts: LiveOptions{Cluster: cluster, Installation: "elver", BrowseOnly: true}, lv: &liveRender{probes: []render.Probe{probe}}}
	d := browsing.dimension(t.Context(), dim)
	if d.Mark != NotChecked || d.Reason != ReasonBrowseOnly || !d.ByDesign || !NotCheckedByDesign(d.Live.Checks[0]) {
		t.Errorf("browse-only: mark %q, reason %q, by design %t", d.Mark, d.Reason, d.ByDesign)
	}
	other := &executor{opts: LiveOptions{Cluster: cluster, Installation: "finch"}, lv: &liveRender{probes: []render.Probe{probe}}}
	d = other.dimension(t.Context(), dim)
	if d.Mark != NotChecked || d.ByDesign || NotCheckedByDesign(d.Live.Checks[0]) || !strings.HasPrefix(d.Reason, NoServerPrefix) || !strings.Contains(d.Reason, server) {
		t.Errorf("not browse-only: mark %q, reason %q, by design %t", d.Mark, d.Reason, d.ByDesign)
	}
}
