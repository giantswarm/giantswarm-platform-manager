package e2e

// The fakes of the live tools: the platform's identity provider (a Dex that
// signs ID tokens and publishes its key set), muster's aggregator with the
// installations' kubernetes tools behind call_tool, and the installation
// itself — its objects built from the definition's own probes, so a render
// and its installation agree unless a test changes one.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/internal/platformctl/muster/mustertest"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The keys of the fake installation's objects.
const (
	statusKey     = "status"
	conditionsKey = "conditions"
	metadataKey   = "metadata"
	typeKey       = "type"
)

// The persons of the live tools, as the identity provider names them, and
// the two audiences the live tools trust: the platform's own client and the
// one the registration requires of muster.
const (
	liveAudience         = "agent-platform"
	liveRequiredAudience = "dex-k8s-authenticator"
	liveAdmin            = "admin@example.test"
	liveViewer           = "viewer@example.test"
	// liveStranger has an account at the hub but none on the installation:
	// muster answers auth_required for its kubernetes server.
	liveStranger = "stranger@example.test"
	// kubernetesFamily is the muster family the fake installation's tools
	// are under, and instanceArg the argument that selects it.
	kubernetesFamily = "kubernetes"
	instanceArg      = "management_cluster"
	// memberTemplate names the member that serves an installation, as the
	// platform's agent-platform-mcps chart names the servers.
	memberTemplate = "{{ .Installation }}-mcp-kubernetes"
)

// The kubernetes tools' operations behind the family.
const (
	opGet          = "get"
	opList         = "list"
	opAPIResources = "api_resources"
)

// The output formats of mcp-kubernetes's get and list a read asks for.
const (
	outputSlim   = "slim"
	outputNormal = "normal"
	outputFull   = "full"
)

// fakeDex is the platform identity provider: it signs ID tokens for the
// persons and publishes its key set over TLS under its own CA.
type fakeDex struct {
	*httptest.Server
	key    *rsa.PrivateKey
	kid    string
	issuer string
}

func newFakeDex(t *testing.T) *fakeDex {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDex{key: key, kid: "k1"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /dex/keys", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: d.kid, Algorithm: string(jose.RS256), Use: "sig"}}})
	})
	mux.HandleFunc("GET /dex/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"issuer": d.issuer, "jwks_uri": d.issuer + "/keys", "authorization_endpoint": d.issuer + "/auth", "token_endpoint": d.issuer + "/token", "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	d.Server = httptest.NewTLSServer(mux)
	t.Cleanup(d.Close)
	d.issuer = d.URL + "/dex"
	return d
}

// token is an ID token for email, the shape muster forwards: sub, email, the
// audiences, one hour to live unless told otherwise.
func (d *fakeDex) token(t *testing.T, email string, aud []string, ttl time.Duration) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: d.key}, (&jose.SignerOptions{}).WithHeader("kid", d.kid).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	claims := jwt.Claims{Issuer: d.issuer, Subject: "sub-" + strings.SplitN(email, "@", 2)[0], Audience: aud, IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(ttl))}
	raw, err := jwt.Signed(signer).Claims(claims).Claims(map[string]any{"email": email, "email_verified": true}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// personOf is the email of a bearer the fake Dex issued — the fake muster
// trusts it, the manager under test validated it.
func personOf(bearer string) string {
	parts := strings.Split(bearer, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Email string `json:"email"`
	}
	_ = json.Unmarshal(payload, &claims)
	return claims.Email
}

// fakeInstallation is one installation's objects and the APIs its
// apiserver serves.
type fakeInstallation struct {
	mu      sync.Mutex
	objects map[string]map[string]any // kind|namespace|name, kind lowercased
	apis    []apiResource             // what discovery lists
	// forbidden are the objects no person may read, by objectKey.
	forbidden map[string]bool
	// version is the apiserver's last resourceVersion: every write of an
	// object moves it and stamps the object with it.
	version int
}

// written stamps obj with the next resourceVersion, as the apiserver does on
// every write. The caller holds f.mu.
func (f *fakeInstallation) written(obj map[string]any) {
	f.version++
	meta, _ := obj[metadataKey].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		obj[metadataKey] = meta
	}
	meta[resourceVersionKey] = strconv.Itoa(f.version)
}

// resourceVersionKey is the apiserver's version of an object.
const resourceVersionKey = "resourceVersion"

// apiResource is one API resource discovery lists, as mcp-kubernetes's
// api_resources answers it.
type apiResource struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Group      string   `json:"group"`
	Version    string   `json:"version"`
	Namespaced bool     `json:"namespaced"`
	Verbs      []string `json:"verbs"`
}

func newFakeInstallation() *fakeInstallation {
	return &fakeInstallation{objects: map[string]map[string]any{}, forbidden: map[string]bool{}}
}

// serveAPI makes discovery list the resource of the group at the version.
func (f *fakeInstallation) serveAPI(group, version, resource, kind string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.apis = append(f.apis, apiResource{Name: resource, Kind: kind, Group: group, Version: version, Namespaced: true, Verbs: []string{opGet}})
}

