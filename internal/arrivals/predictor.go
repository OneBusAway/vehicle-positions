package arrivals

import (
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// Predictor is the tracking.ArrivalPredictor that predicts with the table
// table gives at each call, naming each stop by its id and stop_sequence.
func Predictor(table func() *Table) tracking.ArrivalPredictor {
	return func(trip *rider.TripInfo, dayStart time.Time, tz *time.Location, along float64, at time.Time, delay time.Duration) []tracking.PredictedArrival {
		predicted := Predict(table(), trip, dayStart, tz, along, at, delay)
		if len(predicted) == 0 {
			return nil
		}
		arrivals := make([]tracking.PredictedArrival, len(predicted))
		for i, a := range predicted {
			stop := trip.StopTimes[a.Stop]
			arrivals[i] = tracking.PredictedArrival{StopID: stop.StopID, StopSequence: stop.Sequence, Time: a.At, Delay: a.Delay}
		}
		return arrivals
	}
}
