package agentplatform

import (
	"fmt"
	"strings"
	"time"

	semverlib "github.com/Masterminds/semver/v3"
)

const (
	musterCatalogueFloor5 = "5.79.0-rc.1"
	musterCatalogueFloor6 = "6.0.0-rc.80"
)

func (in *Input) validateMusterSessionCatalogueTTL() error {
	if in.MusterSessionCatalogueTTL == "" {
		return nil
	}
	field := describe("muster.sessionCatalogueTTL")
	if ttl, err := time.ParseDuration(in.MusterSessionCatalogueTTL); err != nil || ttl <= 0 {
		return refuse(fmt.Sprintf("%s must be a positive Go duration such as 10m", field))
	}
	hold := in.Versions.Components[componentMuster]
	for alternative := range strings.SplitSeq(hold, "||") {
		if !musterCatalogueFloorSupported(alternative, in.ReleaseCandidates) {
			return refuse(fmt.Sprintf("%s requires %s at %s or later on the 5.x line, or %s or later on the 6.x line",
				field, describe("versions.components.muster"), musterCatalogueFloor5, musterCatalogueFloor6))
		}
	}
	return nil
}

func musterCatalogueFloorSupported(alternative string, useReleaseCandidates bool) bool {
	floor := alternativeFloor(alternative)
	if floor == nil {
		return false
	}
	minimum := musterCatalogueFloor5
	if floor.Major() >= 6 {
		minimum = musterCatalogueFloor6
	}
	if useReleaseCandidates && floor.Prerelease() == "" && !musterCatalogueFloorPinned(alternative, floor) {
		widened, _ := floor.SetPrerelease("0")
		floor = &widened
	}
	return !floor.LessThan(semverlib.MustParse(minimum))
}

func musterCatalogueFloorPinned(alternative string, floor *semverlib.Version) bool {
	for _, term := range strings.Fields(strings.ReplaceAll(alternative, ",", " ")) {
		if strings.TrimLeft(term, "=") == floor.Original() {
			return true
		}
	}
	return false
}