// unserveAPI takes the resource out of discovery: the apiserver no longer
// serves it (or does not yet).
func (f *fakeInstallation) unserveAPI(group, resource string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.apis = slices.DeleteFunc(f.apis, func(r apiResource) bool { return r.Group == group && r.Name == resource })
}

// apiResources is what discovery lists, the group's only when one is asked.
func (f *fakeInstallation) apiResources(group string) []apiResource {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []apiResource{}
	for _, r := range f.apis {
		if group == "" || r.Group == group {
			out = append(out, r)
		}
	}
	return out
}

func objectKey(kind, namespace, name string) string {
	return strings.ToLower(kind) + "|" + namespace + "|" + name
}

// put stores an object by kind, namespace and name, merging conditions onto
// an object already there (several probes name one object).
func (f *fakeInstallation) put(kind, namespace, name string, obj map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := objectKey(kind, namespace, name)
	meta := map[string]any{nameKey: name}
	if namespace != "" {
		meta["namespace"] = namespace
	}
	if existing, ok := f.objects[key]; ok {
		if m, ok := existing[metadataKey].(map[string]any); ok {
			for k, v := range m {
				meta[k] = v
			}
		}
		existing = mergeMaps(existing, obj)
		existing[metadataKey] = meta
		f.written(existing)
		f.objects[key] = existing
		return
	}
	obj[metadataKey] = mergeMaps(meta, obj[metadataKey])
	obj["kind"] = kind
	f.written(obj)
	f.objects[key] = obj
}

// mergeMaps merges over into base (conditions appended, maps merged).
func mergeMaps(base map[string]any, over any) map[string]any {
	om, ok := over.(map[string]any)
	if !ok {
		return base
	}
	if base == nil {
		base = map[string]any{}
	}
	for k, v := range om {
		if k == conditionsKey {
			bl, _ := base[k].([]any)
			ol, _ := v.([]any)
			base[k] = append(bl, ol...)
			continue
		}
		if vm, ok := v.(map[string]any); ok {
			bm, _ := base[k].(map[string]any)
			base[k] = mergeMaps(bm, vm)
			continue
		}
		base[k] = v
	}
	return base
}

