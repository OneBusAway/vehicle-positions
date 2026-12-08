package tracking

import (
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

// ArrivalPredictor works out when a vehicle running trip is expected at each
// stop from the one it is at or heading to on, in stop order: along metres
// into the trip's shape at `at`, delay behind its timetable on the run whose
// service day began at dayStart, with tz the agency's clock. internal/arrivals
// provides one; a TripLocator that has one calls it for each report it places
// with a known delay.
type ArrivalPredictor func(trip *rider.TripInfo, dayStart time.Time, tz *time.Location, along float64, at time.Time, delay time.Duration) []PredictedArrival
