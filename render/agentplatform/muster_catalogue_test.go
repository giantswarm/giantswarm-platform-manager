package agentplatform

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

const supportedMusterCatalogueHold = ">=5.79.0 <6.0.0"

func TestMusterSessionCatalogueTTL(t *testing.T) {
	const (
		installationTTL = "10m"
		durationError   = "must be a positive Go duration"
		versionError    = "versions.components.muster"
	)
	for _, testCase := range []struct {
		name string
		ttl  string
		hold string
		err  string
	}{
		{name: "default"},
		{name: "explicit", ttl: installationTTL, hold: supportedMusterCatalogueHold},
		{name: "invalid", ttl: "ten minutes", err: durationError},
		{name: "zero", ttl: "0s", err: durationError},
		{name: "negative", ttl: "-1m", err: durationError},
		{name: "no component hold", ttl: installationTTL, err: versionError},
		{name: "old chart allowed", ttl: installationTTL, hold: ">=5.78.0 <6.0.0", err: versionError},
		{name: "old alternative allowed", ttl: installationTTL, hold: supportedMusterCatalogueHold + " || =5.78.0", err: versionError},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			input, secrets := loadInput(t, shapeHubPrivateTarget)
			input["muster"] = map[string]any{"sessionCatalogueTTL": testCase.ttl}
			if testCase.hold != "" {
				input["versions"] = musterHold(testCase.hold)
			}
			result, err := Render(input, secrets, render.ModeCommit)
			if testCase.err != "" {
				require.ErrorContains(t, err, testCase.err)
				return
			}
			require.NoError(t, err)
			var values struct {
				Muster struct {
					Muster struct {
						Aggregator *struct {
							SessionCatalogueTTL string `yaml:"sessionCatalogueTTL"`
						} `yaml:"aggregator"`
					} `yaml:"muster"`
				} `yaml:"muster"`
			}
			require.NoError(t, yaml.Unmarshal([]byte(platformPatch(t, result)), &values))
			if testCase.ttl == "" {
				require.Nil(t, values.Muster.Muster.Aggregator)
				return
			}
			require.NotNil(t, values.Muster.Muster.Aggregator)
			require.Equal(t, testCase.ttl, values.Muster.Muster.Aggregator.SessionCatalogueTTL)
		})
	}
}

func TestMusterCatalogueFloor(t *testing.T) {
	require.True(t, musterCatalogueFloorSupported(">=5.79.0-rc.1 <6.0.0", true))
	require.True(t, musterCatalogueFloorSupported("=5.79.0", true))
	require.True(t, musterCatalogueFloorSupported("=5.79.0 <6.0.0", true))
	require.False(t, musterCatalogueFloorSupported(supportedMusterCatalogueHold, true))
	require.True(t, musterCatalogueFloorSupported(">=6.0.0-rc.80 <7.0.0", true))
	require.False(t, musterCatalogueFloorSupported(">=6.0.0-rc.79 <7.0.0", true))
}