// edit changes one object in place.
func (f *fakeInstallation) edit(kind, namespace, name string, change func(obj map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if obj, ok := f.objects[objectKey(kind, namespace, name)]; ok {
		change(obj)
		f.written(obj)
	}
}

func (f *fakeInstallation) get(kind, namespace, name string) (map[string]any, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	obj, ok := f.objects[objectKey(kind, namespace, name)]
	return obj, ok
}

func (f *fakeInstallation) list(kind, namespace, selector string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for key, obj := range f.objects {
		if !strings.HasPrefix(key, strings.ToLower(kind)+"|"+namespace+"|") {
			continue
		}
		if selector != "" && !matches(obj, selector) {
			continue
		}
		out = append(out, obj)
	}
	sort.Slice(out, func(i, j int) bool { return fmt.Sprint(out[i][metadataKey]) < fmt.Sprint(out[j][metadataKey]) })
	return out
}

func matches(obj map[string]any, selector string) bool {
	labels, _ := obj[metadataKey].(map[string]any)["labels"].(map[string]any)
	for _, kv := range strings.Split(selector, ",") {
		k, v, _ := strings.Cut(kv, "=")
		if fmt.Sprint(labels[k]) != v {
			return false
		}
	}
	return true
}

// fieldsMatch says whether obj matches a field selector of metadata.name and
// metadata.namespace terms, as the apiserver selects every resource by them.
func fieldsMatch(obj map[string]any, selector string) bool {
	if selector == "" {
		return true
	}
	meta, _ := obj[metadataKey].(map[string]any)
	for _, kv := range strings.Split(selector, ",") {
		k, v, _ := strings.Cut(kv, "=")
		field, ok := strings.CutPrefix(k, metadataKey+".")
		if !ok || fmt.Sprint(meta[field]) != v {
			return false
		}
	}
	return true
}

// filterMatches is mcp-kubernetes's client-side filter of a list: every path
// of filter (dotted, no wildcard) holds a value whose decimal or string form
// is the filter's, read on the object as the apiserver holds it — before the
// output drops a field.
func filterMatches(obj map[string]any, filter map[string]any) bool {
	for path, want := range filter {
		var v any = obj
		for _, k := range strings.Split(path, ".") {
			m, _ := v.(map[string]any)
			v = m[k]
		}
		if v == nil || fmt.Sprint(v) != fmt.Sprint(want) {
			return false
		}
	}
	return true
}

func conditionTrue(condition string) map[string]any {
	return map[string]any{statusKey: map[string]any{conditionsKey: []any{map[string]any{typeKey: condition, statusKey: statusTrue, message: "ok"}}}}
}

// populate fills the installation as the definition rendered it: an object
// per probe, healthy, and the values the drift probes read equal to the
// rendered values file.
func (f *fakeInstallation) populate(t *testing.T, installation string, res *render.Result, valuesFile string) {
	t.Helper()
	var values map[string]any
	if err := yaml.Unmarshal([]byte(valuesFile), &values); err != nil {
		t.Fatal(err)
	}
	at := func(path string) any {
		var v any = values
		for _, k := range strings.Split(path, ".") {
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v = m[k]
		}
		return v
	}
	for _, p := range res.Probes {
		kind, _, _ := strings.Cut(p.Resource, ".")
		switch p.Kind {
		case render.HelmReleaseReady:
			obj := conditionTrue("Ready")
			switch p.Name {
			case "agent-platform":
				obj[specKey] = map[string]any{"valuesFrom": []any{map[string]any{"kind": "ConfigMap", "name": "agent-platform-konfiguration", "valuesKey": "configmap-values.yaml"}},
					"values": map[string]any{"gitops": map[string]any{"namespace": p.Namespace}}}
				bulky(obj)
				f.put("ConfigMap", p.Namespace, "agent-platform-konfiguration", map[string]any{"data": map[string]any{"configmap-values.yaml": valuesFile}})
			case "kagent":
				obj[specKey] = map[string]any{"values": map[string]any{"providers": at("kagent.providers")}}
			}
			// Flux reconciled the spec it reads: Ready and the status
			// observed the object's generation.
			meta, _ := obj[metadataKey].(map[string]any)
			obj[metadataKey] = mergeMaps(meta, map[string]any{generationKey: 1})
			obj[statusKey].(map[string]any)[observedGenerationKey] = 1
			obj[statusKey].(map[string]any)[conditionsKey].([]any)[0].(map[string]any)[observedGenerationKey] = 1
			f.put(kind, p.Namespace, p.Name, obj)
		case render.Condition:
			f.put(kind, p.Namespace, p.Name, conditionTrue(p.Expect.Condition))
		case render.AnyCondition:
			f.put(kind, p.Namespace, "default-model-config", conditionTrue(p.Expect.Condition))
		case render.PodsRunning:
			first, _, _ := strings.Cut(p.Name, ",")
			_, app, _ := strings.Cut(first, "=")
			f.put(kind, p.Namespace, app+"-0", map[string]any{metadataKey: map[string]any{"labels": labelsOf(p.Name)}, statusKey: map[string]any{"phase": "Running"}})
		case render.APIServed:
			// Discovery lists the resource at its preferred version only:
			// v1 from Kubernetes 1.37 on, where v1beta1 is served as well.
			resource, group, _ := strings.Cut(p.Resource, ".")
			f.serveAPI(group, "v1", resource, "PodCertificateRequest")
		case render.SecretLoaded:
			// The Secret written before the container that reads it started:
			// the container holds its value.
			f.put(kind, p.Namespace, p.Name, map[string]any{metadataKey: map[string]any{managedFieldsKey: []any{dataWrite(dataWritten)}}, dataKey: map[string]any{render.DexSecretKey: "***"}})
			f.put("Pod", p.Namespace, podOf(p), map[string]any{metadataKey: map[string]any{"labels": labelsOf(p.Expect.Pods)}, statusKey: map[string]any{"phase": "Running",
				"containerStatuses": []any{map[string]any{nameKey: p.Expect.Container, "state": map[string]any{"running": map[string]any{startedAtKey: containerStarted}}}}}})
		case render.SourceFollowed:
			// The Konfiguration on its GitRepository's commit, a commit of the
			// configs repository from before any merge of the tests.
			f.put(kind, p.Namespace, p.Name, map[string]any{specKey: map[string]any{"reconciliation": map[string]any{"interval": "1m"},
				"sources": map[string]any{"flux": map[string]any{"gitRepository": map[string]any{nameKey: configsSource}}}}})
			f.put("GitRepository", p.Namespace, configsSource, map[string]any{specKey: map[string]any{"url": sourceURL(acmeConfigs)}})
			f.applyConfigs(p.Namespace, p.Name, configsBefore)
		case render.ResourcePresent:
			obj := map[string]any{}
			if len(p.Expect.Keys) > 0 {
				data := map[string]any{}
				for _, k := range p.Expect.Keys {
					data[k] = "***"
				}
				obj["data"] = data
			}
			f.put(kind, p.Namespace, p.Name, obj)
		case render.Drift:
			if kind != "ConfigMap" {
				continue
			}
			server := at("muster.muster.oauth.server")
			config, err := yaml.Marshal(map[string]any{"aggregator": map[string]any{"oauth": map[string]any{"server": server}}})
			if err != nil {
				t.Fatal(err)
			}
			f.put("ConfigMap", p.Namespace, p.Name, map[string]any{"data": map[string]any{"config.yaml": string(config)}})
		}
	}
	_ = installation
}

// configsSource is the GitRepository of the configs repository the
// Konfiguration renders from; configsBefore a commit of it from before any
// merge of the tests.
const (
	configsSource = "giantswarm-config"
	configsBefore = "6aeb7ac319a0d15007a8d4342dbbd7f2fadb9c63"
)

// sourceURL is the URL Flux's GitRepository follows repository at, as the
// platform writes it.
func sourceURL(repository string) string {
	return "ssh://git@ssh.github.com:443/" + repository + ".git"
}

// applyConfigs has the Konfiguration namespace/name apply commit of its
// configs repository: the GitRepository's artifact at the commit, the
// Konfiguration's applied and attempted revision too.
func (f *fakeInstallation) applyConfigs(namespace, name, commit string) {
	f.put("GitRepository", namespace, configsSource, map[string]any{statusKey: map[string]any{"artifact": map[string]any{"revision": "main@sha1:" + commit, "lastUpdateTime": dataWritten}}})
	f.put("Konfiguration", namespace, name, map[string]any{statusKey: map[string]any{"lastAppliedRevision": commit, "lastAttemptedRevision": commit}})
}

// followConfigs has the GitRepository of the configs repository follow
// repository.
func (f *fakeInstallation) followConfigs(namespace, repository string) {
	f.put("GitRepository", namespace, configsSource, map[string]any{specKey: map[string]any{"url": sourceURL(repository)}})
}

// release has HelmRelease namespace/name run a new Helm release, deployed
// now with values of digest: the newest of its history, the one before it
// superseded, and the history truncated as helm-controller does
// (Snapshots.Truncate, helm-controller api v2 snapshot_types.go): the newest
// release and every one after it down to the previous deployed or
// superseded one.
func (f *fakeInstallation) release(namespace, name, digest string) {
	// Flux deploys a merge's values seconds after the merge at the earliest:
	// the next whole second, at least.
	f.releaseAt(namespace, name, digest, time.Now().Add(time.Second))
}

// releaseAt is release with the release deployed at deployedAt.
func (f *fakeInstallation) releaseAt(namespace, name, digest string, deployedAt time.Time) {
	f.releaseVersion(namespace, name, digest, 0, deployedAt)
}

// releaseVersion is releaseAt with the Helm release's version: the one after
// the newest of the history when version is 0.
func (f *fakeInstallation) releaseVersion(namespace, name, digest string, version int, deployedAt time.Time) {
	f.edit(helmReleaseKind, namespace, name, func(obj map[string]any) {
		status := obj[statusKey].(map[string]any)
		history, _ := status["history"].([]any)
		newest := 0
		for _, h := range history {
			entry := h.(map[string]any)
			entry[statusKey] = releaseSuperseded
			if v, ok := entry["version"].(int); ok && v > newest {
				newest = v
			}
		}
		if version == 0 {
			version = newest + 1
		}
		history = append([]any{map[string]any{"chartName": name, "chartVersion": "4.50.0", "digest": strings.Repeat("cd", 32), nameKey: name, namespaceKey: platformNamespace,
			statusKey: releaseDeployed, "version": version, "lastDeployed": deployedAt.UTC().Format(time.RFC3339), "configDigest": digest}}, history...)
		slices.SortFunc(history, func(a, b any) int { return b.(map[string]any)["version"].(int) - a.(map[string]any)["version"].(int) })
		for i := 1; i < len(history); i++ {
			if state := history[i].(map[string]any)[statusKey]; state == releaseDeployed || state == releaseSuperseded {
				history = history[:i+1]
				break
			}
		}
		status["history"] = history
	})
}

// forbid has the apiserver refuse every person the read of object kind
// namespace/name.
func (f *fakeInstallation) forbid(kind, namespace, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forbidden[objectKey(kind, namespace, name)] = true
}

// allow has the apiserver let every person read object kind namespace/name
// again after forbid.
func (f *fakeInstallation) allow(kind, namespace, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.forbidden, objectKey(kind, namespace, name))
}

