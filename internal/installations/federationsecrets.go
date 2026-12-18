package installations

import (
	"context"
	"errors"
	"fmt"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

func readNestedFederationSecrets(ctx context.Context, inst Installation, read Reader) (bool, error) {
	repository := inst.Repositories.ManagementClusters
	if repository == "" {
		return false, nil
	}
	index := render.FederationSecretsPath(inst.Name, "kustomization.yaml", true)
	if _, err := read(ctx, repository, index); err == nil {
		return true, nil
	} else if !errors.Is(err, gh.ErrNotFound) {
		return false, fmt.Errorf("%s:%s: %w", repository, index, err)
	}
	// A hub with an existing platform adopts the new path in the same commit
	// as its encrypted files. A fresh platform has no credentials to move.
	platform := "management-clusters/" + inst.Name + "/extras/agent-platform/kustomization.yaml"
	if _, err := read(ctx, repository, platform); err == nil {
		return false, nil
	} else if !errors.Is(err, gh.ErrNotFound) {
		return false, fmt.Errorf("%s:%s: %w", repository, platform, err)
	}
	configs := inst.Repositories.Configs
	if configs == "" {
		return false, nil
	}
	capability, _ := FindCapability(AgentPlatform)
	marker := capability.EnabledMarker(inst.Name)
	if _, err := read(ctx, configs, marker); err == nil {
		return false, nil
	} else if !errors.Is(err, gh.ErrNotFound) {
		return false, fmt.Errorf("%s:%s: %w", configs, marker, err)
	}
	return true, nil
}
