package verify

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const (
	keyObservedGeneration = "observedGeneration"
	keyManagedFields      = "managedFields"
	keyManager            = "manager"
	keyValuesFrom         = "valuesFrom"
	keyOptional           = "optional"
	keyConfigDigest       = "configDigest"
	keyResourceVersion    = "resourceVersion"
	keyOperation          = "operation"
	keyTime               = "time"
	keyValuesKey          = "valuesKey"
	keyVersion            = "version"
	keyLastDeployed       = "lastDeployed"
	fluxCheckValuesKey    = "values.yaml"
	fluxCheckValuesFile   = "a: 1\n"
	fluxCheckValues       = "konfiguration"
	fluxCheckDigest       = "sha256:aaaa"
	fluxCheckEnd          = "2026-12-15T21:58:14Z"
)

// fluxCheckRelease is a HelmRelease that reads a ConfigMap and an optional
// Secret, its last check by helm-controller finished at fluxCheckEnd and
// composed values of digest attempted.
func fluxCheckRelease(attempted string, conditions ...any) map[string]any {
	if len(conditions) == 0 {
		conditions = []any{map[string]any{keyType: conditionReady, keyStatus: conditionTrue, keyObservedGeneration: float64(3)}}
	}
	return map[string]any{
		keyMetadata: map[string]any{"generation": float64(3), keyManagedFields: []any{
			map[string]any{keyManager: "kustomize-controller", keyOperation: "Apply", keyTime: "2026-12-15T23:00:00Z"},
			map[string]any{keyManager: helmControllerManager, keyOperation: "Update", "subresource": "status", keyTime: fluxCheckEnd},
		}},
		keySpec: map[string]any{keyValuesFrom: []any{
			map[string]any{kindPath: kindConfigMap, keyName: fluxCheckValues, keyValuesKey: fluxCheckValuesKey},
			map[string]any{kindPath: kindSecret, keyName: fluxCheckValues, keyValuesKey: fluxCheckValuesKey, keyOptional: true},
		}},
		keyStatus: map[string]any{
			keyConditions:               conditions,
			keyObservedGeneration:       float64(3),
			"lastAttemptedConfigDigest": attempted,
			"history":                   []any{map[string]any{keyVersion: float64(873), keyStatus: releaseDeployed, keyConfigDigest: fluxCheckDigest, keyLastDeployed: "2026-12-15T17:59:39Z"}},
		},
	}
}

// rewritingCluster is a recording cluster that writes the Secret anew while
// the HelmRelease is read whole: a source that changes between the reads
// around it.
type rewritingCluster struct {
	*recordingCluster
}

func (c rewritingCluster) Get(ctx context.Context, namespace, resource, name string, shape Shape) (map[string]any, error) {
	obj, err := c.recordingCluster.Get(ctx, namespace, resource, name, shape)
	if resource == kindHelmRelease && shape == Manifest {
		c.objects[objectKey(kindSecret, fluxCheckValues)][keyMetadata] = map[string]any{keyResourceVersion: "12"}
	}
	return obj, err
}

func fluxCheckObjects(hr map[string]any) map[string]map[string]any {
	return map[string]map[string]any{
		objectKey(kindHelmRelease, testRelease):   hr,
		objectKey(kindConfigMap, fluxCheckValues): {keyMetadata: map[string]any{keyResourceVersion: "10"}, keyData: map[string]any{fluxCheckValuesKey: fluxCheckValuesFile}},
		objectKey(kindSecret, fluxCheckValues):    {keyMetadata: map[string]any{keyResourceVersion: "11"}},
	}
}

func fluxCheckRead(t *testing.T, c Cluster) *FluxCheck {
	t.Helper()
	x := &executor{opts: LiveOptions{Cluster: c, Rollout: true}, lv: &liveRender{values: map[string]string{}}}
	check, _, auth := x.run(t.Context(), render.Probe{Kind: render.Drift, Namespace: testNamespace, Resource: kindHelmRelease, Name: testRelease})
	require.Nil(t, auth)
	return check.FluxCheck
}

// The watch reads helm-controller's last check whole: the source versions
// around it, the end of the check (helm-controller's status write, no other
// manager's), whether one is under way, whether it settled on the current
// generation, and whether it composed the newest release's values.
func TestFluxCheckReadsHelmControllersLastCheck(t *testing.T) {
	cluster := &recordingCluster{objects: fluxCheckObjects(fluxCheckRelease(fluxCheckDigest))}
	fc := fluxCheckRead(t, cluster)
	require.NotNil(t, fc)
	// The HelmRelease and its ConfigMap for the values, then the two sources,
	// the HelmRelease and the two sources again, whole: the kubernetes tool
	// keeps resourceVersion in no other shape.
	require.Equal(t, []Shape{Configuration, Configuration, Manifest, Manifest, Manifest, Manifest, Manifest}, cluster.shapes)
	require.Equal(t, "ConfigMap/"+fluxCheckValues+"=10,Secret/"+fluxCheckValues+"=11", fc.Sources)
	require.Equal(t, int64(3), fc.Generation)
	require.Equal(t, fluxCheckEnd, fc.Written)
	require.False(t, fc.Checking)
	require.True(t, fc.Settled)
	require.True(t, fc.InSync)
	require.NotEmpty(t, fc.Status)

	other := fluxCheckRead(t, &recordingCluster{objects: fluxCheckObjects(fluxCheckRelease("sha256:bbbb"))})
	require.False(t, other.InSync)
	require.Equal(t, fc.Status, other.Status, "the composed digest is no part of the status compared")

	checking := fluxCheckRead(t, &recordingCluster{objects: fluxCheckObjects(fluxCheckRelease(fluxCheckDigest,
		map[string]any{keyType: conditionReady, keyStatus: conditionTrue, keyObservedGeneration: float64(3)},
		map[string]any{keyType: "Reconciling", keyStatus: conditionTrue}))})
	require.True(t, checking.Checking)
	require.NotEqual(t, fc.Status, checking.Status)

	stale := fluxCheckRead(t, &recordingCluster{objects: fluxCheckObjects(fluxCheckRelease(fluxCheckDigest,
		map[string]any{keyType: conditionReady, keyStatus: conditionTrue, keyObservedGeneration: float64(2)}))})
	require.False(t, stale.Settled)
}

// A source written while the HelmRelease is read, or one that cannot be
// read, leaves no check: such a read proves nothing.
func TestFluxCheckNeedsTheSourcesUnchangedAroundTheRead(t *testing.T) {
	rewritten := rewritingCluster{&recordingCluster{objects: fluxCheckObjects(fluxCheckRelease(fluxCheckDigest))}}
	require.Nil(t, fluxCheckRead(t, rewritten))

	objects := fluxCheckObjects(fluxCheckRelease(fluxCheckDigest))
	objects[objectKey(kindSecret, fluxCheckValues)][keyMetadata] = map[string]any{}
	require.Nil(t, fluxCheckRead(t, &recordingCluster{objects: objects}))
}
