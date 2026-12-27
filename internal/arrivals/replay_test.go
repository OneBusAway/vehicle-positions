package arrivals_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// runOf is a run of trip on the service day that began at day, the vehicle
// reaching its stops at these clocks. A clock below zero is a stop whose time
// is not known.
func runOf(trip *rider.TripInfo, day time.Time, clocks ...time.Duration) arrivals.Run {
	reached := make([]time.Time, len(clocks))
	for i, c := range clocks {
		if c >= 0 {
			reached[i] = day.Add(c)
		}
	}
	return arrivals.Run{Trip: trip, DayStart: day, Reached: reached}
}

const unknown = -time.Second

func replay(ix *rider.Index, scoreFrom time.Time, runs ...arrivals.Run) arrivals.Report {
	return arrivals.Replay(slices.Values(runs), ix.Timezone(), scoreFrom)
}

func counts(scores []arrivals.Scores) []int {
	got := make([]int, 0, len(scores))
	for i := range scores {
		got = append(got, scores[i].Learned.Count())
	}
	return got
}

// OB leaves OB1 a minute late, is two minutes late at OB2 and OB3, a minute
// late at OB4 and on time at OB5. From each stop it reached, every stop after
// it is predicted: ten predictions.
//
// The timetable alone misses by each stop's own lateness: 300 s over the four
// stops from OB1, 180 from OB2, 60 from OB3 and 0 from OB4. With the delay
// measured at the stop the prediction is made from, 60, 120, 120 and 60 s, it
// misses by 180, 180, 180 and 60. Nothing is learned yet, so the learned
// prediction is that one.
func TestReplay_ScoresEveryStopAheadOfEachStopReached(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart

	got := replay(ix, time.Time{}, runOf(ob, day, hms(14, 1, 0), hms(14, 7, 0), hms(14, 12, 0), hms(14, 16, 0), hms(14, 20, 0)))

	assert.Equal(t, 1, got.Runs)
	assert.Equal(t, 4, got.Stretches)
	assert.Equal(t, 10, got.All.Timetable.Count())
	assert.Equal(t, 54*time.Second, got.All.Timetable.Mean())
	assert.Equal(t, 10, got.All.Delay.Count())
	assert.Equal(t, time.Minute, got.All.Delay.Mean())
	assert.Equal(t, got.All.Delay, got.All.Learned)
	assert.Zero(t, got.All.LearnedCloser)
	assert.Zero(t, got.All.DelayMuchCloser)

	// By the timetable OB2, OB3, OB4 and OB5 are 5, 10, 15 and 20 minutes
	// ahead of OB1, and so on from each stop after it.
	assert.Equal(t, []int{0, 4, 5, 1, 0}, counts(got.ByHorizon[:]))
	assert.Equal(t, []int{10}, counts(got.ByWeek))
}

// OB2 to OB3 takes seven minutes every day where the timetable gives five.
// The first day's two runs are predicted with nothing learned, the second
// with no more: a day teaches when it is over. The next day's run is
// predicted with both.
func TestReplay_ADayIsPredictedWithWhatTheDaysBeforeItTaught(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	slow := []time.Duration{hms(14, 0, 0), hms(14, 5, 0), hms(14, 12, 0), hms(14, 17, 0), hms(14, 22, 0)}

	first := replay(ix, time.Time{}, runOf(ob, day, slow...), runOf(ob, day, slow...))

	assert.Equal(t, 2, first.Runs)
	assert.Equal(t, 8, first.Stretches)
	assert.Equal(t, 20, first.All.Learned.Count())
	assert.Equal(t, first.All.Delay, first.All.Learned)

	next := day.AddDate(0, 0, 1)
	both := replay(ix, next, runOf(ob, day, slow...), runOf(ob, day, slow...), runOf(ob, next, slow...))

	assert.Equal(t, 3, both.Runs)
	assert.Equal(t, 12, both.Stretches)
	require.Equal(t, 10, both.All.Learned.Count(), "only the second day is scored")
	// On time until OB2, then two minutes late: the six predictions made at
	// OB1 and OB2 for OB3, OB4 and OB5 miss by 120 s with the delay alone.
	assert.Equal(t, 72*time.Second, both.All.Delay.Mean())
	// Two drives of 420 s for 300 make the estimate (2*420 + 5*(300+240/7))/7.
	over := (2*420+5*(300+240.0/7))/7 - 300
	assert.InDelta(t, 6*(120-over)/10, both.All.Learned.Mean().Seconds(), 0.5)
	assert.Equal(t, 6, both.All.LearnedCloser)
	assert.Zero(t, both.All.DelayMuchCloser)
}

