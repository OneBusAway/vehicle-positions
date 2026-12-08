package arrivals_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// learnStore is a store of ended trips to learn from. Each call takes up to
// limit of them, as the real one does; the first failures calls fail instead.
type learnStore struct {
	mu       sync.Mutex
	waiting  []arrivals.EndedTrip
	trails   map[int64][]model.LocationPoint
	failures int

	calls   []int // how many trips each call that did not fail took
	cutoffs []time.Time
	learned map[int64][]arrivals.Stretch
}

func (s *learnStore) LearnEndedTrips(ctx context.Context, endedBefore time.Time, limit int,
	stretches func(arrivals.EndedTrip, []model.LocationPoint) []arrivals.Stretch) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failures > 0 {
		s.failures--
		return 0, errors.New("database is away")
	}
	taken := min(limit, len(s.waiting))
	if s.learned == nil {
		s.learned = make(map[int64][]arrivals.Stretch)
	}
	for _, trip := range s.waiting[:taken] {
		s.learned[trip.ID] = stretches(trip, s.trails[trip.ID])
	}
	s.waiting = s.waiting[taken:]
	s.calls = append(s.calls, taken)
	s.cutoffs = append(s.cutoffs, endedBefore)
	return taken, nil
}

func (s *learnStore) add(trips ...arrivals.EndedTrip) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waiting = append(s.waiting, trips...)
}

func (s *learnStore) took() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.calls...)
}

func (s *learnStore) stretchesOf(id int64) ([]arrivals.Stretch, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	got, ok := s.learned[id]
	return got, ok
}

const (
	eventually = 5 * time.Second
	tick       = 5 * time.Millisecond
)

func startLearner(t *testing.T, st arrivals.Store, index func() *rider.Index, every time.Duration) *arrivals.Learner {
	t.Helper()
	l := arrivals.StartLearner(st, index, rider.DefaultThresholds().MaxShapeDistance, every)
	t.Cleanup(l.Stop)
	return l
}

// TestLearner_LearnsFromEndedTrips: at start, without waiting for the first
// interval, each waiting trip's trail is placed on its GTFS trip and the
// stretches it shows are handed back.
func TestLearner_LearnsFromEndedTrips(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	trail := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart,
		reportingtest.StopLegs(reportingtest.HMS(7, 58, 0), reportingtest.HMS(8, 0, 0), reportingtest.HMS(8, 5, 0))(t1), nil)
	st := &learnStore{
		waiting: []arrivals.EndedTrip{{ID: 1, GTFSTripID: "T1"}, {ID: 2, GTFSTripID: "GONE"}, {ID: 3, GTFSTripID: "T1"}},
		trails:  map[int64][]model.LocationPoint{1: trail, 2: trail},
	}
	before := time.Now()

	startLearner(t, st, func() *rider.Index { return ix }, time.Hour)

	require.Eventually(t, func() bool { return len(st.took()) == 1 }, eventually, tick)
	assert.Equal(t, []int{3}, st.took())
	got, _ := st.stretchesOf(1)
	assert.Equal(t, []arrivals.Stretch{
		{FromStopID: "ST1", ToStopID: "ST2", DayType: arrivals.Weekday, Hour: 8, Took: 88 * time.Second, Scheduled: 5 * time.Minute},
		{FromStopID: "ST2", ToStopID: "ST3", DayType: arrivals.Weekday, Hour: 8, Took: 5 * time.Minute, Scheduled: 5 * time.Minute},
	}, got)
	gone, taken := st.stretchesOf(2)
	assert.True(t, taken, "a trip the schedule does not have is done with")
	assert.Empty(t, gone)
	none, taken := st.stretchesOf(3)
	assert.True(t, taken, "and so is a trip with no trail")
	assert.Empty(t, none)

	// A trip is left for as long as a live report may still arrive for it.
	st.mu.Lock()
	cutoff := st.cutoffs[0]
	st.mu.Unlock()
	assert.False(t, cutoff.Before(before.Add(-model.MaxTimestampSkew)))
	assert.False(t, cutoff.After(time.Now().Add(-model.MaxTimestampSkew)))
}

