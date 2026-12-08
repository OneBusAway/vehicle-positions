package arrivals_test

import (
	"context"
	"errors"
	"slices"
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
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// learnStore is a store of ended trips to learn from. Each call takes up to
// limit of them, as the real one does; the first failures calls fail instead.
// It keeps rows as the kept times, which the first readFailures reads of them
// fail to give.
type learnStore struct {
	mu           sync.Mutex
	waiting      []arrivals.EndedTrip
	trails       map[int64][]model.LocationPoint
	failures     int
	rows         []arrivals.SegmentTime
	readFailures int
	reads        int
	sinces       []time.Time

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

func (s *learnStore) SegmentTimes(_ context.Context, since time.Time) ([]arrivals.SegmentTime, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	s.sinces = append(s.sinces, since)
	if s.readFailures > 0 {
		s.readFailures--
		return nil, errors.New("database is away")
	}
	changed := make([]arrivals.SegmentTime, 0, len(s.rows))
	for _, r := range s.rows {
		if r.UpdatedAt.After(since) {
			changed = append(changed, r)
		}
	}
	return changed, nil
}

// keep adds kept times, replacing any for the same stop pair, kind of day
// and hour, and fail makes the next n reads of them fail.
func (s *learnStore) keep(rows ...arrivals.SegmentTime) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rows {
		s.rows = slices.DeleteFunc(s.rows, func(k arrivals.SegmentTime) bool {
			return k.FromStopID == r.FromStopID && k.ToStopID == r.ToStopID && k.DayType == r.DayType && k.Hour == r.Hour
		})
		s.rows = append(s.rows, r)
	}
}

// readSince is when each read asked for the kept times that changed after.
func (s *learnStore) readSince() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sinces)
}

func (s *learnStore) fail(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readFailures = n
}

func (s *learnStore) timesRead() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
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

// blockingStore holds each call for trips until its context is cancelled. It
// keeps rows as the kept times.
type blockingStore struct {
	entered chan struct{}
	rows    []arrivals.SegmentTime
}

func (s *blockingStore) SegmentTimes(context.Context, time.Time) ([]arrivals.SegmentTime, error) {
	return s.rows, nil
}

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

// obDelays is the delay predicted at each stop ahead of a vehicle standing
// at OB's second stop at 14:05, on time.
func obDelays(t *testing.T, ix *rider.Index, predict tracking.ArrivalPredictor) []float64 {
	t.Helper()
	ob := ridertest.MustTrip(t, ix, "OB")
	day := reportingtest.ReportDayStart
	got := predict(ob, day, ix.Timezone(), ob.StopTimes[1].AlongShape, day.Add(reportingtest.HMS(14, 5, 0)), 0)
	delays := make([]float64, 0, len(got))
	for _, a := range got {
		delays = append(delays, a.Delay.Seconds())
	}
	return delays
}

// learnedAt is when slowOB3 was learned, on the database's clock.
var learnedAt = time.Date(2026, 9, 2, 21, 0, 0, 0, time.UTC)

// slowOB3 is five drives of OB2 to OB3 that took a minute longer than the
// five the timetable gives: 45 s over with the five at its pace.
var slowOB3 = arrivals.SegmentTime{FromStopID: "OB2", ToStopID: "OB3", DayType: arrivals.Weekday, Hour: 14, Runs: 5, Took: 6 * time.Minute, Scheduled: 5 * time.Minute, UpdatedAt: learnedAt}

// TestLearner_PredictsWithTheKeptTimes: the predictor answers in the stops'
// own ids and sequence numbers, from the times the learner read at start.
func TestLearner_PredictsWithTheKeptTimes(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	ob := ridertest.MustTrip(t, ix, "OB")
	st := &learnStore{rows: []arrivals.SegmentTime{slowOB3}}

	predict := startLearner(t, st, func() *rider.Index { return ix }, time.Hour).Predictor()

	require.Eventually(t, func() bool { return slices.Equal(obDelays(t, ix, predict), []float64{0, 45, 45, 45}) }, eventually, tick)
	day := reportingtest.ReportDayStart
	got := predict(ob, day, ix.Timezone(), ob.StopTimes[1].AlongShape, day.Add(reportingtest.HMS(14, 5, 0)), 0)
	assert.Equal(t, []tracking.PredictedArrival{
		{StopID: "OB2", StopSequence: 2, Time: day.Add(reportingtest.HMS(14, 5, 0)), Delay: 0},
		{StopID: "OB3", StopSequence: 3, Time: day.Add(reportingtest.HMS(14, 10, 45)), Delay: 45 * time.Second},
		{StopID: "OB4", StopSequence: 4, Time: day.Add(reportingtest.HMS(14, 15, 45)), Delay: 45 * time.Second},
		{StopID: "OB5", StopSequence: 5, Time: day.Add(reportingtest.HMS(14, 20, 45)), Delay: 45 * time.Second},
	}, got)

	// Past the last stop there is nothing ahead.
	assert.Nil(t, predict(ob, day, ix.Timezone(), ob.Shape.Length+100, day.Add(reportingtest.HMS(14, 25, 0)), 0))
}

// TestLearner_PredictsWithTheKeptTimesDuringTheFirstPass: a server turned on
// over a backlog of trips may take a while over its first pass, and predicts
// with what is already kept while it does.
func TestLearner_PredictsWithTheKeptTimesDuringTheFirstPass(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &blockingStore{entered: make(chan struct{}, 1), rows: []arrivals.SegmentTime{slowOB3}}

	predict := startLearner(t, st, func() *rider.Index { return ix }, time.Hour).Predictor()
	<-st.entered

	assert.Equal(t, []float64{0, 45, 45, 45}, obDelays(t, ix, predict))
}

