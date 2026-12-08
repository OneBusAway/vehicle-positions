package arrivals_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// A generated agency: one route of ten stops four minutes apart, a trip every
// half hour from 06:00 to 20:00, from Monday 7 September 2026 on UTC's clock.
const (
	generatedStops   = 10
	generatedStretch = 4 * time.Minute
)

var generatedMonday = time.Date(2026, 9, 7, 0, 0, 0, 0, time.UTC)

// generatedRuns is days of the generated agency's runs. Each leaves its first
// stop up to five minutes late or a minute early, and drives each stretch in
// its four minutes times pace (for the stretch's first stop, on that weekday
// and in that hour) give or take noise, a share of the stretch's time. The
// same seed gives the same runs.
func generatedRuns(seed uint64, days int, noise float64, pace func(stop int, weekday time.Weekday, hour int) float64) []arrivals.Run {
	random := rand.New(rand.NewPCG(seed, seed))
	var runs []arrivals.Run
	for d := range days {
		day := generatedMonday.AddDate(0, 0, d)
		for leave := 6 * time.Hour; leave <= 20*time.Hour; leave += 30 * time.Minute {
			trip := &rider.TripInfo{ID: fmt.Sprintf("G%04d", int(leave.Minutes()))}
			for i := range generatedStops {
				clock := leave + time.Duration(i)*generatedStretch
				trip.StopTimes = append(trip.StopTimes, rider.StopTimeInfo{StopID: fmt.Sprintf("S%d", i), Sequence: i + 1, Arrival: clock, Departure: clock})
			}
			at := day.Add(leave + time.Duration(random.IntN(361)-60)*time.Second)
			reached := []time.Time{at}
			for i := range generatedStops - 1 {
				took := generatedStretch.Seconds() * pace(i, at.Weekday(), at.Hour()) * (1 + noise*random.NormFloat64())
				at = at.Add(time.Duration(max(took, 30) * float64(time.Second)).Round(time.Second))
				reached = append(reached, at)
			}
			runs = append(runs, arrivals.Run{Trip: trip, DayStart: day, Reached: reached})
		}
	}
	return runs
}

func asScheduled(int, time.Weekday, int) float64 { return 1 }

// The middle of the route takes half as long again in the weekday peaks.
func rushHour(stop int, weekday time.Weekday, hour int) float64 {
	peak := (hour >= 7 && hour < 10) || (hour >= 16 && hour < 19)
	if peak && stop >= 3 && stop <= 5 && weekday != time.Saturday && weekday != time.Sunday {
		return 1.5
	}
	return 1
}

// Vehicles that drive every stretch in the time the timetable gives it teach
// nothing the timetable does not say: the learned prediction is the delay
// measured carried forward, which is right to the second.
func TestReplayGenerated_VehiclesOnTheTimetableTieTodaysFeed(t *testing.T) {
	runs := generatedRuns(1, 14, 0, asScheduled)

	got := arrivals.Replay(slices.Values(runs), time.UTC, time.Time{})

	require.Equal(t, 14*29, got.Runs)
	require.Equal(t, 14*29*45, got.All.Learned.Count())
	assert.Equal(t, got.All.Delay, got.All.Learned)
	assert.Zero(t, got.All.Learned.Mean())
	assert.NotZero(t, got.All.Timetable.Mean(), "they leave late, which the timetable alone misses")
	assert.Zero(t, got.All.LearnedCloser)
	assert.Zero(t, got.All.DelayMuchCloser)
}

// A slowdown the timetable does not have is learned for the hours and the
// kind of day it happens in. The first week starts with nothing learned and
// already misses by less than the delay alone; from the second the misses
// are over a third smaller.
func TestReplayGenerated_ARushHourSlowdownIsLearned(t *testing.T) {
	runs := generatedRuns(2, 21, 0.1, rushHour)

	got := arrivals.Replay(slices.Values(runs), time.UTC, time.Time{})

	require.Len(t, got.ByWeek, 3)
	for week, most := range []float64{0.95, 0.65, 0.65} {
		delay, learned := got.ByWeek[week].Delay.Mean().Seconds(), got.ByWeek[week].Learned.Mean().Seconds()
		t.Logf("week %d: with delay %.1f s, learned %.1f s", week+1, delay, learned)
		assert.Less(t, learned, most*delay, "week %d", week+1)
	}
	// Further ahead there are more slow stretches between the vehicle and
	// the stop, so more to gain.
	near, far := &got.ByHorizon[1], &got.ByHorizon[3]
	assert.Less(t, far.Learned.Mean().Seconds()/far.Delay.Mean().Seconds(), near.Learned.Mean().Seconds()/near.Delay.Mean().Seconds())
}

// With nothing to learn but noise, a day of history does not make the
// predictions worse than the delay alone by more than a part in twenty, on
// any of five seeds: an estimate moves only a little way on a little history.
func TestReplayGenerated_OneDayOfHistoryIsNoWorseThanTodaysFeed(t *testing.T) {
	for seed := uint64(1); seed <= 5; seed++ {
		runs := generatedRuns(seed, 2, 0.2, asScheduled)

		got := arrivals.Replay(slices.Values(runs), time.UTC, generatedMonday.AddDate(0, 0, 1))

		delay, learned := got.All.Delay.Mean().Seconds(), got.All.Learned.Mean().Seconds()
		t.Logf("seed %d: with delay %.1f s, learned %.1f s", seed, delay, learned)
		require.Equal(t, 29*45, got.All.Learned.Count())
		assert.LessOrEqual(t, learned, 1.05*delay, "seed %d", seed)
	}
}