// TestLearner_WorksThroughABacklogInOnePass: a server turned on over many
// kept trips learns from them all at once, a batch at a time, and does not
// wait an interval between batches.
func TestLearner_WorksThroughABacklogInOnePass(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &learnStore{}
	for id := int64(1); id <= 120; id++ {
		st.add(arrivals.EndedTrip{ID: id, GTFSTripID: "T1"})
	}

	startLearner(t, st, func() *rider.Index { return ix }, time.Hour)

	require.Eventually(t, func() bool { return len(st.took()) == 3 }, eventually, tick)
	assert.Equal(t, []int{50, 50, 20}, st.took())
}

// TestLearner_AFullBatchIsFollowedByAnotherLook: a batch that came back full
// may not have been the last, so the pass looks once more.
func TestLearner_AFullBatchIsFollowedByAnotherLook(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &learnStore{}
	for id := int64(1); id <= 50; id++ {
		st.add(arrivals.EndedTrip{ID: id, GTFSTripID: "T1"})
	}

	startLearner(t, st, func() *rider.Index { return ix }, time.Hour)

	require.Eventually(t, func() bool { return len(st.took()) == 2 }, eventually, tick)
	assert.Equal(t, []int{50, 0}, st.took())
}

// TestLearner_LooksAgainEveryInterval: a trip that ends later is learned from
// at a later pass.
func TestLearner_LooksAgainEveryInterval(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &learnStore{}
	startLearner(t, st, func() *rider.Index { return ix }, tick)
	require.Eventually(t, func() bool { return len(st.took()) >= 1 }, eventually, tick)

	st.add(arrivals.EndedTrip{ID: 7, GTFSTripID: "T1"})

	assert.Eventually(t, func() bool { _, taken := st.stretchesOf(7); return taken }, eventually, tick)
}

// TestLearner_CarriesOnAfterAnError: a pass that fails is tried again at the
// next interval, and the trips are still there to learn from.
func TestLearner_CarriesOnAfterAnError(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &learnStore{waiting: []arrivals.EndedTrip{{ID: 1, GTFSTripID: "T1"}}, failures: 2}

	startLearner(t, st, func() *rider.Index { return ix }, tick)

	assert.Eventually(t, func() bool { _, taken := st.stretchesOf(1); return taken }, eventually, tick)
}

// TestLearner_WaitsForASchedule: with no schedule loaded nothing can be
// placed, so the trips are left alone until there is one.
func TestLearner_WaitsForASchedule(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &learnStore{waiting: []arrivals.EndedTrip{{ID: 1, GTFSTripID: "T1"}}}
	var mu sync.Mutex
	asked, loaded := 0, false
	index := func() *rider.Index {
		mu.Lock()
		defer mu.Unlock()
		asked++
		if !loaded {
			return nil
		}
		return ix
	}

	startLearner(t, st, index, tick)

	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return asked >= 3 }, eventually, tick)
	assert.Empty(t, st.took(), "three passes without a schedule asked the store for nothing")

	mu.Lock()
	loaded = true
	mu.Unlock()
	assert.Eventually(t, func() bool { _, taken := st.stretchesOf(1); return taken }, eventually, tick)
}

// blockingStore holds each call until its context is cancelled.
type blockingStore struct{ entered chan struct{} }

func (s *blockingStore) LearnEndedTrips(ctx context.Context, _ time.Time, _ int,
	_ func(arrivals.EndedTrip, []model.LocationPoint) []arrivals.Stretch) (int, error) {
	s.entered <- struct{}{}
	<-ctx.Done()
	return 0, ctx.Err()
}

// TestLearner_StopCancelsAPassInFlight: Stop does not wait for a pass to
// finish, returns once the learner has exited, and may be called again.
func TestLearner_StopCancelsAPassInFlight(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &blockingStore{entered: make(chan struct{}, 1)}
	l := arrivals.StartLearner(st, func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance, time.Hour)
	<-st.entered

	stopped := make(chan struct{})
	go func() {
		l.Stop()
		l.Stop()
		close(stopped)
	}()

	select {
	case <-stopped:
	case <-time.After(eventually):
		t.Fatal("Stop did not return while a pass was in flight")
	}
}