func TestReplay_CountsWhereTheDelayAloneWasMuchCloser(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	slow := []time.Duration{hms(14, 0, 0), hms(14, 5, 0), hms(14, 20, 0), hms(14, 25, 0), hms(14, 30, 0)}
	onTime := []time.Duration{hms(14, 0, 0), hms(14, 5, 0), hms(14, 10, 0), hms(14, 15, 0), hms(14, 20, 0)}

	got := replay(ix, day.AddDate(0, 0, 1), runOf(ob, day, slow...), runOf(ob, day, slow...), runOf(ob, day.AddDate(0, 0, 1), onTime...))

	// Two drives ten minutes over put the estimate well over a minute out
	// for the six predictions across the stretch, on a day it ran to time.
	assert.Equal(t, 10, got.All.Learned.Count())
	assert.Zero(t, got.All.Delay.Mean())
	assert.Zero(t, got.All.LearnedCloser)
	assert.Equal(t, 6, got.All.DelayMuchCloser)
}

// Five drives of OB2 to OB3 that took 380 s for 300 put its estimate a
// minute over: (5*380 + 5*(300+40))/10 = 360. On a day the vehicle runs to
// time, the six predictions across the stretch are a minute out where the
// delay alone is right. A minute is not over a minute; a second more is.
func TestReplay_MuchCloserIsByOverAMinute(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	onTime := []time.Duration{hms(14, 0, 0), hms(14, 5, 0), hms(14, 10, 0), hms(14, 15, 0), hms(14, 20, 0)}

	cases := []struct {
		name string
		took time.Duration
		miss time.Duration
		much int
	}{
		{"a minute out", 380 * time.Second, 36 * time.Second, 0},
		// 381 s make it 60.75 s over, which is 61 to the second.
		{"a second more", 381 * time.Second, 36600 * time.Millisecond, 6},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var runs []arrivals.Run
			for range 5 {
				runs = append(runs, runOf(ob, day, hms(14, 0, 0), hms(14, 5, 0), hms(14, 5, 0)+c.took, hms(14, 5, 0)+c.took+5*time.Minute, hms(14, 5, 0)+c.took+10*time.Minute))
			}
			runs = append(runs, runOf(ob, day.AddDate(0, 0, 1), onTime...))

			got := replay(ix, day.AddDate(0, 0, 1), runs...)

			require.Equal(t, 10, got.All.Learned.Count())
			assert.Zero(t, got.All.Delay.Mean())
			assert.Equal(t, c.miss, got.All.Learned.Mean())
			assert.Equal(t, c.much, got.All.DelayMuchCloser)
			assert.Zero(t, got.All.LearnedCloser)
		})
	}
}

func TestReplay_AStopWhoseTimeIsNotKnown(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart

	got := replay(ix, time.Time{}, runOf(ob, day, hms(14, 0, 0), hms(14, 5, 0), unknown, hms(14, 15, 0), hms(14, 20, 0)))

	// Nothing is predicted from OB3 or for it: 3 + 2 + 1 are left, and two
	// stretches.
	assert.Equal(t, 6, got.All.Learned.Count())
	assert.Equal(t, 2, got.Stretches)
}

// Further from its timetable than tracking takes a vehicle to be on the run,
// no delay is measured and so nothing is predicted from the stop. The stop is
// still predicted for from the ones before it.
func TestReplay_PredictsNothingFromAStopTheVehicleIsTooFarOffTheTimetableAt(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart

	cases := []struct {
		name string
		ob2  time.Duration
		want int
	}{
		{"90 minutes late", hms(15, 35, 0), 10},
		{"a second more", hms(15, 35, 1), 7},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := replay(ix, time.Time{}, runOf(ob, day, hms(14, 0, 0), c.ob2, hms(15, 40, 0), hms(15, 45, 0), hms(15, 50, 0)))
			assert.Equal(t, c.want, got.All.Learned.Count())
		})
	}
}

