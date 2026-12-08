package tracking

import (
	"slices"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// PredictedArrival is when a vehicle is expected at one of the stops ahead of
// it.
type PredictedArrival struct {
	StopID       string
	StopSequence int
	// Time is the expected arrival, to the second, and Delay how long after
	// the stop's scheduled arrival that is.
	Time  time.Time
	Delay time.Duration
}

// arrivalsAfterQuiet is what arrivals, predicted from a report at reported,
// say once the vehicle has been quiet for quiet since. A vehicle not heard from
// cannot be known to have reached a stop ahead, so an arrival that has fallen
// into the past moves to the present, and the ones after it stay a second
// apart, as the predictor keeps them; each one's delay grows with it. The
// present is the report's own time plus quiet, so a phone clock that is off
// moves nothing. When the report put the vehicle at a stop (stoppedAt), the
// first arrival is that stop's, when the vehicle got there, and stays. That is
// told by where the vehicle was and not by the time: the arrival at the next
// stop can be the report's own second too, when the predictor holds it to the
// present or the time left rounds to nothing.
func arrivalsAfterQuiet(arrivals []PredictedArrival, reported time.Time, quiet time.Duration, stoppedAt bool) []PredictedArrival {
	held := slices.Clone(arrivals)
	// The times are to the second, so the present is too, rounded up.
	earliest := reported.Add(quiet + time.Second - 1).Truncate(time.Second)
	for i := range held {
		if i == 0 && stoppedAt {
			continue
		}
		if late := earliest.Sub(held[i].Time); late > 0 {
			held[i].Time = earliest
			held[i].Delay += late
		}
		earliest = held[i].Time.Add(time.Second)
	}
	return held
}

// ArrivalPredictor works out when a vehicle running trip is expected at each
// stop from the one it is at or heading to on, in stop order: along metres
// into the trip's shape at `at`, delay behind its timetable on the run whose
// service day began at dayStart, with tz the agency's clock. internal/arrivals
// provides one; a TripLocator that has one calls it for each report it places
// with a known delay.
type ArrivalPredictor func(trip *rider.TripInfo, dayStart time.Time, tz *time.Location, along float64, at time.Time, delay time.Duration) []PredictedArrival
