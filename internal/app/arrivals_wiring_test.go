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
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

// askedStore counts how often it is asked for trips to learn from.
type askedStore struct{ asked atomic.Int32 }

func (s *askedStore) LearnEndedTrips(context.Context, time.Time, int,
	func(arrivals.EndedTrip, []model.LocationPoint) []arrivals.Stretch) (int, error) {
	s.asked.Add(1)
	return 0, nil
}

// TestStartArrivalLearning_OnlyWhenTurnedOn: a learner looks for trips as soon
// as it starts and stopping waits for it, so once stop returns the store has
// been asked if, and only if, one was started.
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

			stop := startArrivalLearning(st, func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance)
			stop()

			assert.Equal(t, tc.learns, st.asked.Load() > 0)
		})
	}
}

// TestStartArrivalLearning_LearnsTheFixtureDay runs the whole path on the
// database: the fixture day's ended trips are read with their trails, placed
// on the schedule and kept. T1 and RE both leave ST1 in the 8 o'clock hour of
// a Wednesday and take 88 s to reach ST2, which their timetables give 300 s.
func TestStartArrivalLearning_LearnsTheFixtureDay(t *testing.T) {
	t.Setenv("ARRIVAL_PREDICTIONS_ENABLED", "true")
	st := storetest.New(t)
	storetest.ClearTripTestData(t, st)
	t.Cleanup(func() { storetest.ClearTripTestData(t, st) })
	storetest.ClearSegmentTimes(t, st)
	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	storetest.StoreReportDay(t, st, trips, trails)

	stop := startArrivalLearning(st, func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance)
	t.Cleanup(stop)

	require.Eventually(t, func() bool { return len(storetest.LearnedTrips(t, st)) == len(trips) }, 10*time.Second, 20*time.Millisecond,
		"every ended trip is done with, the ones with nothing to learn from too")
	kept := storetest.SegmentTimes(t, st)
	assert.Contains(t, kept, storetest.SegmentTime{From: "ST1", To: "ST2", DayType: 0, Hour: 8, Runs: 2, MeanS: 88, ScheduledS: 300})
	for _, row := range kept {
		assert.NotEqual(t, "GONE", row.From, "a trip the schedule no longer has teaches nothing")
	}
}
