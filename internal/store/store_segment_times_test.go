package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// learnFixture is a store with no trips and no kept times, and a driver to
// end trips as. ended stores a trip that ran from start to end, with a point
// for each of offsets seconds after it started.
type learnFixture struct {
	store  *store.Store
	userID int64
	now    time.Time
	ended  func(gtfsTripID string, start, end time.Time, offsets ...int) int64
}

func newLearnFixture(t *testing.T) learnFixture {
	t.Helper()
	st := storetest.New(t)
	userID := storetest.SetupTripTestData(t, st)
	storetest.ClearSegmentTimes(t, st)
	ended := func(gtfsTripID string, start, end time.Time, offsets ...int) int64 {
		id := storetest.InsertReportTrip(t, st, userID, "bus-trip-1", "R1", gtfsTripID, start, &end)
		for _, s := range offsets {
			at := start.Add(time.Duration(s) * time.Second)
			_, err := st.Pool().Exec(context.Background(),
				`INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
				 VALUES ('bus-trip-1', $1, $2, 47.6, -122.33, $3, $4)`,
				storetest.IDText(userID), gtfsTripID, at.Unix(), at.Add(time.Second))
			require.NoError(t, err)
		}
		return id
	}
	return learnFixture{store: st, userID: userID, now: time.Now().Truncate(time.Second), ended: ended}
}

func drive(from, to string, hour int, took, scheduled time.Duration) arrivals.Stretch {
	return arrivals.Stretch{FromStopID: from, ToStopID: to, DayType: arrivals.Weekday, Hour: hour, Took: took, Scheduled: scheduled}
}

// TestLearnEndedTrips: each ended trip is handed over once with its own
// trail, what comes back is added to the kept times, and the trip is marked.
func TestLearnEndedTrips(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	first := fx.ended("T1", fx.now.Add(-3*time.Hour), fx.now.Add(-2*time.Hour), 10, 20, 30)
	second := fx.ended("T4", fx.now.Add(-2*time.Hour), fx.now.Add(-time.Hour), 10)
	empty := fx.ended("", fx.now.Add(-50*time.Minute), fx.now.Add(-40*time.Minute))

	type handed struct {
		trip   arrivals.EndedTrip
		points int
	}
	var got []handed
	stretches := func(trip arrivals.EndedTrip, trail []model.LocationPoint) []arrivals.Stretch {
		got = append(got, handed{trip, len(trail)})
		switch trip.ID {
		case first:
			return []arrivals.Stretch{drive("ST1", "ST2", 8, 80*time.Second, 300*time.Second), drive("ST2", "ST3", 8, 330*time.Second, 300*time.Second)}
		case second:
			return []arrivals.Stretch{
				drive("ST1", "ST2", 8, 100*time.Second, 240*time.Second),
				drive("ST1", "ST2", 9, 90*time.Second, 300*time.Second),
				{FromStopID: "ST1", ToStopID: "ST2", DayType: arrivals.Sunday, Hour: 8, Took: 70 * time.Second, Scheduled: 300 * time.Second},
			}
		}
		return nil
	}

	taken, err := fx.store.LearnEndedTrips(ctx, fx.now, 10, stretches)
	require.NoError(t, err)

	assert.Equal(t, 3, taken)
	assert.Equal(t, []handed{
		{arrivals.EndedTrip{ID: first, GTFSTripID: "T1"}, 3},
		{arrivals.EndedTrip{ID: second, GTFSTripID: "T4"}, 1},
		{arrivals.EndedTrip{ID: empty}, 0},
	}, got, "the oldest first, each with its own trail")
	assert.Equal(t, []storetest.SegmentTime{
		{From: "ST1", To: "ST2", DayType: 0, Hour: 8, Runs: 2, MeanS: 90, ScheduledS: 270},
		{From: "ST1", To: "ST2", DayType: 0, Hour: 9, Runs: 1, MeanS: 90, ScheduledS: 300},
		{From: "ST1", To: "ST2", DayType: 2, Hour: 8, Runs: 1, MeanS: 70, ScheduledS: 300},
		{From: "ST2", To: "ST3", DayType: 0, Hour: 8, Runs: 1, MeanS: 330, ScheduledS: 300},
	}, storetest.SegmentTimes(t, fx.store))
	assert.Equal(t, []int64{first, second, empty}, storetest.LearnedTrips(t, fx.store))

	got = nil
	taken, err = fx.store.LearnEndedTrips(ctx, fx.now, 10, stretches)
	require.NoError(t, err)
	assert.Zero(t, taken, "a trip is learned from once")
	assert.Empty(t, got)
}

