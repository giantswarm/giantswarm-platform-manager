package installations

import (
	"context"
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
)

// credentialAPIRead is whether an installation runs credential-api on
// record, or why that could not be read.
type credentialAPIRead struct {
	enabled bool
	err     error
}

// readCredentialAPI reads whether inst's agent-platform values on record run
// credential-api: the definition's credentialApi.enabled, which its
// configmap patch carries as components.credential-api.enabled. False where
// the patch does not exist or inst has no configs repository.
func readCredentialAPI(ctx context.Context, read Reader, inst Installation) (bool, error) {
	if inst.Repositories.Configs == "" {
		return false, nil
	}
	path := AgentPlatformPatchPath(inst.Name)
	data, err := read(ctx, inst.Repositories.Configs, path)
	if errors.Is(err, gh.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("credential-api on record: %w", err)
	}
	var patch struct {
		Components struct {
			CredentialAPI struct {
				Enabled bool `yaml:"enabled"`
			} `yaml:"credential-api"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal([]byte(data), &patch); err != nil {
		return false, fmt.Errorf("credential-api on record: %s: %w", path, err)
	}
	return patch.Components.CredentialAPI.Enabled, nil
}