// TestLearner_ReadsTheKeptTimesAgainAfterEachPass: what a pass, or another
// server on the same database, learned is predicted with from the next pass.
func TestLearner_ReadsTheKeptTimesAgainAfterEachPass(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &learnStore{}
	predict := startLearner(t, st, func() *rider.Index { return ix }, tick).Predictor()
	require.Eventually(t, func() bool { return st.timesRead() >= 2 }, eventually, tick)
	assert.Equal(t, []float64{0, 0, 0, 0}, obDelays(t, ix, predict), "nothing kept is the timetable and the delay")

	st.keep(slowOB3)

	assert.Eventually(t, func() bool { return slices.Equal(obDelays(t, ix, predict), []float64{0, 45, 45, 45}) }, eventually, tick)
}

// TestLearner_KeepsTheTimesItHasWhenTheyCannotBeRead: a read that fails
// leaves the times read last, not none, and the next pass reads again.
func TestLearner_KeepsTheTimesItHasWhenTheyCannotBeRead(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &learnStore{rows: []arrivals.SegmentTime{slowOB3}}
	predict := startLearner(t, st, func() *rider.Index { return ix }, tick).Predictor()
	require.Eventually(t, func() bool { return slices.Equal(obDelays(t, ix, predict), []float64{0, 45, 45, 45}) }, eventually, tick)

	st.fail(1000)
	onTime := slowOB3
	onTime.Took, onTime.UpdatedAt = onTime.Scheduled, learnedAt.Add(time.Hour)
	st.keep(onTime)
	reads := st.timesRead()
	require.Eventually(t, func() bool { return st.timesRead() >= reads+3 }, eventually, tick)
	assert.Equal(t, []float64{0, 45, 45, 45}, obDelays(t, ix, predict))

	st.fail(0)
	assert.Eventually(t, func() bool { return slices.Equal(obDelays(t, ix, predict), []float64{0, 0, 0, 0}) }, eventually, tick)
}

// TestLearner_ReadsWhatChangedAfterTheFirstRead: after reading every kept
// time, a pass reads those that changed since, a little before the latest
// it has read so that a transaction slow to commit is not missed, and takes
// them in beside the others.
func TestLearner_ReadsWhatChangedAfterTheFirstRead(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &learnStore{rows: []arrivals.SegmentTime{slowOB3}}
	predict := startLearner(t, st, func() *rider.Index { return ix }, tick).Predictor()
	require.Eventually(t, func() bool { return slices.Equal(obDelays(t, ix, predict), []float64{0, 45, 45, 45}) }, eventually, tick)
	// readsFrom is whether n reads have asked for what changed after since.
	// Each read is taken in before the next is asked, so the table then holds
	// what all but the last of them read.
	readsFrom := func(since time.Time, n int) func() bool {
		return func() bool {
			return len(slices.DeleteFunc(st.readSince(), func(s time.Time) bool { return !s.Equal(since) })) >= n
		}
	}
	require.Eventually(t, readsFrom(learnedAt.Add(-arrivals.ReadAgain), 1), eventually, tick)
	assert.Equal(t, time.Time{}, st.readSince()[0], "the first read is of every kept time")

	// A pass ten minutes later learns OB3 to OB4 is as slow. OB2 to OB3,
	// which did not change since, is not read again.
	later := learnedAt.Add(10 * time.Minute)
	slowOB4 := slowOB3
	slowOB4.FromStopID, slowOB4.ToStopID, slowOB4.UpdatedAt = "OB3", "OB4", later
	st.keep(slowOB4)
	require.Eventually(t, func() bool { return slices.Equal(obDelays(t, ix, predict), []float64{0, 45, 90, 90}) }, eventually, tick)
	require.Eventually(t, readsFrom(later.Add(-arrivals.ReadAgain), 2), eventually, tick)
	assert.Equal(t, []float64{0, 45, 90, 90}, obDelays(t, ix, predict), "OB2 to OB3 is kept, though not read again")

	// A transaction that began before that pass's, and so is stamped
	// before it, commits after it was read.
	onTime := slowOB3
	onTime.Took, onTime.UpdatedAt = onTime.Scheduled, later.Add(-time.Minute)
	st.keep(onTime)
	require.Eventually(t, func() bool { return slices.Equal(obDelays(t, ix, predict), []float64{0, 0, 45, 45}) }, eventually, tick)
	reads := len(st.readSince())
	assert.Eventually(t, func() bool {
		since := st.readSince()
		return len(since) > reads && since[len(since)-1].Equal(later.Add(-arrivals.ReadAgain))
	}, eventually, tick, "reads go on from the latest change, not the last read")
}

// TestLearner_PredictsTheTimetableUntilTheTimesAreRead: before the kept times
// have been read, the predictions are the timetable plus the delay, not none.
func TestLearner_PredictsTheTimetableUntilTheTimesAreRead(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	st := &learnStore{rows: []arrivals.SegmentTime{slowOB3}, readFailures: 1000}

	predict := startLearner(t, st, func() *rider.Index { return ix }, tick).Predictor()

	require.Eventually(t, func() bool { return st.timesRead() >= 2 }, eventually, tick)
	assert.Equal(t, []float64{0, 0, 0, 0}, obDelays(t, ix, predict))
}