// isForbidden says whether no person may read object kind namespace/name.
func (f *fakeInstallation) isForbidden(kind, namespace, name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.forbidden[objectKey(kind, namespace, name)]
}

// take removes object kind namespace/name from the installation and returns
// it: an object Flux has not created yet.
func (f *fakeInstallation) take(kind, namespace, name string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := objectKey(kind, namespace, name)
	obj := f.objects[key]
	delete(f.objects, key)
	return obj
}

// install has Flux create HelmRelease obj, as take returned it, at the next
// whole second, and Helm install its first release with values of digest:
// release v1 alone in the history.
func (f *fakeInstallation) install(obj map[string]any, digest string) {
	at := time.Now().Add(time.Second)
	f.mu.Lock()
	meta := obj[metadataKey].(map[string]any)
	f.objects[objectKey(helmReleaseKind, meta["namespace"].(string), meta[nameKey].(string))] = obj
	f.mu.Unlock()
	f.recreate(meta["namespace"].(string), meta[nameKey].(string), at)
	f.releaseAt(meta["namespace"].(string), meta[nameKey].(string), digest, at)
}

// recreate has HelmRelease namespace/name created at created with no
// release history: Flux created it again, or it is new.
func (f *fakeInstallation) recreate(namespace, name string, created time.Time) {
	f.edit(helmReleaseKind, namespace, name, func(obj map[string]any) {
		obj[metadataKey].(map[string]any)[creationTimestampKey] = created.UTC().Format(time.RFC3339)
		obj[statusKey].(map[string]any)["history"] = []any{}
	})
}

