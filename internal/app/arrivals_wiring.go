package app

import (
	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/config"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// startArrivalLearning starts learning stop-to-stop travel times from ended
// driver trips when ARRIVAL_PREDICTIONS_ENABLED is on. Off, the default,
// it returns nil and does not read the database.
func startArrivalLearning(store arrivals.Store, index func() *rider.Index, maxShapeDistance float64) *arrivals.Learner {
	if !config.EnvBoolOrDefault("ARRIVAL_PREDICTIONS_ENABLED", false) {
		return nil
	}
	return arrivals.StartLearner(store, index, maxShapeDistance, arrivals.LearnInterval)
}

// tripLocator is the locator driver vehicles are placed on their trips with:
// the same schedule and off-route distance the catalog gives the driver apps,
// and with predict when it is not nil.
func tripLocator(index func() *rider.Index, maxShapeDistance float64, predict tracking.ArrivalPredictor) *tracking.TripLocator {
	locator := tracking.NewTripLocator(index, maxShapeDistance)
	if predict != nil {
		locator = locator.PredictingArrivals(predict)
	}
	return locator
}
