package alerting_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// newBlockWatcher is a watcher with main's defaults, reading the schedule ix.
func newBlockWatcher(ix *rider.Index) *alerting.AlertWatcher {
	w := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.NotStartedSettings)
	w.WatchRoutes(func() *rider.Index { return ix })
	return w
}

// t1Run is van-7's run of T1, a minute late and done by 08:12.
func t1Run() model.TripSummary {
	return alertingtest.BlockRun(7, "van-7", "T1", alertingtest.OnBlockDay(8, 1, 0), alertingtest.OnBlockDay(8, 12, 0))
}

func TestAlerts_NotStarted(t *testing.T) {
	w := newBlockWatcher(alertingtest.BlockFixtureIndex(t))
	run := t1Run()
	due := alertingtest.OnBlockDay(8, 30, 0) // T7
	after := alertingtest.NotStartedSettings.NotStartedAfter

	tests := []struct {
		name     string
		sinceDue time.Duration
		want     bool
	}{
		{"just under", after - time.Second, false},
		{"exactly at", after, false},
		{"just over", after + time.Second, true},
		{"a second before T7 is due to arrive", 10*time.Minute - time.Second, true},
		{"when T7 is due to arrive", 10 * time.Minute, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			now := due.Add(tc.sinceDue)
			got := w.NotStarted(nil, []model.TripSummary{run}, now)

			if !tc.want {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, alerting.AlertNotStarted, got[0].Kind)
			assert.Equal(t, due.UTC(), got[0].Since)
			assert.Equal(t, int64(tc.sinceDue/time.Second), got[0].DurationSeconds)
			assert.Equal(t, run, got[0].Trip, "the trip the vehicle ran last")
			assert.Equal(t, &alerting.AlertNextTrip{GtfsTripID: "T7", RouteID: "R1", BlockID: "B1"}, got[0].NextTrip)
		})
	}
}

func TestAlerts_NotStartedRequiresThePreviousTripToMatchAServiceRun(t *testing.T) {
	ix := alertingtest.BlockFixtureIndex(t)
	w := newBlockWatcher(ix)
	saturday := alertingtest.OnBlockDay(0, 0, 0).AddDate(0, 0, 3)
	require.False(t, ix.ActiveOn(ridertest.MustTrip(t, ix, "T1"), "20261121"))
	require.True(t, ix.ActiveOn(ridertest.MustTrip(t, ix, "T2"), "20261121"))

	// An unscheduled Saturday trip can still be started in the driver app.
	// It does not establish who is working Saturday's block.
	trip := alertingtest.BlockRun(7, "van-7", "T1", saturday.Add(8*time.Hour+time.Minute), saturday.Add(8*time.Hour+12*time.Minute))
	now := saturday.Add(9*time.Hour + 6*time.Minute)
	assert.Empty(t, w.NotStarted(nil, []model.TripSummary{trip}, now))
}

// TestAlerts_NotStartedWhileTheVehicleRuns: a vehicle with a trip running is
// busy, on its block or off it.
func TestAlerts_NotStartedWhileTheVehicleRuns(t *testing.T) {
	w := newBlockWatcher(alertingtest.BlockFixtureIndex(t))
	late := alertingtest.OnBlockDay(8, 36, 0)

	t.Run("its last trip still running", func(t *testing.T) {
		running := alertingtest.BlockRun(7, "van-7", "T1", alertingtest.OnBlockDay(8, 1, 0), time.Time{})
		assert.Empty(t, w.NotStarted([]model.TripSummary{running}, []model.TripSummary{running}, late))
	})

	t.Run("a trip off the schedule running", func(t *testing.T) {
		other := alertingtest.BlockRun(8, "van-7", "", alertingtest.OnBlockDay(8, 20, 0), time.Time{})
		assert.Empty(t, w.NotStarted([]model.TripSummary{other}, []model.TripSummary{t1Run()}, late))
	})
}

// TestAlerts_NotStartedMovesOnWithTheBlock: once the next trip has started,
// whichever vehicle started it, the block's following trip is the one to
// watch, and the vehicle that ran the block's latest trip is the one working
// it. Trips that do not run that day are passed over.
func TestAlerts_NotStartedMovesOnWithTheBlock(t *testing.T) {
	w := newBlockWatcher(alertingtest.BlockFixtureIndex(t))
	relief := alertingtest.BlockRun(8, "van-8", "T7", alertingtest.OnBlockDay(8, 30, 0), alertingtest.OnBlockDay(8, 41, 0))
	recent := []model.TripSummary{t1Run(), relief}

	assert.Empty(t, w.NotStarted(nil, recent, alertingtest.OnBlockDay(8, 36, 0)), "T7 left on time")

	due := alertingtest.OnBlockDay(9, 10, 0) // T8: T2 at 09:00 runs on Saturdays only
	got := w.NotStarted(nil, recent, due.Add(alertingtest.NotStartedSettings.NotStartedAfter+time.Second))
	require.Len(t, got, 1, "one alert for the block, not one per vehicle that ran it")
	assert.Equal(t, relief, got[0].Trip)
	assert.Equal(t, "T8", got[0].NextTrip.GtfsTripID)
	assert.Equal(t, due.UTC(), got[0].Since)
}