// reinstall has Flux uninstall HelmRelease namespace/name's release and
// install it again now with values of digest: helm-controller clears the
// history at an install (internal/reconcile/install.go, ClearHistory), and
// Helm counts from v1 again.
func (f *fakeInstallation) reinstall(namespace, name, digest string) {
	f.edit(helmReleaseKind, namespace, name, func(obj map[string]any) {
		obj[statusKey].(map[string]any)["history"] = []any{}
	})
	f.release(namespace, name, digest)
}

// relabelValues has the manager that owns the data of the meta chart's
// values ConfigMap in namespace change its revision label alone at at, as
// konfigure does on every commit of the configs repository: one
// managed-fields entry owns the data and the label, its time at.
func (f *fakeInstallation) relabelValues(namespace string, at time.Time) {
	f.edit("ConfigMap", namespace, platformValuesConfigMap, func(obj map[string]any) {
		meta := obj[metadataKey].(map[string]any)
		meta["labels"] = map[string]any{"configuration.giantswarm.io/revision": strings.Repeat("ef", 20)}
		entry := dataWrite(at.UTC().Format(time.RFC3339))
		entry["fieldsV1"].(map[string]any)["f:metadata"] = map[string]any{"f:labels": map[string]any{"f:configuration.giantswarm.io/revision": map[string]any{}}}
		meta[managedFieldsKey] = []any{entry}
	})
}

// staleValues has the meta chart's values ConfigMap in namespace hold values
// other than the rendered ones: rowan's domain and hosts under another one —
// global.domain among them, a leaf no newer definition plans to change, so
// the drift check reads the values as off the render, not as planned.
func (f *fakeInstallation) staleValues(t *testing.T, namespace string) {
	t.Helper()
	f.edit("ConfigMap", namespace, platformValuesConfigMap, func(obj map[string]any) {
		data := obj[dataKey].(map[string]any)
		values := data[platformValuesKey].(string)
		if !strings.Contains(values, "domain: rowan.acme.test\n") {
			t.Fatalf("the values ConfigMap names not rowan's domain")
		}
		data[platformValuesKey] = strings.ReplaceAll(values, "rowan.acme.test", "stale.acme.test")
	})
}

// The ConfigMap the meta chart's HelmRelease reads its values from, and its key.
const (
	platformValuesConfigMap = "agent-platform-konfiguration"
	platformValuesKey       = "configmap-values.yaml"
)

// The generation of an object, and the one its controller observed.
const (
	generationKey         = "generation"
	observedGenerationKey = "observedGeneration"
)

// changeSpec has a parent release rewrite HelmRelease namespace/name's spec:
// its generation one up, its Ready condition and status still on the
// generation Flux observed before.
func (f *fakeInstallation) changeSpec(namespace, name string) {
	f.edit(helmReleaseKind, namespace, name, func(obj map[string]any) {
		meta := obj[metadataKey].(map[string]any)
		meta[generationKey] = meta[generationKey].(int) + 1
	})
}

// reconcile has Flux reconcile HelmRelease namespace/name's spec: its Ready
// condition and status observe its generation.
func (f *fakeInstallation) reconcile(namespace, name string) {
	f.edit(helmReleaseKind, namespace, name, func(obj map[string]any) {
		generation := obj[metadataKey].(map[string]any)[generationKey]
		status := obj[statusKey].(map[string]any)
		status[observedGenerationKey] = generation
		for _, c := range status[conditionsKey].([]any) {
			c.(map[string]any)[observedGenerationKey] = generation
		}
	})
}

// failRelease marks release version of HelmRelease namespace/name failed
// in its history.
func (f *fakeInstallation) failRelease(namespace, name string, version int) {
	f.edit(helmReleaseKind, namespace, name, func(obj map[string]any) {
		for _, h := range obj[statusKey].(map[string]any)["history"].([]any) {
			if entry := h.(map[string]any); entry["version"] == version {
				entry[statusKey] = "failed"
			}
		}
	})
}

// creationTimestampKey is when the apiserver created an object.
const creationTimestampKey = "creationTimestamp"

// The statuses of a Helm release in a HelmRelease's history.
const (
	releaseDeployed   = "deployed"
	releaseSuperseded = "superseded"
)