// At a stop the timetable holds a vehicle at, it is on time from the stop's
// arrival to its departure, as in the feed.
func TestReplay_MeasuresTheDelayAtAStopAsTrackingDoes(t *testing.T) {
	ix, trip := outAndBack(t)
	day := reportingtest.ReportDayStart
	ob := *trip
	ob.StopTimes = slices.Clone(trip.StopTimes)
	ob.StopTimes[3].Departure = hms(14, 17, 0)

	// Reaches OB4 a minute into its two-minute hold and OB5 on time.
	got := replay(ix, time.Time{}, runOf(&ob, day, unknown, unknown, unknown, hms(14, 16, 0), hms(14, 20, 0)))

	require.Equal(t, 1, got.All.Delay.Count())
	assert.Zero(t, got.All.Delay.Mean())
}

func TestReplay_RunsBeforeScoreFromOnlyTeach(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	onTime := []time.Duration{hms(14, 0, 0), hms(14, 5, 0), hms(14, 10, 0), hms(14, 15, 0), hms(14, 20, 0)}
	runs := []arrivals.Run{runOf(ob, day, onTime...), runOf(ob, day.AddDate(0, 0, 7), onTime...), runOf(ob, day.AddDate(0, 0, 15), onTime...)}

	all := replay(ix, time.Time{}, runs...)
	assert.Equal(t, []int{10, 10, 10}, counts(all.ByWeek))
	assert.Equal(t, 30, all.All.Learned.Count())

	// The weeks are still counted from the first run.
	later := replay(ix, day.AddDate(0, 0, 7), runs...)
	assert.Equal(t, 3, later.Runs)
	assert.Equal(t, 12, later.Stretches)
	assert.Equal(t, []int{0, 10, 10}, counts(later.ByWeek))
	assert.Equal(t, 20, later.All.Learned.Count())
}

// New York's clocks went forward on 8 March 2026 and back on 1 November, so
// the service day of the 15th began 14 days less an hour after that of the
// 1st, and the one of 8 November 14 days and an hour after 25 October. Each is
// still the first day of its week.
//
// Only the March dates fail on weeks counted in hours, (day - first) / 168 h:
// there the 8th began 167 hours after the 1st, in the week before. No dates
// across a clock going back can fail that way. A day n days after the first
// begins 24n hours after it, plus the hour the clock went back, which puts it
// later in its own week but never in the next. The November dates show that
// counting dates gets that change right too.
func TestReplay_WeeksAreCountedInDaysAcrossAClockChange(t *testing.T) {
	_, ob := outAndBack(t)
	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	onTime := []time.Duration{hms(14, 0, 0), hms(14, 5, 0), hms(14, 10, 0), hms(14, 15, 0), hms(14, 20, 0)}
	dayOf := func(date string) time.Time {
		start, err := rider.ServiceDayStart(date, ny)
		require.NoError(t, err)
		return start
	}
	for _, dates := range [][]string{{"20260301", "20260308", "20260315"}, {"20261025", "20261101", "20261108"}} {
		runs := make([]arrivals.Run, 0, len(dates))
		for _, date := range dates {
			runs = append(runs, runOf(ob, dayOf(date), onTime...))
		}

		got := arrivals.Replay(slices.Values(runs), ny, time.Time{})

		assert.Equal(t, []int{10, 10, 10}, counts(got.ByWeek), dates)
	}
}

// A trip in frequencies.txt has no timetable to predict against. Its drives
// still teach what the road takes.
func TestReplay_ATripRunByHeadwayTeachesAndIsNotScored(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	gn := ridertest.MustTrip(t, ix, "GN")
	require.True(t, gn.InFrequencies())
	clocks := make([]time.Duration, len(gn.StopTimes))
	for i := range clocks {
		clocks[i] = hms(9, 3*i, 0)
	}

	got := replay(ix, time.Time{}, runOf(gn, reportingtest.ReportDayStart, clocks...))

	assert.Equal(t, 1, got.Runs)
	assert.Equal(t, len(gn.StopTimes)-1, got.Stretches)
	assert.Zero(t, got.All.Learned.Count())
	assert.Empty(t, got.ByWeek)
}

