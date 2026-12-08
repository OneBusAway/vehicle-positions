package arrivals

import (
	"context"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// MaxRuns is the most drives a kept time counts. Once a stop pair's hour has
// that many, each new drive moves its means by one part in MaxRuns, so what
// is kept follows a road that gets slower or faster instead of averaging over
// every drive there has ever been.
const MaxRuns = 50

// EndedTrip is a driver trip that has ended and has not been learned from.
type EndedTrip struct {
	ID         int64
	GTFSTripID string
}

// Store is the store behaviour learning needs.
type Store interface {
	// LearnEndedTrips takes up to limit trips that ended before endedBefore
	// and have not been learned from, the oldest first, asks stretches for
	// those each one's trail shows, adds them to the kept times and marks
	// the trips learned, all in one transaction: a trip is learned from once
	// or, when anything fails, not yet. It returns how many trips it took.
	LearnEndedTrips(ctx context.Context, endedBefore time.Time, limit int,
		stretches func(trip EndedTrip, trail []model.LocationPoint) []Stretch) (int, error)
	// SegmentTimes is every kept time, in no order.
	SegmentTimes(ctx context.Context) ([]SegmentTime, error)
}