// The digests of the values the platform's meta chart release ran with:
// before the tests' merges, and with the values a merge wrote.
const (
	valuesBefore = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	valuesMerged = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

// When the fake installation's Secrets that a container reads at start were
// written, and when those containers started: after the write.
const (
	dataWritten      = "2026-09-23T16:21:23Z"
	containerStarted = "2026-09-23T16:44:13Z"
	managedFieldsKey = "managedFields"
	dataKey          = "data"
	startedAtKey     = "startedAt"
	specKey          = "spec"
)

// dataWrite is a managed-fields entry of the manager that wrote a Secret's
// data at the time.
func dataWrite(at string) map[string]any {
	return map[string]any{"manager": "kustomize-controller", "operation": "Apply", "time": at,
		"fieldsV1": map[string]any{"f:data": map[string]any{".": map[string]any{}, "f:secret": map[string]any{}}}}
}

// podOf is the one pod a SecretLoaded probe's selector matches.
func podOf(p render.Probe) string { return p.Expect.Container + "-0" }

// labelsOf are the labels a label selector of k=v terms asks for.
func labelsOf(selector string) map[string]any {
	labels := map[string]any{}
	for _, kv := range strings.Split(selector, ",") {
		k, v, _ := strings.Cut(kv, "=")
		labels[k] = v
	}
	return labels
}

// responseLimit is mcp-kubernetes's cap on a tool's answer (mcp-toolkit's
// responsecap middleware, mounted with its default): a larger answer is
// refused whole, muster relays the refusal.
const responseLimit = 128 * 1024

// lastAppliedAnnotation duplicates the manifest on every object kubectl applied.
const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// capped is a tool's result as mcp-kubernetes's response cap relays it: a
// text over the limit becomes the typed response_too_large refusal and the
// result an error, as the middleware phrases it.
func capped(res *mcp.CallToolResult) *mcp.CallToolResult {
	for i, c := range res.Content {
		t, ok := mcp.AsTextContent(c)
		if !ok || len(t.Text) <= responseLimit {
			continue
		}
		payload, err := json.Marshal(map[string]any{"error": "response_too_large", "bytes": len(t.Text), "limit": responseLimit,
			"message": fmt.Sprintf("response is %d bytes, exceeds %d byte limit", len(t.Text), responseLimit),
			"hint":    "narrow the query: tighten filters, reduce the time range, or request fewer items"})
		if err != nil {
			return mcp.NewToolResultError(err.Error())
		}
		res.Content[i] = mcp.NewTextContent(string(payload))
		res.IsError = true
	}
	return res
}

// shaped is an object as mcp-kubernetes answers it for the output asked:
// full and wide as the apiserver holds it; normal without the bookkeeping
// (the managed fields, the last-applied configuration, the generation); slim
// — the tool's default — without a HelmRelease's values and history either.
// A copy: the installation's object stays whole.
func shaped(obj map[string]any, output string) map[string]any {
	out := deepCopy(obj)
	if output == outputFull || output == "wide" {
		return out
	}
	if meta, ok := out[metadataKey].(map[string]any); ok {
		delete(meta, "managedFields")
		delete(meta, generationKey)
		delete(meta, resourceVersionKey)
		if annotations, ok := meta["annotations"].(map[string]any); ok {
			delete(annotations, lastAppliedAnnotation)
		}
	}
	if output == outputNormal {
		return out
	}
	if kind, _ := out["kind"].(string); kind == helmReleaseKind {
		if spec, ok := out[specKey].(map[string]any); ok {
			delete(spec, "values")
		}
		if status, ok := out[statusKey].(map[string]any); ok {
			delete(status, "history")
		}
	}
	return out
}

func deepCopy(obj map[string]any) map[string]any {
	b, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

// bulky makes a HelmRelease as large as the platform's meta chart release is
// on the apiserver: the managed fields and the last-applied configuration of
// the size the apiserver keeps for it, and Flux's history — over the response
// cap whole, within it without the bookkeeping.
func bulky(obj map[string]any) {
	fields := strings.Repeat(`{"f:spec":{"f:values":{"f:kagent":{"f:providers":{}}}}},`, 1500)
	obj[metadataKey] = map[string]any{
		// Created long before the tests' merges, and its releases after it.
		creationTimestampKey: "2026-09-01T06:00:00Z",
		"annotations":        map[string]any{lastAppliedAnnotation: `{"apiVersion":"helm.toolkit.fluxcd.io/v2","kind":"HelmRelease","spec":` + fields + `}`},
		"managedFields":      []any{map[string]any{"manager": "helm-controller", "operation": "Apply", "fieldsType": "FieldsV1", "fieldsV1": fields}},
	}
	// Flux keeps the newest release and the previous successful one.
	var history []any
	for i := 8; i < 10; i++ {
		state := releaseSuperseded
		if i == 9 {
			state = releaseDeployed
		}
		history = append(history, map[string]any{"chartName": platformRelease, "chartVersion": fmt.Sprintf("4.4%d.0", i), "digest": strings.Repeat("ab", 32), nameKey: platformRelease, "namespace": platformNamespace, statusKey: state, "version": i + 1,
			"lastDeployed": fmt.Sprintf("2026-09-23T%02d:00:00Z", 6+i), "configDigest": valuesBefore})
	}
	obj[statusKey].(map[string]any)["history"] = history
}

// musterCall is one kubernetes tool call the fake muster saw, by person.
type musterCall struct {
	Person string
	Tool   string
	Args   map[string]any
}

// fakeMuster is muster's aggregator as the manager's loop-back reaches it:
// an MCP endpoint whose bearer names the person and the installation's
// kubernetes tools under a family behind call_tool — nothing of the
// manager's own: the loop-back reads installations, never GitHub. The admin
// reads everything, the viewer is forbidden Secrets, the stranger is not
// connected to the installation.
type fakeMuster struct {
	*httptest.Server
	// insts are the installations behind the family, by the instance argument.
	insts map[string]*fakeInstallation

	mu    sync.Mutex
	calls []musterCall
	// urlElicitations are the sign-ins muster asked as URL elicitation and the
	// answers it got, oldest first; connected are the persons whose
	// sign-in an accepted answer completed.
	urlElicitations []musterSignIn
	connected       map[string]bool
	// signsIn is the person muster asks to sign in; liveStranger when empty.
	signsIn string
}

// musterSignIn is one call_tool of a person not connected that muster's sign-in
// decided: asked as URL elicitation, or answered.
type musterSignIn struct {
	Tool         string
	Args         map[string]any
	RequestState string
	Answer       mcp.ElicitationResponseAction
}

// The sign-in muster asks a person not connected for as URL elicitation.
const (
	musterSignInKey   = "muster_sign_in"
	musterSignInState = "muster-sign-in-state"
	musterSignInURL   = "https://muster.example.test/oauth/proxy/start?state=elicited"
)

// signIn is muster asking a person not connected to the installation for
// the sign-in as URL elicitation, from 2026-07-28 when the call declares
// it: an accepted answer with muster's requestState completes it and runs
// the call; any other call goes on to auth_required.
func (m *fakeMuster) signIn(next mcpserver.ToolHandlerFunc) mcpserver.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		person, _ := ctx.Value(personKey{}).(string)
		if req.Params.Name != "call_tool" || person != m.signInPerson() || m.isConnected(person) {
			return next(ctx, req)
		}
		call := musterSignIn{Tool: req.GetString("name", ""), RequestState: req.Params.RequestState}
		call.Args, _ = req.GetArguments()["arguments"].(map[string]any)
		answer := mcpserver.ElicitationResponse(req.Params.InputResponses, musterSignInKey)
		info := mcpserver.RequestProtocolInfoFromContext(ctx)
		declared := info != nil && info.ClientCapabilities != nil && info.ClientCapabilities.Elicitation != nil && info.ClientCapabilities.Elicitation.URL != nil
		switch {
		case answer != nil && req.Params.RequestState == musterSignInState:
			call.Answer = answer.Action
			m.record(call)
			if answer.Action != mcp.ElicitationResponseActionAccept {
				return mcp.NewToolResultError("The tool did not run: the person answered " + string(answer.Action) + " to signing in."), nil
			}
			m.mu.Lock()
			m.connected[person] = true
			m.mu.Unlock()
			return next(ctx, req)
		case declared:
			m.record(call)
			server, _ := call.Args[instanceArg].(string)
			return mcpserver.NewInputRequestBuilder(musterSignInState).Elicit(musterSignInKey, mcp.ElicitationParams{
				Mode:    mcp.ElicitationModeURL,
				Message: "Sign in to " + server + " in muster.",
				URL:     musterSignInURL,
			}).ToolResult(), nil
		}
		return next(ctx, req)
	}
}