// TestLearnEndedTrips_WhichTrips: only trips that ended before the time
// given, the oldest first and no more than asked for.
func TestLearnEndedTrips_WhichTrips(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	cutoff := fx.now.Add(-5 * time.Minute)
	a := fx.ended("A", fx.now.Add(-5*time.Hour), fx.now.Add(-4*time.Hour))
	b := fx.ended("B", fx.now.Add(-4*time.Hour), fx.now.Add(-3*time.Hour))
	c := fx.ended("C", fx.now.Add(-3*time.Hour), fx.now.Add(-2*time.Hour))
	fx.ended("D", fx.now.Add(-time.Hour), cutoff)
	storetest.InsertReportTrip(t, fx.store, fx.userID, "bus-trip-1", "R1", "E", fx.now.Add(-time.Minute), nil)

	var got []int64
	take := func(limit int) int {
		t.Helper()
		got = nil
		taken, err := fx.store.LearnEndedTrips(ctx, cutoff, limit, func(trip arrivals.EndedTrip, _ []model.LocationPoint) []arrivals.Stretch {
			got = append(got, trip.ID)
			return nil
		})
		require.NoError(t, err)
		return taken
	}

	assert.Equal(t, 2, take(2))
	assert.Equal(t, []int64{a, b}, got)
	assert.Equal(t, 1, take(2))
	assert.Equal(t, []int64{c}, got, "not the trip that ended at the cutoff, nor the one still running")
	assert.Zero(t, take(2))
	assert.Equal(t, []int64{a, b, c}, storetest.LearnedTrips(t, fx.store))
}

// TestLearnEndedTrips_KeepsTheLastFiftyDrives: up to arrivals.MaxRuns drives a
// row's means are plain means, and from then on each drive moves them by a
// fiftieth of how far it is from them.
func TestLearnEndedTrips_KeepsTheLastFiftyDrives(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	fx.ended("T1", fx.now.Add(-2*time.Hour), fx.now.Add(-time.Hour))
	fx.ended("T1", fx.now.Add(-time.Hour), fx.now.Add(-30*time.Minute))
	learn := func(n int, took, scheduled time.Duration) {
		t.Helper()
		taken, err := fx.store.LearnEndedTrips(ctx, fx.now, 1, func(arrivals.EndedTrip, []model.LocationPoint) []arrivals.Stretch {
			drives := make([]arrivals.Stretch, 0, n)
			for range n {
				drives = append(drives, drive("ST1", "ST2", 8, took, scheduled))
			}
			return drives
		})
		require.NoError(t, err)
		require.Equal(t, 1, taken)
	}

	learn(arrivals.MaxRuns, 100*time.Second, 300*time.Second)
	assert.Equal(t, []storetest.SegmentTime{{From: "ST1", To: "ST2", Hour: 8, Runs: 50, MeanS: 100, ScheduledS: 300}},
		storetest.SegmentTimes(t, fx.store))

	learn(10, 200*time.Second, 360*time.Second)
	rows := storetest.SegmentTimes(t, fx.store)
	require.Len(t, rows, 1)
	assert.Equal(t, 50, rows[0].Runs, "the count stops at the cap")
	// Ten steps of a fiftieth each: 200 - 100 x (49/50)^10.
	assert.InDelta(t, 118.293, rows[0].MeanS, 0.001)
	assert.InDelta(t, 310.976, rows[0].ScheduledS, 0.001)
}

