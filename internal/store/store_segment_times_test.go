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
// for each of offsets seconds after it started. A trip that ended before
// dayAgo, model.MaxHistoryAge before now, is learned from whatever its trail
// holds, as no fix of it can still be uploaded.
type learnFixture struct {
	store  *store.Store
	userID int64
	now    time.Time
	dayAgo time.Time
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
	now := time.Now().Truncate(time.Second)
	return learnFixture{store: st, userID: userID, now: now, dayAgo: now.Add(-model.MaxHistoryAge), ended: ended}
}

func drive(from, to string, hour int, took, scheduled time.Duration) arrivals.Stretch {
	return arrivals.Stretch{FromStopID: from, ToStopID: to, DayType: arrivals.Weekday, Hour: hour, Took: took, Scheduled: scheduled}
}

// TestLearnEndedTrips: each ended trip is handed over once with its own
// trail, what comes back is added to the kept times, and the trip is marked.
func TestLearnEndedTrips(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	first := fx.ended("T1", fx.dayAgo.Add(-3*time.Hour), fx.dayAgo.Add(-2*time.Hour), 10, 20, 30)
	second := fx.ended("T4", fx.dayAgo.Add(-2*time.Hour), fx.dayAgo.Add(-time.Hour), 10)
	empty := fx.ended("", fx.dayAgo.Add(-50*time.Minute), fx.dayAgo.Add(-40*time.Minute))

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
		{
			From:               "ST1",
			To:                 "ST2",
			DayType:            0,
			Hour:               8,
			Runs:               2,
			MeanS:              90,
			ScheduledS:         270,
			VarianceRuns:       2,
			ResidualMeanS:      -180,
			ResidualVarianceS2: 1600,
		},
		{
			From:               "ST1",
			To:                 "ST2",
			DayType:            0,
			Hour:               9,
			Runs:               1,
			MeanS:              90,
			ScheduledS:         300,
			VarianceRuns:       1,
			ResidualMeanS:      -210,
			ResidualVarianceS2: 0,
		},
		{
			From:               "ST1",
			To:                 "ST2",
			DayType:            2,
			Hour:               8,
			Runs:               1,
			MeanS:              70,
			ScheduledS:         300,
			VarianceRuns:       1,
			ResidualMeanS:      -230,
			ResidualVarianceS2: 0,
		},
		{
			From:               "ST2",
			To:                 "ST3",
			DayType:            0,
			Hour:               8,
			Runs:               1,
			MeanS:              330,
			ScheduledS:         300,
			VarianceRuns:       1,
			ResidualMeanS:      30,
			ResidualVarianceS2: 0,
		},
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
	a := fx.ended("A", fx.dayAgo.Add(-5*time.Hour), fx.dayAgo.Add(-4*time.Hour))
	b := fx.ended("B", fx.dayAgo.Add(-4*time.Hour), fx.dayAgo.Add(-3*time.Hour))
	c := fx.ended("C", fx.dayAgo.Add(-3*time.Hour), fx.dayAgo.Add(-2*time.Hour))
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

// TestLearnEndedTrips_WaitsForTheWholeTrail: a trip that ended within the
// last day is taken once its trail reaches its end, a fix in it recorded
// arrivals.TrailEndEarly or less before end_time, and is handed that trail.
// A fix near the end that ListTrails puts in no trail of the trip does not
// count. One whose trail stops short, most often a trip driven out of
// coverage whose fixes the phone has yet to upload, waits for them, or for
// the day after which none can come.
func TestLearnEndedTrips_WaitsForTheWholeTrail(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	early, skew := arrivals.TrailEndEarly, model.MaxTimestampSkew
	// A fix of the driver's on the trip's vehicle, recorded at after the
	// trip's end and received after it was recorded.
	type fix struct{ at, received time.Duration }
	cases := []struct {
		name   string
		length time.Duration
		fixes  []fix
		taken  bool
	}{
		{"a fix at the start of the end's window", time.Hour, []fix{{-early, time.Second}}, true},
		{"a fix a second before it", time.Hour, []fix{{-early - time.Second, time.Second}}, false},
		{"a fix from before the end, sent a minute late", time.Hour, []fix{{-10 * time.Second, time.Minute}}, true},
		{"a fix stamped the second it ended, received after", time.Hour, []fix{{0, time.Second}}, false},
		{"a fix stamped after the end by a clock ahead, received as it ended", time.Hour, []fix{{skew, -skew}}, true},
		{"a fix stamped further ahead", time.Hour, []fix{{skew + time.Second, -skew - time.Second}}, false},
		{"the next trip's live fix", time.Hour, []fix{{time.Minute, time.Second}}, false},
		{"the next trip's fix, uploaded later", time.Hour, []fix{{time.Minute, time.Hour}}, false},
		{"the end's fixes, uploaded later", time.Hour, []fix{{-time.Minute, time.Hour}}, true},
		{"a fix from before a three-minute trip started", 3 * time.Minute, []fix{{-4 * time.Minute, time.Second}}, false},
		{"one from before it started, uploaded later", 3 * time.Minute, []fix{{-4 * time.Minute, time.Hour}}, false},
		{"the trip before's fix, stamped after this one started by a clock ahead", 3 * time.Minute, []fix{{-150 * time.Second, -90 * time.Second}}, false},
		{"no fix", time.Hour, nil, false},
	}
	ids := make([]int64, len(cases))
	var noFixEnd time.Time
	for i, c := range cases {
		// An hour and a half apart, so that no fix is near another trip.
		start := fx.now.Add(-22*time.Hour + time.Duration(i)*90*time.Minute)
		end := start.Add(c.length)
		ids[i] = fx.ended(c.name, start, end)
		for _, f := range c.fixes {
			at := end.Add(f.at)
			_, err := fx.store.Pool().Exec(ctx,
				`INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
				 VALUES ('bus-trip-1', $1, $2, 47.6, -122.33, $3, $4)`,
				storetest.IDText(fx.userID), c.name, at.Unix(), at.Add(f.received))
			require.NoError(t, err)
		}
		if c.fixes == nil {
			noFixEnd = end
		}
	}
	closed := fx.ended("closed", fx.dayAgo.Add(-time.Hour-time.Second), fx.dayAgo.Add(-time.Second))
	stillOpen := fx.ended("still open", fx.dayAgo.Add(-time.Hour), fx.dayAgo)

	// Fixes at the end of the trip with none that are not of it: the next
	// driver's of the same vehicle, and the driver's on another vehicle.
	_, err := fx.store.Pool().Exec(ctx, `INSERT INTO vehicles (id, label) VALUES ('bus-trip-2', 'Bus 2')`)
	require.NoError(t, err)
	for _, other := range [][2]string{{"bus-trip-1", storetest.IDText(fx.userID + 1)}, {"bus-trip-2", storetest.IDText(fx.userID)}} {
		_, err := fx.store.Pool().Exec(ctx,
			`INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
			 VALUES ($1, $2, 'X', 47.6, -122.33, $3, $4)`, other[0], other[1], noFixEnd.Unix(), noFixEnd)
		require.NoError(t, err)
	}

	trails := map[int64]int{}
	_, err = fx.store.LearnEndedTrips(ctx, fx.now, 20, func(trip arrivals.EndedTrip, trail []model.LocationPoint) []arrivals.Stretch {
		trails[trip.ID] = len(trail)
		return nil
	})
	require.NoError(t, err)

	for i, c := range cases {
		n, taken := trails[ids[i]]
		if assert.Equal(t, c.taken, taken, c.name) && taken {
			assert.Equal(t, len(c.fixes), n, "%s: handed the trail that reached its end", c.name)
		}
	}
	assert.Contains(t, trails, closed)
	assert.NotContains(t, trails, stillOpen)
}

// TestLearnEndedTrips_ATripEndedOfflineWaitsThroughTheNextOne: a driver ends
// a trip out of coverage and starts the next on the same vehicle once the
// phone is back, before it has uploaded the first trip's last stretch. The
// next trip's fixes are not the first's, so the first waits for its own, and
// each is handed its own trail.
func TestLearnEndedTrips_ATripEndedOfflineWaitsThroughTheNextOne(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	start := fx.now.Add(-3 * time.Hour)
	firstEnd := start.Add(30 * time.Minute)
	first := fx.ended("T1", start, firstEnd, 60)
	nextStart := firstEnd.Add(time.Minute)
	next := fx.ended("T4", nextStart, nextStart.Add(30*time.Minute), 30, 29*60+30)

	trails := map[int64][]int64{}
	take := func() []int64 {
		t.Helper()
		var got []int64
		_, err := fx.store.LearnEndedTrips(ctx, fx.now, 10, func(trip arrivals.EndedTrip, trail []model.LocationPoint) []arrivals.Stretch {
			got = append(got, trip.ID)
			for _, p := range trail {
				trails[trip.ID] = append(trails[trip.ID], p.Timestamp)
			}
			return nil
		})
		require.NoError(t, err)
		return got
	}

	assert.Equal(t, []int64{next}, take())
	assert.Equal(t, []int64{nextStart.Add(30 * time.Second).Unix(), nextStart.Add(29*time.Minute + 30*time.Second).Unix()}, trails[next])

	// Back in coverage, the phone uploads the first trip's last stretch.
	kept := []time.Time{start.Add(10 * time.Minute), firstEnd.Add(-30 * time.Second)}
	for _, at := range kept {
		_, err := fx.store.Pool().Exec(ctx,
			`INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
			 VALUES ('bus-trip-1', $1, 'T1', 47.6, -122.33, $2, now())`, storetest.IDText(fx.userID), at.Unix())
		require.NoError(t, err)
	}

	assert.Equal(t, []int64{first}, take())
	assert.Equal(t, []int64{start.Add(time.Minute).Unix(), kept[0].Unix(), kept[1].Unix()}, trails[first])
}

// TestLearnEndedTrips_KeepsTheLastFiftyDrives: up to arrivals.MaxRuns drives a
// row's means are plain means, and from then on each drive moves them by a
// fiftieth of how far it is from them.
func TestLearnEndedTrips_KeepsTheLastFiftyDrives(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	fx.ended("T1", fx.dayAgo.Add(-2*time.Hour), fx.dayAgo.Add(-time.Hour))
	fx.ended("T1", fx.dayAgo.Add(-time.Hour), fx.dayAgo.Add(-30*time.Minute))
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

	assert.Equal(t, []storetest.SegmentTime{{
		From:               "ST1",
		To:                 "ST2",
		Hour:               8,
		Runs:               50,
		MeanS:              100,
		ScheduledS:         300,
		VarianceRuns:       50,
		ResidualMeanS:      -200,
		ResidualVarianceS2: 0,
	}}, storetest.SegmentTimes(t, fx.store))

	learn(10, 200*time.Second, 360*time.Second)
	rows := storetest.SegmentTimes(t, fx.store)
	require.Len(t, rows, 1)
	assert.Equal(t, 50, rows[0].Runs, "the count stops at the cap")
	// Ten steps of a fiftieth each: 200 - 100 x (49/50)^10.
	assert.InDelta(t, 118.293, rows[0].MeanS, 0.001)
	assert.InDelta(t, 310.976, rows[0].ScheduledS, 0.001)

	// The residual starts at -200 seconds. Ten observations of -160 seconds
	// then move the variance accumulator by one fiftieth each time.
	wantMean, wantVariance := -200.0, 0.0
	alpha := 1.0 / float64(arrivals.MaxRuns)

	for range 10 {
		delta := -160 - wantMean
		wantMean += alpha * delta
		wantVariance = (1 - alpha) * (wantVariance + alpha*delta*delta)
	}

	assert.Equal(t, arrivals.MaxRuns, rows[0].VarianceRuns)
	assert.InDelta(t, wantMean, rows[0].ResidualMeanS, 1e-6)
	assert.InDelta(t, wantVariance, rows[0].ResidualVarianceS2, 1e-6)
	assert.Greater(t, rows[0].ResidualVarianceS2, 0.0)
}

// TestLearnEndedTrips_AFailureLearnsNothing: when a drive cannot be kept,
// none of the batch is, and its trips are still to learn from.
func TestLearnEndedTrips_AFailureLearnsNothing(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	first := fx.ended("T1", fx.dayAgo.Add(-3*time.Hour), fx.dayAgo.Add(-2*time.Hour))
	second := fx.ended("T4", fx.dayAgo.Add(-2*time.Hour), fx.dayAgo.Add(-time.Hour))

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
	held := fx.ended("T1", fx.dayAgo.Add(-3*time.Hour), fx.dayAgo.Add(-2*time.Hour))
	free := fx.ended("T4", fx.dayAgo.Add(-2*time.Hour), fx.dayAgo.Add(-time.Hour))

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
	fx.ended("T1", fx.dayAgo.Add(-2*time.Hour), fx.dayAgo.Add(-time.Hour))

	none, err := fx.store.SegmentTimes(ctx, time.Time{})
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

	got, err := fx.store.SegmentTimes(ctx, time.Time{})

	require.NoError(t, err)
	require.Len(t, got, 2)
	changed := got[0].UpdatedAt
	assert.WithinDuration(t, time.Now(), changed, time.Minute, "stamped by the database as it learned")
	assert.ElementsMatch(t, []arrivals.SegmentTime{
		{
			FromStopID:       "ST1",
			ToStopID:         "ST2",
			DayType:          arrivals.Weekday,
			Hour:             8,
			Runs:             2,
			Took:             88500 * time.Millisecond,
			Scheduled:        300 * time.Second,
			VarianceRuns:     2,
			ResidualMean:     -211500 * time.Millisecond,
			ResidualVariance: 0.25,
			UpdatedAt:        changed,
		},
		{
			FromStopID:       "ST2",
			ToStopID:         "ST3",
			DayType:          arrivals.Saturday,
			Hour:             17,
			Runs:             1,
			Took:             250 * time.Second,
			Scheduled:        300 * time.Second,
			VarianceRuns:     1,
			ResidualMean:     -50 * time.Second,
			ResidualVariance: 0,
			UpdatedAt:        changed,
		},
	}, got, "one transaction stamps its rows alike")

	// Only what changed after a time is read: here the row a later trip
	// adds to.
	fx.ended("T4", fx.dayAgo.Add(-time.Hour), fx.dayAgo.Add(-30*time.Minute))
	_, err = fx.store.LearnEndedTrips(ctx, fx.now, 1, func(arrivals.EndedTrip, []model.LocationPoint) []arrivals.Stretch {
		return []arrivals.Stretch{drive("ST1", "ST2", 8, 91*time.Second, 300*time.Second)}
	})
	require.NoError(t, err)

	later, err := fx.store.SegmentTimes(ctx, changed)

	require.NoError(t, err)
	require.Len(t, later, 1)

	assert.Equal(t, "ST1", later[0].FromStopID)
	assert.Equal(t, 3, later[0].Runs)
	assert.True(t, later[0].UpdatedAt.After(changed))

	// The third observation updates the residual variance.
	assert.Equal(t, 3, later[0].VarianceRuns)
	assert.InDelta(t, -210.6666666667, later[0].ResidualMean.Seconds(), 1e-6)
	assert.InDelta(t, 1.5555555556, later[0].ResidualVariance, 1e-6)

	nothing, err := fx.store.SegmentTimes(ctx, later[0].UpdatedAt)
	require.NoError(t, err)
	assert.Empty(t, nothing, "only after the time, not at it")
}

func TestLearnEndedTrips_InitializesVarianceForLegacyRow(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()

	fx.ended(
		"T1",
		fx.dayAgo.Add(-3*time.Hour),
		fx.dayAgo.Add(-2*time.Hour),
	)

	// Simulate a row created before the variance migration. Existing model
	// columns have values, while all new variance columns remain NULL.
	_, err := fx.store.Pool().Exec(ctx, `
        INSERT INTO segment_times (
            from_stop_id,
            to_stop_id,
            day_type,
            hour,
            runs,
            mean_s,
            scheduled_s
        )
        VALUES ('ST1', 'ST2', 0, 8, 10, 100, 90)
    `)
	require.NoError(t, err)

	var varianceIsNull, residualMeanIsNull, residualVarianceIsNull bool
	err = fx.store.Pool().QueryRow(ctx, `
        SELECT
            variance_runs IS NULL,
            residual_mean_s IS NULL,
            residual_variance_s2 IS NULL
        FROM segment_times
        WHERE from_stop_id = 'ST1' AND to_stop_id = 'ST2'
          AND day_type = 0 AND hour = 8
    `).Scan(
		&varianceIsNull,
		&residualMeanIsNull,
		&residualVarianceIsNull,
	)
	require.NoError(t, err)

	assert.True(t, varianceIsNull)
	assert.True(t, residualMeanIsNull)
	assert.True(t, residualVarianceIsNull)

	taken, err := fx.store.LearnEndedTrips(
		ctx,
		fx.now,
		1,
		func(arrivals.EndedTrip, []model.LocationPoint) []arrivals.Stretch {
			return []arrivals.Stretch{
				drive(
					"ST1",
					"ST2",
					8,
					120*time.Second,
					90*time.Second,
				),
			}
		},
	)
	require.NoError(t, err)
	require.Equal(t, 1, taken)

	rows := storetest.SegmentTimes(t, fx.store)
	require.Len(t, rows, 1)

	// The first post-migration observation initializes variance history.
	assert.Equal(t, 1, rows[0].VarianceRuns)
	assert.InDelta(t, 30, rows[0].ResidualMeanS, 1e-9)
	assert.Zero(t, rows[0].ResidualVarianceS2)

	// The old mean fields still use their existing adaptive update.
	assert.Equal(t, 11, rows[0].Runs)
	assert.InDelta(t, 100+(120-100.0)/11, rows[0].MeanS, 1e-9)
	assert.InDelta(t, 90+(90-90.0)/11, rows[0].ScheduledS, 1e-9)
}
