package arrivals

import (
	"context"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
)

// MaxRuns is the most drives a kept time counts. Once a stop pair's hour has
// that many, each new drive moves its means by one part in MaxRuns, so what
// is kept follows a road that gets slower or faster instead of averaging over
// every drive there has ever been.
const MaxRuns = 50

// A trip's trail reaches its end when it holds a fix recorded TrailEndEarly
// or less before the trip's end_time: within reporting.ReportFixWindow, as
// close as a fix must be for reporting.PassedAt to place a stop, and
// model.MaxTimestampSkew more for a phone clock behind the server's, which
// stamps the end of a trip ended online. A fix stamped after end_time by a
// clock ahead counts when the trail holds it.
const TrailEndEarly = reporting.ReportFixWindow + model.MaxTimestampSkew

// EndedTrip is a driver trip that has ended and has not been learned from.
type EndedTrip struct {
	ID         int64
	GTFSTripID string
}

// StopArrival is an observed arrival derived from a completed trip's location
// trail. The first stop is intentionally absent: Reached records departure
// from the first stop, not its arrival.
type StopArrival struct {
	StopSequence int32     `json:"stop_sequence"`
	At           time.Time `json:"actual_arrival_at"`
}

// TripLearning contains all durable observations derived from one ended trip.
type TripLearning struct {
	Stretches    []Stretch
	StopArrivals []StopArrival
}

// OutcomeStore is implemented by stores that can resolve forecast outcomes
// in the same transaction that learns an ended trip. It is optional to keep
// lightweight Store implementations and existing tests compatible.
type OutcomeStore interface {
	LearnEndedTripsWithOutcomes(ctx context.Context, endedBefore time.Time, limit int,
		learn func(trip EndedTrip, trail []model.LocationPoint) TripLearning) (int, error)
}

// Store is the store behaviour learning needs.
type Store interface {
	// LearnEndedTrips takes up to limit trips that ended before endedBefore
	// and have not been learned from, the oldest first, asks stretches for
	// those each one's trail shows, adds them to the kept times and marks
	// the trips learned, all in one transaction: a trip is learned from once
	// or, when anything fails, not yet. It returns how many trips it took.
	//
	// It takes a trip only once its trail is whole. A phone that drove out of
	// coverage uploads the fixes it kept later, oldest first, and may send the
	// trip's end before them, so a trail is whole once it reaches the trip's
	// end (TrailEndEarly). One that does not is whole all the same once no
	// fix of it can still be uploaded: when the trip ended model.MaxHistoryAge
	// before endedBefore.
	LearnEndedTrips(ctx context.Context, endedBefore time.Time, limit int,
		stretches func(trip EndedTrip, trail []model.LocationPoint) []Stretch) (int, error)
	// SegmentTimes is every kept time that changed after since, in no order:
	// all of them for the zero time. A kept time is never removed, so what
	// changed is all there is to read again.
	SegmentTimes(ctx context.Context, since time.Time) ([]SegmentTime, error)
}
