package verify

import (
	"maps"
	"testing"

	"github.com/fluxcd/pkg/apis/meta"
	"github.com/fluxcd/pkg/chartutil"
	"github.com/go-logr/logr"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The values a HelmRelease of the tests reads: a ConfigMap with every kind
// of YAML scalar Helm reads, and spec.values that override part of it.
const (
	composedValuesKey = "configmap-values.yaml"
	composedBase      = "base"
	composedValues    = `muster:
  muster:
    oauth:
      server:
        dex:
          allowPrivateIPOIDC: true
          identityCheckConnectors: [giantswarm, customer]
workers: 2
ratio: 0.5
empty: ""
nothing: null
`
)

var composedInline = map[string]any{"gitops": map[string]any{"fluxNamespace": fluxGiantswarm}, "workers": float64(3)}

// fluxDigest is the configDigest helm-controller records for a release of
// refs and inline: Flux's own composition and digest, over a client that
// holds the ConfigMaps.
func fluxDigest(t *testing.T, configMaps map[string]map[string]string, inline map[string]any, refs ...meta.ValuesReference) string {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	builder := fake.NewClientBuilder().WithScheme(scheme)
	for name, data := range configMaps {
		builder = builder.WithObjects(&corev1.ConfigMap{Namespace: testNamespace, Name: name, Data: data})
	}
	values, err := chartutil.ChartValuesFromReferences(t.Context(), logr.Discard(), builder.Build(), testNamespace, inline, refs...)
	require.NoError(t, err)
	return chartutil.DigestValues(digest.Canonical, values).String()
}

// helmReleaseReading is a HelmRelease that reads refs and inline, its newest
// release of status deployed with configDigest.
func helmReleaseReading(refs []any, inline map[string]any, status, configDigest string) map[string]any {
	return map[string]any{
		keySpec: map[string]any{"valuesFrom": refs, valuesKey: inline},
		keyStatus: map[string]any{"history": []any{
			map[string]any{keyVersion: float64(11), keyStatus: status, "configDigest": configDigest, "lastDeployed": "2026-12-15T18:27:47Z"},
			map[string]any{keyVersion: float64(10), keyStatus: releaseSuperseded, "configDigest": "sha256:0", "lastDeployed": "2026-12-15T17:00:00Z"},
		}},
	}
}

const releaseSuperseded = "superseded"

func carriesValuesOf(t *testing.T, objects map[string]map[string]any) bool {
	t.Helper()
	x := &executor{opts: LiveOptions{Cluster: &recordingCluster{objects: objects}, Rollout: true}, lv: &liveRender{values: map[string]string{}}}
	check, _, auth := x.run(t.Context(), render.Probe{Kind: render.Drift, Namespace: testNamespace, Resource: kindHelmRelease, Name: testRelease})
	require.Nil(t, auth)
	require.NotNil(t, check.Releases, "%+v", check)
	return check.CarriesValues
}

func objectKey(resource, name string) string { return resource + "/" + testNamespace + "/" + name }

// A HelmRelease's newest release carries the values it reads exactly when
// helm-controller would find it in sync: the digest Flux composes and records
// for those values.
func TestCarriesValuesIsHelmControllersSyncTest(t *testing.T) {
	ref := map[string]any{kindPath: kindConfigMap, keyName: composedBase, keyValuesKey: composedValuesKey}
	fluxRef := meta.ValuesReference{Kind: kindConfigMap, Name: composedBase, ValuesKey: composedValuesKey}
	inSync := fluxDigest(t, map[string]map[string]string{composedBase: {composedValuesKey: composedValues}}, composedInline, fluxRef)
	configMap := map[string]any{keyData: map[string]any{composedValuesKey: composedValues}}

	for _, c := range []struct {
		name   string
		refs   []any
		status string
		digest string
		extra  map[string]map[string]any
		want   bool
	}{
		{name: "the release ran with the values read", refs: []any{ref}, status: releaseDeployed, digest: inSync, want: true},
		{name: "the release ran with other values", refs: []any{ref}, status: releaseDeployed, digest: "sha256:1111111111111111111111111111111111111111111111111111111111111111"},
		{name: "the newest release failed", refs: []any{ref}, status: "failed", digest: inSync},
		{name: "a Secret is not composed", refs: []any{ref, map[string]any{kindPath: kindSecret, keyName: "credentials"}}, status: releaseDeployed, digest: inSync},
		{name: "a targetPath is not composed", refs: []any{ref, map[string]any{kindPath: kindConfigMap, keyName: "path", "targetPath": "muster.config"}}, status: releaseDeployed, digest: inSync,
			extra: map[string]map[string]any{objectKey(kindConfigMap, "path"): {keyData: map[string]any{"values.yaml": "x"}}}},
		{name: "an optional source without its key is skipped", refs: []any{ref, map[string]any{kindPath: kindConfigMap, keyName: "optional", "optional": true}}, status: releaseDeployed, digest: inSync,
			extra: map[string]map[string]any{objectKey(kindConfigMap, "optional"): {keyData: map[string]any{}}}, want: true},
		{name: "a required source without its key is not composed", refs: []any{ref, map[string]any{kindPath: kindConfigMap, keyName: "required"}}, status: releaseDeployed, digest: inSync,
			extra: map[string]map[string]any{objectKey(kindConfigMap, "required"): {keyData: map[string]any{}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			objects := map[string]map[string]any{
				objectKey(kindHelmRelease, testRelease): helmReleaseReading(c.refs, composedInline, c.status, c.digest),
				objectKey(kindConfigMap, composedBase):  configMap,
			}
			maps.Copy(objects, c.extra)
			require.Equal(t, c.want, carriesValuesOf(t, objects))
		})
	}
}

// Without the rollout watch's history the check carries no verdict.
func TestCarriesValuesOnlyForTheRolloutWatch(t *testing.T) {
	ref := map[string]any{kindPath: kindConfigMap, keyName: composedBase, keyValuesKey: composedValuesKey}
	inSync := fluxDigest(t, map[string]map[string]string{composedBase: {composedValuesKey: composedValues}}, composedInline,
		meta.ValuesReference{Kind: kindConfigMap, Name: composedBase, ValuesKey: composedValuesKey})
	x := &executor{opts: LiveOptions{Cluster: &recordingCluster{objects: map[string]map[string]any{
		objectKey(kindHelmRelease, testRelease): helmReleaseReading([]any{ref}, composedInline, releaseDeployed, inSync),
		objectKey(kindConfigMap, composedBase):  {keyData: map[string]any{composedValuesKey: composedValues}},
	}}}, lv: &liveRender{values: map[string]string{}}}
	check, _, _ := x.run(t.Context(), render.Probe{Kind: render.Drift, Namespace: testNamespace, Resource: kindHelmRelease, Name: testRelease})
	require.False(t, check.CarriesValues)
	require.Nil(t, check.Releases)
}
