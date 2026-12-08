package app

import (
	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/config"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// startArrivalLearning starts learning stop-to-stop travel times from ended
// driver trips when ARRIVAL_PREDICTIONS_ENABLED is on, and returns what stops
// it. Off, which is the default, it starts nothing: no trip is read and
// nothing is kept.
func startArrivalLearning(store arrivals.Store, index func() *rider.Index, maxShapeDistance float64) (stop func()) {
	if !config.EnvBoolOrDefault("ARRIVAL_PREDICTIONS_ENABLED", false) {
		return func() {}
	}
	return arrivals.StartLearner(store, index, maxShapeDistance, arrivals.LearnInterval).Stop
}