// TestAlerts_NotStartedAfterARerun: a trip run twice by one vehicle, after an
// end by mistake or a relief mid-trip, gives the block to the later run,
// whatever order the trips are listed in.
func TestAlerts_NotStartedAfterARerun(t *testing.T) {
	w := newBlockWatcher(alertingtest.BlockFixtureIndex(t))
	first := alertingtest.BlockRun(7, "van-7", "T1", alertingtest.OnBlockDay(8, 1, 0), alertingtest.OnBlockDay(8, 3, 0))
	again := alertingtest.BlockRun(8, "van-7", "T1", alertingtest.OnBlockDay(8, 4, 0), alertingtest.OnBlockDay(8, 13, 0))

	tests := []struct {
		name   string
		recent []model.TripSummary
	}{
		{"listed by start", []model.TripSummary{first, again}},
		{"listed the other way", []model.TripSummary{again, first}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := w.NotStarted(nil, tc.recent, alertingtest.OnBlockDay(8, 36, 0))
			require.Len(t, got, 1, "T7 is still due")
			assert.Equal(t, again, got[0].Trip)
			assert.Equal(t, "T7", got[0].NextTrip.GtfsTripID)
		})
	}
}

// TestAlerts_NotStartedRerunByAnotherVehicle: a second vehicle that reruns a
// trip, after a breakdown say, takes its block over, whether the first vehicle
// stands idle or has gone on to something else.
func TestAlerts_NotStartedRerunByAnotherVehicle(t *testing.T) {
	w := newBlockWatcher(alertingtest.BlockFixtureIndex(t))
	brokeDown := alertingtest.BlockRun(7, "van-7", "T1", alertingtest.OnBlockDay(8, 1, 0), alertingtest.OnBlockDay(8, 5, 0))
	rescue := alertingtest.BlockRun(8, "van-8", "T1", alertingtest.OnBlockDay(8, 10, 0), alertingtest.OnBlockDay(8, 20, 0))

	tests := []struct {
		name   string
		active []model.TripSummary
	}{
		{"first vehicle idle", nil},
		{"first vehicle busy elsewhere", []model.TripSummary{alertingtest.BlockRun(9, "van-7", "", alertingtest.OnBlockDay(8, 30, 0), time.Time{})}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := w.NotStarted(tc.active, []model.TripSummary{brokeDown, rescue}, alertingtest.OnBlockDay(8, 36, 0))
			require.Len(t, got, 1)
			assert.Equal(t, rescue, got[0].Trip)
		})
	}
}

// TestAlerts_NotStartedFollowsTheVehicle: a vehicle whose latest trip is on
// another block, or on none, is no longer working the block.
func TestAlerts_NotStartedFollowsTheVehicle(t *testing.T) {
	w := newBlockWatcher(alertingtest.BlockFixtureIndex(t))
	later := alertingtest.BlockRun(8, "van-7", "T4", alertingtest.OnBlockDay(8, 15, 0), alertingtest.OnBlockDay(8, 25, 0))

	assert.Empty(t, w.NotStarted(nil, []model.TripSummary{t1Run(), later}, alertingtest.OnBlockDay(8, 36, 0)))
}