func (m *fakeMuster) record(call musterSignIn) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.urlElicitations = append(m.urlElicitations, call)
}

func (m *fakeMuster) signInPerson() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.signsIn == "" {
		return liveStranger
	}
	return m.signsIn
}

// asksToSignIn makes muster ask person, not liveStranger, to sign in.
func (m *fakeMuster) asksToSignIn(person string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.signsIn = person
}

func (m *fakeMuster) isConnected(person string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connected[person]
}

// asked are the sign-ins muster asked and answered, oldest first.
func (m *fakeMuster) asked() []musterSignIn {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]musterSignIn{}, m.urlElicitations...)
}

type personKey struct{}

// authRequiredText is muster's answer for a server the session is not
// connected to, as it phrases it.
const authRequiredText = "auth_required: server '%s' requires authentication before its tools can be called (this session is not authenticated to it).\n\nAuthentication Required\n\nServer: %s\n\nPlease sign in to connect to this server:\n\nhttps://muster.example.test/oauth/proxy/start?state=fixture"

func newFakeMuster(t *testing.T, inst *fakeInstallation, installation string) *fakeMuster {
	t.Helper()
	m := &fakeMuster{insts: map[string]*fakeInstallation{installation: inst}, connected: map[string]bool{}}
	aggregated := map[string]mustertest.Tool{}
	for _, op := range []string{opGet, opList, opAPIResources} {
		aggregated["x_"+kubernetesFamily+"_"+op] = m.kubernetes(op)
	}
	bridge := mustertest.Bridge(aggregated, mcpserver.WithToolHandlerMiddleware(m.signIn))
	m.Server = httptest.NewServer(mcpserver.NewStreamableHTTPServer(bridge, mcpserver.WithEndpointPath("/mcp"),
		mcpserver.WithHTTPContextFunc(func(ctx context.Context, r *http.Request) context.Context {
			return context.WithValue(ctx, personKey{}, personOf(bearer(r)))
		})))
	t.Cleanup(m.Close)
	return m
}

