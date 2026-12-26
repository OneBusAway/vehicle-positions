package notices

import (
	"slices"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// ExpandStationTargets resolves a selected station to the platforms the
// current schedule serves. A route restriction remains on every platform
// and excludes any platform that route does not serve.
func ExpandStationTargets(ix *rider.Index, targets []Target) []Target {
	if ix == nil {
		return targets
	}
	out := make([]Target, 0, len(targets))
	for _, target := range targets {
		platforms := ix.StationPlatforms(target.StopID)
		if len(platforms) == 0 {
			out = append(out, target)
			continue
		}
		for _, platform := range platforms {
			if target.RouteID == "" || slices.Contains(platform.Routes, target.RouteID) {
				out = append(out, Target{RouteID: target.RouteID, StopID: platform.ID})
			}
		}
	}
	return out
}