func TestReplay_OfNothing(t *testing.T) {
	ix, _ := outAndBack(t)

	got := replay(ix, time.Time{})

	assert.Zero(t, got.Runs)
	assert.Zero(t, got.All.Learned.Count())
	assert.Zero(t, got.All.Learned.Mean())
	assert.Zero(t, got.All.Learned.Within(0.9))
}

// The replay learns in memory as the store does in the database: the same
// drives as TestLearnEndedTrips_KeepsTheLastFiftyDrives come to the same row.
func TestTableLearn_KeepsTheLastFiftyDrivesAsTheStoreDoes(t *testing.T) {
	table := arrivals.NewTable(nil)
	drive := func(took, scheduled float64) arrivals.Stretch {
		return arrivals.Stretch{FromStopID: "ST1", ToStopID: "ST2", DayType: arrivals.Weekday, Hour: 8, Took: seconds(took), Scheduled: seconds(scheduled)}
	}

	for range arrivals.MaxRuns {
		table.Learn(drive(100, 300))
	}
	runs, took, scheduled := table.Kept("ST1", "ST2", arrivals.Weekday, 8)
	assert.Equal(t, 50, runs)
	assert.InDelta(t, 100, took, 1e-9)
	assert.InDelta(t, 300, scheduled, 1e-9)

	for range 10 {
		table.Learn(drive(200, 360))
	}
	runs, took, scheduled = table.Kept("ST1", "ST2", arrivals.Weekday, 8)
	assert.Equal(t, 50, runs, "the count stops at the cap")
	assert.InDelta(t, 118.293, took, 0.001)
	assert.InDelta(t, 310.976, scheduled, 0.001)
	// And the stop pair's usual difference follows: 50 x (118.293 - 310.976)
	// over 55, from the 300 s the timetable gives.
	assert.InDelta(t, 300+50*(118.293-310.976)/55, table.Estimate("ST1", "ST2", arrivals.Sunday, 8, 5*time.Minute).Seconds(), 0.01)
}

// Misses are kept in bins five seconds wide, and a share of them is under the
// top of the bin it ends in: of 100 misses, a second to 100 s, half are under
// 55 s, since the 50th is in the bin from 50 s.
func TestTally(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	var runs []arrivals.Run
	for late := 1; late <= 100; late++ {
		runs = append(runs, runOf(ob, day, unknown, unknown, unknown, hms(14, 15, 0), hms(14, 20, late)))
	}

	got := replay(ix, time.Time{}, runs...).All.Delay

	assert.Equal(t, 100, got.Count())
	assert.Equal(t, 50500*time.Millisecond, got.Mean())
	assert.Equal(t, 55*time.Second, got.Within(0.5))
	assert.Equal(t, 95*time.Second, got.Within(0.9))
	assert.Equal(t, 105*time.Second, got.Within(1))
	assert.Equal(t, 5*time.Second, got.Within(0))
}

func TestTally_AMissOverAnHourCountsAsAnHour(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart

	got := replay(ix, time.Time{}, runOf(ob, day, unknown, unknown, unknown, hms(14, 15, 0), hms(15, 45, 0))).All.Delay

	assert.Equal(t, 85*time.Minute, got.Mean())
	assert.Equal(t, time.Hour, got.Within(0.9))
}

func TestReplayWaitsForOvernightObservations(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	next := day.AddDate(0, 0, 1)
	// Last night's run is still on the road after the day being scored starts.
	atHour := func(hour time.Duration) *rider.TripInfo {
		trip := *ob
		trip.StopTimes = slices.Clone(ob.StopTimes)
		offset := hour - ob.StopTimes[0].Departure
		for i := range trip.StopTimes {
			trip.StopTimes[i].Arrival += offset
			trip.StopTimes[i].Departure += offset
		}
		return &trip
	}
	late := runOf(atHour(25*time.Hour), day, hms(25, 0, 0), hms(25, 5, 0), hms(25, 12, 0), hms(25, 17, 0), hms(25, 22, 0))
	early := runOf(atHour(0), next, hms(0, 0, 0), hms(0, 5, 0), hms(0, 12, 0), hms(0, 17, 0), hms(0, 22, 0))
	report := replay(ix, next, late, early)
	require.NotZero(t, report.All.Delay.Count())
	assert.Equal(t, report.All.Delay.Mean(), report.All.Learned.Mean())
}
