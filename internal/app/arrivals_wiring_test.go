package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
)

// askedStore counts how often it is asked for trips to learn from or for the
// kept times.
type askedStore struct{ asked atomic.Int32 }

func (s *askedStore) LearnEndedTrips(context.Context, time.Time, int,
	func(arrivals.EndedTrip, []model.LocationPoint) []arrivals.Stretch) (int, error) {
	s.asked.Add(1)
	return 0, nil
}

func (s *askedStore) SegmentTimes(context.Context, time.Time) ([]arrivals.SegmentTime, error) {
	s.asked.Add(1)
	return nil, nil
}

// TestStartArrivalLearning_OnlyWhenTurnedOn: a learner reads the kept times as
// soon as it starts and stopping waits for it, so once stop returns the store
// has been asked if, and only if, one was started. Off, there is no predictor
// to place vehicles with.
func TestStartArrivalLearning_OnlyWhenTurnedOn(t *testing.T) {
	cases := []struct {
		name    string
		setting string
		learns  bool
	}{
		{"unset", "", false},
		{"false", "false", false},
		{"true", "true", true},
		{"not a boolean falls back to off", "on please", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ARRIVAL_PREDICTIONS_ENABLED", tc.setting)
			ix := reportingtest.ReportFixtureIndex(t)
			st := &askedStore{}

			predict, stop := startArrivalLearning(st, func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance)
			stop()

			assert.Equal(t, tc.learns, st.asked.Load() > 0)
			assert.Equal(t, tc.learns, predict != nil)
		})
	}
}

// TestStartArrivalLearning_LearnsTheFixtureDay runs the whole path on the
// database: the fixture day's ended trips are read with their trails, placed
// on the schedule and kept, and predicted with. T1 and RE both leave ST1 in
// the 8 o'clock hour of a Wednesday and take 88 s to reach ST2, which their
// timetables give 300 s.
func TestStartArrivalLearning_LearnsTheFixtureDay(t *testing.T) {
	t.Setenv("ARRIVAL_PREDICTIONS_ENABLED", "true")
	st := storetest.New(t)
	storetest.ClearTripTestData(t, st)
	t.Cleanup(func() { storetest.ClearTripTestData(t, st) })
	storetest.ClearSegmentTimes(t, st)
	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	storetest.StoreReportDay(t, st, trips, trails)

	predict, stop := startArrivalLearning(st, func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance)
	t.Cleanup(stop)

	require.Eventually(t, func() bool { return len(storetest.LearnedTrips(t, st)) == len(trips) }, 10*time.Second, 20*time.Millisecond,
		"every ended trip is done with, the ones with nothing to learn from too")
	kept := storetest.SegmentTimes(t, st)
	assert.Contains(t, kept, storetest.SegmentTime{
		From:               "ST1",
		To:                 "ST2",
		DayType:            0,
		Hour:               8,
		Runs:               2,
		MeanS:              88,
		ScheduledS:         300,
		VarianceRuns:       2,
		ResidualMeanS:      -212,
		ResidualVarianceS2: 0,
	})
	for _, row := range kept {
		assert.NotEqual(t, "GONE", row.From, "a trip the schedule no longer has teaches nothing")
	}

	// The day's five runs reached ST2 in 88 s of the 300 the timetable gives,
	// T1 and RE at 8. That is (2*88 + 5*(300 - 5*212/10))/7 = 164 s, so a
	// vehicle leaving ST1 on time the next Wednesday, still within 30 m of
	// it, is expected at ST2 2:16 early, as what the store now gives
	// predicts.
	t1 := ridertest.MustTrip(t, ix, "T1")
	day := reportingtest.ReportDayStart.AddDate(0, 0, 7)
	leaving, now := reporting.LeftStopAt(t1, 0), day.Add(reportingtest.HMS(8, 0, 0))
	rows, err := st.SegmentTimes(context.Background(), time.Time{})
	require.NoError(t, err)
	want := arrivals.Predict(arrivals.NewTable(rows), t1, day, ix.Timezone(), leaving, now, 0)
	require.Len(t, want, 3)
	require.Equal(t, -136*time.Second, want[1].Delay)
	require.Eventually(t, func() bool {
		got := predict(t1, day, ix.Timezone(), leaving, now, 0)
		return len(got) == 3 && got[1].StopID == "ST2" && got[1].Delay == want[1].Delay && got[2].Delay == want[2].Delay
	}, 10*time.Second, 20*time.Millisecond, "the times learned are read back to predict with")
}

// TestTripLocator_FollowsTheSetting: the tracker main builds places vehicles
// with the predictor only when the setting gave one. Off, a vehicle carries
// no predictions; on, it carries one for each stop ahead.
func TestTripLocator_FollowsTheSetting(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	index := func() *rider.Index { return ix }
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[on], func(t *testing.T) {
			var predict tracking.ArrivalPredictor
			if on {
				predict = tracking.ArrivalPredictor(func(*rider.TripInfo, time.Time, *time.Location, float64, time.Time, time.Duration) []tracking.PredictedArrival {
					return []tracking.PredictedArrival{{StopID: "ST3"}, {StopID: "RT2"}, {StopID: "RT1"}}
				})
			}
			tracker := tracking.NewTracker(5 * time.Minute)
			t.Cleanup(tracker.Stop)
			tracker.SetTripLocator(tripLocator(index, rider.DefaultThresholds().MaxShapeDistance, predict))

			require.True(t, tracker.UpdateAuthorized(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 8, 30)), time.Now()))

			vehicles := tracker.ActiveVehicles()
			require.Len(t, vehicles, 1)
			require.NotNil(t, vehicles[0].ScheduleDeviation, "placed either way")
			assert.Equal(t, on, vehicles[0].PredictedArrivals != nil)
		})
	}
}
