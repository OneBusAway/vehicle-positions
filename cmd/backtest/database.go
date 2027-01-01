package main

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// trailBatch is how many trips' trails are read from the database at a time.
const trailBatch = 200

// tripStore is what a replay reads of the server's database. It writes
// nothing.
type tripStore interface {
	LoadGTFSFeed(ctx context.Context) (*store.CachedGTFSFeed, error)
	ListTripsStartedBetween(ctx context.Context, from, to time.Time) ([]model.TripSummary, error)
	ListTrails(ctx context.Context, tripIDs []int64) (map[int64][]model.LocationPoint, error)
}

// loadSchedule is the schedule the server last loaded, which it keeps a copy
// of in its database.
func loadSchedule(ctx context.Context, st tripStore, now time.Time) (*rider.Index, error) {
	feed, err := st.LoadGTFSFeed(ctx)
	if err != nil {
		return nil, fmt.Errorf("the schedule the server keeps: %w", err)
	}
	return rider.IndexFromBytes(feed.Body, feed.Source, now)
}

// endedRun is an ended driver trip the schedule can date.
type endedRun struct {
	id              int64
	trip            *rider.TripInfo
	dayStart        time.Time
	timetableOrigin time.Time
}

// endedRuns is the database's ended driver trips, the earliest service day
// first, to replay.
type endedRuns struct {
	store            tripStore
	maxShapeDistance float64
	runs             []endedRun
	// unscheduled is how many ended trips were of a GTFS trip the schedule
	// does not have, and undated how many started on no day their trip runs.
	unscheduled, undated int
	// err is why the trails stopped coming, if they did.
	err error
}

// listEndedRuns lists every driver trip that ended before now and that ix,
// the schedule, has a run for.
func listEndedRuns(ctx context.Context, st tripStore, ix *rider.Index, maxShapeDistance float64, now time.Time) (*endedRuns, error) {
	trips, err := st.ListTripsStartedBetween(ctx, time.Time{}, now)
	if err != nil {
		return nil, err
	}
	ended := &endedRuns{store: st, maxShapeDistance: maxShapeDistance}
	for _, t := range trips {
		if t.EndTime == nil {
			continue
		}
		trip, ok := ix.Trip(t.GtfsTripID)
		if !ok {
			ended.unscheduled++
			continue
		}
		date, ok := tracking.RunServiceDate(ix, trip, t.StartTime)
		if !ok {
			ended.undated++
			continue
		}
		// RunServiceDate's date is one.
		dayStart, _ := rider.ServiceDayStart(date, ix.Timezone())
		origin, _ := trip.TimetableOrigin(dayStart, t.StartTime)
		ended.runs = append(ended.runs, endedRun{id: t.ID, trip: trip, dayStart: dayStart, timetableOrigin: origin})
	}
	// Trips come by when they started, and one that starts after midnight
	// may be of the day before.
	slices.SortStableFunc(ended.runs, func(a, b endedRun) int { return a.dayStart.Compare(b.dayStart) })
	return ended, nil
}

// all is each run with when its trail shows it at each stop. It ends early,
// with err set, when a trail cannot be read.
func (e *endedRuns) all(ctx context.Context) iter.Seq[arrivals.Run] {
	return func(yield func(arrivals.Run) bool) {
		for batch := range slices.Chunk(e.runs, trailBatch) {
			ids := make([]int64, len(batch))
			for i, run := range batch {
				ids[i] = run.id
			}
			trails, err := e.store.ListTrails(ctx, ids)
			if err != nil {
				e.err = err
				return
			}
			for _, run := range batch {
				reached := arrivals.Reached(run.trip, trails[run.id], e.maxShapeDistance)
				if !yield(arrivals.Run{Trip: run.trip, DayStart: run.dayStart, TimetableOrigin: run.timetableOrigin, Reached: reached}) {
					return
				}
			}
		}
	}
}

// span is the first and the last service day the runs are of.
func (e *endedRuns) span() (first, last time.Time) {
	if len(e.runs) == 0 {
		return first, last
	}
	return e.runs[0].dayStart, e.runs[len(e.runs)-1].dayStart
}