// TestLearnEndedTrips_AFailureLearnsNothing: when a drive cannot be kept,
// none of the batch is, and its trips are still to learn from.
func TestLearnEndedTrips_AFailureLearnsNothing(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	first := fx.ended("T1", fx.now.Add(-3*time.Hour), fx.now.Add(-2*time.Hour))
	second := fx.ended("T4", fx.now.Add(-2*time.Hour), fx.now.Add(-time.Hour))

	_, err := fx.store.LearnEndedTrips(ctx, fx.now, 10, func(trip arrivals.EndedTrip, _ []model.LocationPoint) []arrivals.Stretch {
		if trip.ID == second {
			return []arrivals.Stretch{drive("ST2", "ST3", 24, time.Minute, time.Minute)}
		}
		return []arrivals.Stretch{drive("ST1", "ST2", 8, time.Minute, time.Minute)}
	})

	require.Error(t, err, "hour 24 breaks the table's check")
	assert.Empty(t, storetest.SegmentTimes(t, fx.store), "the first trip's drive is not kept either")
	assert.Empty(t, storetest.LearnedTrips(t, fx.store))

	var again []int64
	taken, err := fx.store.LearnEndedTrips(ctx, fx.now, 10, func(trip arrivals.EndedTrip, _ []model.LocationPoint) []arrivals.Stretch {
		again = append(again, trip.ID)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 2, taken)
	assert.Equal(t, []int64{first, second}, again)
}

// TestLearnEndedTrips_PassesOverATripAnotherServerHolds: a trip locked by
// another transaction is left to it, without waiting.
func TestLearnEndedTrips_PassesOverATripAnotherServerHolds(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	held := fx.ended("T1", fx.now.Add(-3*time.Hour), fx.now.Add(-2*time.Hour))
	free := fx.ended("T4", fx.now.Add(-2*time.Hour), fx.now.Add(-time.Hour))

	other, err := pgx.Connect(ctx, storetest.TestDatabaseURL(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close(context.Background()) })
	tx, err := other.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, "SELECT id FROM trips WHERE id = $1 FOR UPDATE", held)
	require.NoError(t, err)

	var got []int64
	take := func() int {
		t.Helper()
		got = nil
		within, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		taken, err := fx.store.LearnEndedTrips(within, fx.now, 10, func(trip arrivals.EndedTrip, _ []model.LocationPoint) []arrivals.Stretch {
			got = append(got, trip.ID)
			return nil
		})
		require.NoError(t, err)
		return taken
	}

	assert.Equal(t, 1, take())
	assert.Equal(t, []int64{free}, got)

	require.NoError(t, tx.Rollback(ctx))
	assert.Equal(t, 1, take())
	assert.Equal(t, []int64{held}, got, "it is there to learn from once the other lets go")
}

// TestSegmentTimes: what the store gives to predict from is what was kept,
// with its seconds as durations.
func TestSegmentTimes(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	fx.ended("T1", fx.now.Add(-2*time.Hour), fx.now.Add(-time.Hour))

	none, err := fx.store.SegmentTimes(ctx)
	require.NoError(t, err)
	assert.NotNil(t, none)
	assert.Empty(t, none)

	_, err = fx.store.LearnEndedTrips(ctx, fx.now, 1, func(arrivals.EndedTrip, []model.LocationPoint) []arrivals.Stretch {
		saturday := drive("ST2", "ST3", 17, 250*time.Second, 300*time.Second)
		saturday.DayType = arrivals.Saturday
		return []arrivals.Stretch{
			drive("ST1", "ST2", 8, 88*time.Second, 300*time.Second),
			drive("ST1", "ST2", 8, 89*time.Second, 300*time.Second),
			saturday,
		}
	})
	require.NoError(t, err)

	got, err := fx.store.SegmentTimes(ctx)

	require.NoError(t, err)
	assert.ElementsMatch(t, []arrivals.SegmentTime{
		{FromStopID: "ST1", ToStopID: "ST2", DayType: arrivals.Weekday, Hour: 8, Runs: 2, Took: 88500 * time.Millisecond, Scheduled: 300 * time.Second},
		{FromStopID: "ST2", ToStopID: "ST3", DayType: arrivals.Saturday, Hour: 17, Runs: 1, Took: 250 * time.Second, Scheduled: 300 * time.Second},
	}, got)
}
