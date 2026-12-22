package installations

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
)

// Whether an installation runs credential-api on record is its
// agent-platform values' components.credential-api.enabled: off where the
// patch does not exist, leaves the component out or turns it off, or the
// installation has no configs repository; an unreadable patch is an error.
func TestReadCredentialAPI(t *testing.T) {
	const configs = "fleet/umbra-configs"
	inst := Installation{Name: fixtureInstallation, Repositories: Repositories{Configs: configs}}
	path := AgentPlatformPatchPath(fixtureInstallation)
	broken := errors.New("the token expired")
	cases := []struct {
		name    string
		inst    Installation
		patch   string
		readErr error
		want    bool
		wantErr string
	}{
		{"no configs repository", Installation{Name: fixtureInstallation}, "", nil, false, ""},
		{"no patch on record", inst, "", gh.ErrNotFound, false, ""},
		{"no component", inst, "components:\n  muster:\n    enabled: true\n", nil, false, ""},
		{"the component off", inst, "components:\n  credential-api:\n    enabled: false\n", nil, false, ""},
		{"the component on", inst, "components:\n  credential-api:\n    enabled: true\ncredential-api:\n  installation: maple\n", nil, true, ""},
		{"a patch that is no YAML", inst, "components: [\n", nil, false, "credential-api on record: " + path + ": "},
		{"an unreadable patch", inst, "", broken, false, "credential-api on record: " + broken.Error()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			read := func(_ context.Context, repository, p string) (string, error) {
				require.Equal(t, configs, repository)
				require.Equal(t, path, p)
				return c.patch, c.readErr
			}
			got, err := readCredentialAPI(t.Context(), read, c.inst)
			if c.wantErr != "" {
				require.ErrorContains(t, err, c.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

// A report knows whether its installation runs credential-api: off without
// a read where the platform is not on record, the values' answer where it
// is, unknown where the values cannot be read.
func TestReportReadCredentialAPI(t *testing.T) {
	inst := Installation{Name: fixtureInstallation, Repositories: Repositories{Configs: "fleet/umbra-configs"}}
	on, off := true, false
	cases := []struct {
		name      string
		platform  bool
		patch     string
		readErr   error
		want      *bool
		wantReads int
	}{
		{"the platform not on record", false, "", nil, &off, 0},
		{"credential-api on", true, "components:\n  credential-api:\n    enabled: true\n", nil, &on, 1},
		{"credential-api off", true, "components: {}\n", nil, &off, 1},
		{"the values unreadable", true, "", errors.New("the token expired"), nil, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reads := 0
			read := func(_ context.Context, _, _ string) (string, error) {
				reads++
				return c.patch, c.readErr
			}
			r := Report{Installation: inst, Capabilities: []CapabilityState{{Name: AgentPlatform, Enabled: c.platform}}}
			r.readCredentialAPI(t.Context(), read)
			require.Equal(t, c.wantReads, reads)
			require.Equal(t, c.want, r.credentialAPI)
		})
	}
}