// serve adds an installation behind the family.
func (m *fakeMuster) serve(installation string, inst *fakeInstallation) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.insts[installation] = inst
}

// unserve removes an installation from behind the family: muster no longer
// registers its server.
func (m *fakeMuster) unserve(installation string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.insts, installation)
}

func (m *fakeMuster) installation(name string) (*fakeInstallation, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst, ok := m.insts[name]
	return inst, ok
}

// members are the family's servers, sorted: what muster lists when the
// instance argument names none of them.
func (m *fakeMuster) members() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, len(m.insts))
	for name := range m.insts {
		names = append(names, name+"-mcp-kubernetes")
	}
	sort.Strings(names)
	return names
}

// seen are the calls by person, oldest first.
func (m *fakeMuster) seen() []musterCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]musterCall{}, m.calls...)
}

func (m *fakeMuster) kubernetes(op string) mustertest.Tool {
	return func(ctx context.Context, args map[string]any) *mcp.CallToolResult {
		person, _ := ctx.Value(personKey{}).(string)
		m.mu.Lock()
		m.calls = append(m.calls, musterCall{Person: person, Tool: op, Args: args})
		m.mu.Unlock()
		if person == "" {
			return mcp.NewToolResultError("no bearer: the loop-back carried no token")
		}
		// muster routes a family's tool by the member's server name in the
		// instance argument, never by the installation's name.
		server, _ := args[instanceArg].(string)
		mc := strings.TrimSuffix(server, "-mcp-kubernetes")
		inst, ok := m.installation(mc)
		if !ok || mc == server {
			return mcp.NewToolResultError(fmt.Sprintf("Tool execution failed: tool x_%s_%s is not available on server %q (available: %s)", kubernetesFamily, op, server, strings.Join(m.members(), ", ")))
		}
		if person == m.signInPerson() && !m.isConnected(person) {
			return mcp.NewToolResultError(fmt.Sprintf(authRequiredText, server, server))
		}
		if op == opAPIResources {
			group, _ := args["apiGroup"].(string)
			items := inst.apiResources(group)
			return document(map[string]any{"items": items, "totalItems": len(items), "totalCount": len(items), "hasMore": false})
		}
		kind, _ := args["resourceType"].(string)
		namespace, _ := args["namespace"].(string)
		if person == liveViewer && kind == "secret" {
			return mcp.NewToolResultError(fmt.Sprintf(`Failed to %s resource: secrets is forbidden: User "oidc:%s" cannot %s resource "secrets" in API group "" in the namespace "%s" (impersonating user=%s)`, op, person, op, namespace, person))
		}
		output, _ := args["output"].(string)
		switch op {
		case opGet:
			name, _ := args["name"].(string)
			if inst.isForbidden(kind, namespace, name) {
				return mcp.NewToolResultError(fmt.Sprintf(`Failed to get resource: %ss %q is forbidden: User "oidc:%s" cannot get resource "%ss" in API group "" in the namespace "%s" (impersonating user=%s)`, kind, name, person, kind, namespace, person))
			}
			obj, ok := inst.get(kind, namespace, name)
			if !ok {
				return mcp.NewToolResultError(fmt.Sprintf("Failed to get resource: %ss.%s %q not found", kind, args["apiGroup"], name))
			}
			return capped(document(map[string]any{"resource": shaped(obj, output), "_meta": map[string]any{"cluster": mc}}))
		case opList:
			selector, _ := args["labelSelector"].(string)
			fields, _ := args["fieldSelector"].(string)
			filter, _ := args["filter"].(map[string]any)
			items := []map[string]any{}
			for _, obj := range inst.list(kind, namespace, selector) {
				if !fieldsMatch(obj, fields) || !filterMatches(obj, filter) {
					continue
				}
				items = append(items, shaped(obj, output))
			}
			return capped(document(map[string]any{"kind": strings.ToUpper(kind[:1]) + kind[1:] + "List", "items": items, "totalItems": len(items)}))
		}
		return mcp.NewToolResultError("unknown operation " + op)
	}
}

func document(v any) *mcp.CallToolResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcp.NewToolResultError(err.Error())
	}
	return mcp.NewToolResultText(string(b))
}