// TestAlerts_NotStartedNeedsABlock: only a trip on a block the schedule gives,
// with a next trip that day, has a next trip to be late with.
func TestAlerts_NotStartedNeedsABlock(t *testing.T) {
	blocks := alertingtest.BlockFixtureIndex(t)
	headway := ridertest.FixtureIndexEdited(t, alertingtest.BlockEdit, ridertest.FixtureMember{Name: "frequencies.txt",
		Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT1,06:00:00,22:00:00,600,0\n"})
	require.True(t, ridertest.MustTrip(t, headway, "T1").FrequencyBased)
	require.Equal(t, "B1", ridertest.MustTrip(t, headway, "T1").BlockID)
	headwayNext := ridertest.FixtureIndexEdited(t, alertingtest.BlockEdit, ridertest.FixtureMember{Name: "frequencies.txt",
		Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT7,08:30:00,09:00:00,600,0\n"})
	require.True(t, ridertest.MustTrip(t, headwayNext, "T7").FrequencyBased)

	tests := []struct {
		name string
		ix   *rider.Index
		run  model.TripSummary
		now  time.Time
	}{
		{"trip on no block, with another after it", blocks, alertingtest.BlockRun(7, "van-7", "T4", alertingtest.OnBlockDay(10, 0, 0), alertingtest.OnBlockDay(10, 11, 0)), alertingtest.OnBlockDay(10, 36, 0)},
		{"last trip of its block", blocks, alertingtest.BlockRun(7, "van-7", "T8", alertingtest.OnBlockDay(9, 10, 0), alertingtest.OnBlockDay(9, 21, 0)), alertingtest.OnBlockDay(9, 40, 0)},
		{"headway trip", headway, t1Run(), alertingtest.OnBlockDay(8, 36, 0)},
		{"headway trip next", headwayNext, t1Run(), alertingtest.OnBlockDay(8, 36, 0)},
		{"trip not in the schedule", blocks, alertingtest.BlockRun(7, "van-7", "T9", alertingtest.OnBlockDay(8, 1, 0), alertingtest.OnBlockDay(8, 12, 0)), alertingtest.OnBlockDay(8, 36, 0)},
		{"no schedule loaded", nil, t1Run(), alertingtest.OnBlockDay(8, 36, 0)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newBlockWatcher(tc.ix)
			assert.Empty(t, w.NotStarted(nil, []model.TripSummary{tc.run}, tc.now))
		})
	}

	t.Run("watcher never given a schedule", func(t *testing.T) {
		w := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.NotStartedSettings)
		assert.Empty(t, w.NotStarted(nil, []model.TripSummary{t1Run()}, alertingtest.OnBlockDay(8, 36, 0)))
	})
}

func TestAlerts_ListIncludesNotStarted(t *testing.T) {
	ix := alertingtest.BlockFixtureIndex(t)
	relief := alertingtest.BlockRun(8, "van-8", "T7", alertingtest.OnBlockDay(8, 30, 0), alertingtest.OnBlockDay(8, 41, 0))
	now := alertingtest.OnBlockDay(9, 16, 0) // T8 was due at 09:10

	t.Run("with blocks watched", func(t *testing.T) {
		// van-9 has been on a trip since 09:12 without a report, so it went
		// quiet after T8 was due.
		quiet := alertingtest.BlockRun(9, "van-9", "", alertingtest.OnBlockDay(9, 12, 0), time.Time{})
		store := &alertingtest.BlockTripsStore{Recent: []model.TripSummary{t1Run(), relief, quiet}}
		store.Trips = []model.TripSummary{quiet}
		w := alerting.NewAlertWatcher(store, alertingtest.NotStartedSettings)
		w.SetWatchingSince(alertingtest.OnBlockDay(7, 0, 0))
		w.WatchRoutes(func() *rider.Index { return ix })
		w.WatchBlocks(store)

		got, err := w.List(context.Background(), now)
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, alerting.AlertNotStarted, got[0].Kind, "longest-running first, whatever the kind")
		assert.Equal(t, alerting.AlertQuiet, got[1].Kind)
		assert.Equal(t, now.Add(-alerting.NotStartedLookback), store.From)
		assert.Equal(t, now, store.To)
	})

	t.Run("without", func(t *testing.T) {
		store := &alertingtest.BlockTripsStore{Recent: []model.TripSummary{t1Run(), relief}}
		w := alerting.NewAlertWatcher(store, alertingtest.NotStartedSettings)
		w.WatchRoutes(func() *rider.Index { return ix })

		got, err := w.List(context.Background(), now)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("the trips cannot be read", func(t *testing.T) {
		store := &alertingtest.BlockTripsStore{Err: errors.New("database down")}
		w := alerting.NewAlertWatcher(store, alertingtest.NotStartedSettings)
		w.WatchRoutes(func() *rider.Index { return ix })
		w.WatchBlocks(store)

		_, err := w.List(context.Background(), now)
		assert.ErrorContains(t, err, "database down")
	})
}

// TestAlerts_NotStartedConcurrent lists alerts while reports come in, for the
// race detector.
func TestAlerts_NotStartedConcurrent(t *testing.T) {
	ix := alertingtest.BlockFixtureIndex(t)
	store := &alertingtest.BlockTripsStore{Recent: []model.TripSummary{t1Run()}}
	w := alerting.NewAlertWatcher(store, alertingtest.NotStartedSettings)
	w.WatchRoutes(func() *rider.Index { return ix })
	w.WatchBlocks(store)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for n := range 200 {
			pos := ridertest.AlongT1(float64(n), 5)
			w.Report(&model.LocationReport{VehicleID: "van-7", TripID: "T7", Latitude: pos.Lat, Longitude: pos.Lon}, alertingtest.OnBlockDay(8, 30, n))
		}
	}()
	go func() {
		defer wg.Done()
		for n := range 200 {
			_, err := w.List(context.Background(), alertingtest.OnBlockDay(8, 36, n))
			assert.NoError(t, err)
		}
	}()
	wg.Wait()
}
