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
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// OB is scheduled to leave OB1 at 14:00 and reach OB2, OB3, OB4 and OB5 at
// 14:05, 14:10, 14:15 and 14:20.
func outAndBack(t *testing.T) (*rider.Index, *rider.TripInfo) {
	t.Helper()
	ix := reportingtest.ReportFixtureIndex(t)
	return ix, ridertest.MustTrip(t, ix, "OB")
}

// obRow is five drives of OB's stretch out of its stop'th stop, in the given
// hour of a weekday, the timetable giving them five minutes.
func obRow(trip *rider.TripInfo, stop, hour int, took float64) arrivals.SegmentTime {
	return arrivals.SegmentTime{
		FromStopID: trip.StopTimes[stop].StopID, ToStopID: trip.StopTimes[stop+1].StopID,
		DayType: arrivals.Weekday, Hour: hour, Runs: 5, Took: seconds(took), Scheduled: 5 * time.Minute,
	}
}

// reached is where a stretch into trip's i'th stop ends, which is where
// tracking first says the vehicle is at the stop.
func reached(trip *rider.TripInfo, i int) float64 {
	return trip.StopTimes[i].AlongShape - tracking.StoppedAtDistance
}

// clocks is each arrival's time as a clock since day, and delays each one's
// delay in seconds.
func clocks(day time.Time, got []arrivals.Arrival) (stops []int, at []time.Duration, delays []float64) {
	for _, a := range got {
		stops = append(stops, a.Stop)
		at = append(at, a.At.Sub(day))
		delays = append(delays, a.Delay.Seconds())
	}
	return stops, at, delays
}

// With nothing learned, the delay measured now is every stop's: what a reader
// of today's feed works out from the trip's one delay.
func TestPredict_WithNothingLearnedIsTheTimetablePlusTheDelay(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	halfway := (ob.StopTimes[1].AlongShape + ob.StopTimes[2].AlongShape) / 2

	cases := []struct {
		name  string
		table *arrivals.Table
		along float64
		now   time.Duration
		delay time.Duration
		stops []int
		at    []time.Duration
	}{
		{"between stops and late", nil, halfway, hms(14, 9, 0), 90 * time.Second,
			[]int{2, 3, 4}, []time.Duration{hms(14, 11, 30), hms(14, 16, 30), hms(14, 21, 30)}},
		{"between stops and early", nil, halfway, hms(14, 6, 30), -time.Minute,
			[]int{2, 3, 4}, []time.Duration{hms(14, 9, 0), hms(14, 14, 0), hms(14, 19, 0)}},
		{"a table of other stops", arrivals.NewTable([]arrivals.SegmentTime{{FromStopID: "ST1", ToStopID: "ST2", Hour: 14, Runs: 50, Took: time.Hour}}),
			halfway, hms(14, 9, 0), 90 * time.Second,
			[]int{2, 3, 4}, []time.Duration{hms(14, 11, 30), hms(14, 16, 30), hms(14, 21, 30)}},
		// The stop it stands at is the first, at its own scheduled arrival
		// plus the delay, though that is behind it.
		{"at a stop", nil, ob.StopTimes[2].AlongShape, hms(14, 12, 0), 2 * time.Minute,
			[]int{2, 3, 4}, []time.Duration{hms(14, 12, 0), hms(14, 17, 0), hms(14, 22, 0)}},
		{"reaching a stop", nil, reached(ob, 2), hms(14, 12, 0), 2 * time.Minute,
			[]int{2, 3, 4}, []time.Duration{hms(14, 12, 0), hms(14, 17, 0), hms(14, 22, 0)}},
		// Pulled up just past the stop, it is still at it, as in the feed.
		{"just past a stop", nil, ob.StopTimes[2].AlongShape + tracking.StoppedAtDistance, hms(14, 12, 30), 2 * time.Minute,
			[]int{2, 3, 4}, []time.Duration{hms(14, 12, 0), hms(14, 17, 0), hms(14, 22, 0)}},
		// OB1 is scheduled in at 13:58, two minutes before it leaves.
		{"at the first stop", nil, 0, hms(14, 0, 30), 30 * time.Second,
			[]int{0, 1, 2, 3, 4}, []time.Duration{hms(13, 58, 30), hms(14, 5, 30), hms(14, 10, 30), hms(14, 15, 30), hms(14, 20, 30)}},
		{"heading to the last stop", nil, ob.StopTimes[4].AlongShape - 100, hms(14, 19, 0), 30 * time.Second,
			[]int{4}, []time.Duration{hms(14, 20, 30)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := arrivals.Predict(c.table, ob, day, ix.Timezone(), c.along, day.Add(c.now), c.delay)

			stops, at, delays := clocks(day, got)
			assert.Equal(t, c.stops, stops)
			assert.Equal(t, c.at, at)
			for _, d := range delays {
				assert.Equal(t, c.delay.Seconds(), d)
			}
		})
	}
}

func TestPredict_PastTheLastStopThereIsNothingAhead(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart

	got := arrivals.Predict(nil, ob, day, ix.Timezone(), ob.StopTimes[4].AlongShape+tracking.StoppedAtDistance+1, day.Add(hms(14, 21, 0)), 0)

	assert.NotNil(t, got)
	assert.Empty(t, got)
}

// Five drives of 6 minutes where the timetable gives 5 make a stretch's
// estimate 45 s over (TestEstimate_MovesFromTheTimetableToTheMeanAsDrivesAddUp),
// and five of 4 minutes make it 45 s under.
func TestPredict_EachStretchAheadAddsItsDifferenceFromTheTimetable(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	table := arrivals.NewTable([]arrivals.SegmentTime{obRow(ob, 1, 14, 360), obRow(ob, 2, 14, 360), obRow(ob, 3, 14, 240)})

	// Standing at OB2 a minute late.
	got := arrivals.Predict(table, ob, day, ix.Timezone(), ob.StopTimes[1].AlongShape, day.Add(hms(14, 6, 0)), time.Minute)

	stops, at, delays := clocks(day, got)
	assert.Equal(t, []int{1, 2, 3, 4}, stops)
	assert.Equal(t, []time.Duration{hms(14, 6, 0), hms(14, 11, 45), hms(14, 17, 30), hms(14, 21, 45)}, at)
	assert.Equal(t, []float64{60, 105, 150, 105}, delays)
}

// The stretch the vehicle is on adds only the part still ahead of it.
func TestPredict_TheStretchItIsOnCountsForWhatIsLeftOfIt(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	table := arrivals.NewTable([]arrivals.SegmentTime{obRow(ob, 1, 14, 360)})
	from, to := reached(ob, 1), reached(ob, 2)

	cases := []struct {
		name  string
		along float64
		delay float64
	}{
		{"where the stretch begins", from, 105},
		{"still at the stop it began at", ob.StopTimes[1].AlongShape + tracking.StoppedAtDistance, 105},
		{"just under way", ob.StopTimes[1].AlongShape + tracking.StoppedAtDistance + 1, 60 + 45*(to-ob.StopTimes[1].AlongShape-tracking.StoppedAtDistance-1)/(to-from)},
		{"a third of the way", from + (to-from)/3, 90},
		{"two thirds of the way", from + 2*(to-from)/3, 75},
		{"at its end", to, 60},
		{"at the stop", ob.StopTimes[2].AlongShape, 60},
		{"pulled up just past the stop", ob.StopTimes[2].AlongShape + tracking.StoppedAtDistance, 60},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := arrivals.Predict(table, ob, day, ix.Timezone(), c.along, day.Add(hms(14, 6, 0)), time.Minute)

			require.NotEmpty(t, got)
			if got[0].Stop == 1 {
				require.Greater(t, len(got), 1)
				assert.Equal(t, 60.0, got[0].Delay.Seconds(), "the stop it is at")
				got = got[1:]
			}
			require.Equal(t, 2, got[0].Stop)
			assert.InDelta(t, c.delay, got[0].Delay.Seconds(), 0.5)
			assert.Equal(t, got[0].Delay, got[1].Delay, "the later stops carry it")
		})
	}
}

// A trip's first stretch runs from where the vehicle has left the first stop,
// 30 m past it, to where it reaches the second, 30 m short of it.
func TestPredict_TheFirstStretchIsMeasuredFromLeavingTheFirstStop(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	table := arrivals.NewTable([]arrivals.SegmentTime{obRow(ob, 0, 14, 360)})
	from, to := ob.StopTimes[0].AlongShape+tracking.StoppedAtDistance, reached(ob, 1)

	got := arrivals.Predict(table, ob, day, ix.Timezone(), from+(to-from)/3, day.Add(hms(14, 2, 0)), time.Minute)

	require.Len(t, got, 4)
	require.Equal(t, 1, got[0].Stop)
	assert.Equal(t, 90.0, got[0].Delay.Seconds(), "two thirds of the 45 s are still ahead")
}

// A stretch is estimated for the hour, and the kind of day, the vehicle is
// expected to start it in: its scheduled start moved by the delay so far.
// OB3 to OB4 starts at 14:10. Its drives at 14 took 6 minutes and at 15 took
// 7, so it is usually a minute over, and with the five 60 s over at 14 and
// 90 s over at 15.
func TestPredict_EstimatesAStretchForWhenItWillBeDriven(t *testing.T) {
	ix, ob := outAndBack(t)
	wednesday := reportingtest.ReportDayStart
	table := arrivals.NewTable([]arrivals.SegmentTime{obRow(ob, 2, 14, 360), obRow(ob, 2, 15, 420)})

	cases := []struct {
		name  string
		day   time.Time
		delay time.Duration
		over  float64
	}{
		{"on time", wednesday, 0, 60},
		{"49 minutes late, still before three", wednesday, 49 * time.Minute, 60},
		{"50 minutes late, at three", wednesday, 50 * time.Minute, 90},
		// Neither hour's drives were on a Saturday: the usual minute over.
		{"on a Saturday", wednesday.AddDate(0, 0, 3), 50 * time.Minute, 60},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			now := c.day.Add(hms(14, 10, 0) + c.delay)

			got := arrivals.Predict(table, ob, c.day, ix.Timezone(), ob.StopTimes[2].AlongShape, now, c.delay)

			require.Len(t, got, 3)
			assert.Equal(t, c.delay.Seconds(), got[0].Delay.Seconds())
			assert.Equal(t, c.delay.Seconds()+c.over, got[1].Delay.Seconds())
			assert.Equal(t, c.day.Add(hms(14, 15, 0)+c.delay).Add(seconds(c.over)), got[1].At)
		})
	}
}

// The delay a stretch is looked up with is the one expected at its start,
// what the stretches before it added included: OB2 to OB3 runs 51 minutes
// over, which puts the start of OB3 to OB4 past three.
func TestPredict_TheDelayExpectedAtAStretchsStartPicksItsHour(t *testing.T) {
	ix, ob := outAndBack(t)
	day := reportingtest.ReportDayStart
	slow := arrivals.SegmentTime{FromStopID: "OB2", ToStopID: "OB3", DayType: arrivals.Weekday, Hour: 14, Runs: 995, Took: 56 * time.Minute, Scheduled: 5 * time.Minute}
	table := arrivals.NewTable([]arrivals.SegmentTime{slow, obRow(ob, 2, 14, 360), obRow(ob, 2, 15, 420)})

	got := arrivals.Predict(table, ob, day, ix.Timezone(), ob.StopTimes[1].AlongShape, day.Add(hms(14, 5, 0)), 0)

	require.Len(t, got, 4)
	assert.InDelta(t, 3060, got[1].Delay.Seconds(), 1)
	assert.InDelta(t, 3150, got[2].Delay.Seconds(), 1)
}

// GTFS Realtime wants the arrival times of a trip's stops to rise, so two
// stops the timetable has in the same minute come out a second apart, and
// the stops after them keep the second.
func TestPredict_ArrivalsAreAtLeastASecondApart(t *testing.T) {
	ix, trip := outAndBack(t)
	day := reportingtest.ReportDayStart
	ob := *trip
	ob.StopTimes = slices.Clone(trip.StopTimes)
	ob.StopTimes[3].Arrival, ob.StopTimes[3].Departure = hms(14, 10, 0), hms(14, 10, 0)
	ob.StopTimes[4].Arrival = hms(14, 10, 0)

	got := arrivals.Predict(nil, &ob, day, ix.Timezone(), ob.StopTimes[1].AlongShape, day.Add(hms(14, 5, 0)), 0)

	_, at, delays := clocks(day, got)
	assert.Equal(t, []time.Duration{hms(14, 5, 0), hms(14, 10, 0), hms(14, 10, 1), hms(14, 10, 2)}, at)
	assert.Equal(t, []float64{0, 0, 1, 2}, delays)
}

// A vehicle holding at OB2 until 14:09 is on time while it waits. The drives
// learned from reached OB3 a minute after reaching OB2, so the stretch's
// estimate would have this one there before now. It is expected now, and the
// stops after it are that much early with it.
func TestPredict_NoStopAheadIsExpectedBeforeNow(t *testing.T) {
	ix, trip := outAndBack(t)
	day := reportingtest.ReportDayStart
	ob := *trip
	ob.StopTimes = slices.Clone(trip.StopTimes)
	ob.StopTimes[1].Departure = hms(14, 9, 0)
	table := arrivals.NewTable([]arrivals.SegmentTime{{FromStopID: "OB2", ToStopID: "OB3", DayType: arrivals.Weekday, Hour: 14, Runs: 995, Took: time.Minute, Scheduled: 5 * time.Minute}})

	got := arrivals.Predict(table, &ob, day, ix.Timezone(), ob.StopTimes[1].AlongShape, day.Add(hms(14, 8, 30)), 0)

	_, at, delays := clocks(day, got)
	assert.Equal(t, []time.Duration{hms(14, 5, 0), hms(14, 8, 30), hms(14, 13, 30), hms(14, 18, 30)}, at)
	assert.Equal(t, []float64{0, -90, -90, -90}, delays)
}

// The fractions of a second a stretch adds are not rounded away stop by stop:
// ten stretches a third of a second over are three seconds over at the end.
func TestPredict_KeepsTheFractionsOfASecond(t *testing.T) {
	ix, trip := outAndBack(t)
	day := reportingtest.ReportDayStart
	ob := *trip
	ob.StopTimes = nil
	var rows []arrivals.SegmentTime
	for i := range 11 {
		st := trip.StopTimes[1]
		st.StopID = string(rune('A' + i))
		st.AlongShape = float64(i) * 200
		st.Arrival, st.Departure = hms(14, i, 0), hms(14, i, 0)
		ob.StopTimes = append(ob.StopTimes, st)
		if i > 0 {
			rows = append(rows, arrivals.SegmentTime{FromStopID: ob.StopTimes[i-1].StopID, ToStopID: st.StopID,
				DayType: arrivals.Weekday, Hour: 14, Runs: 100000, Took: seconds(60 + 1.0/3), Scheduled: time.Minute})
		}
	}

	got := arrivals.Predict(arrivals.NewTable(rows), &ob, day, ix.Timezone(), 0, day.Add(hms(14, 0, 0)), 0)

	require.Len(t, got, 11)
	assert.Equal(t, 3.0, got[10].Delay.Seconds())
	assert.Equal(t, 2.0, got[5].Delay.Seconds())
}

// The GTFS parser leaves the times of a trip's last stops at 0 when
// stop_times.txt gives them none: there is no scheduled arrival to be late on.
func TestPredict_LeavesOutStopsTheTimetableHasNoTimeFor(t *testing.T) {
	ix, trip := outAndBack(t)
	day := reportingtest.ReportDayStart
	ob := *trip
	ob.StopTimes = slices.Clone(trip.StopTimes)
	for _, i := range []int{3, 4} {
		ob.StopTimes[i].Arrival, ob.StopTimes[i].Departure = 0, 0
	}

	got := arrivals.Predict(nil, &ob, day, ix.Timezone(), ob.StopTimes[1].AlongShape, day.Add(hms(14, 5, 0)), 0)

	stops, _, _ := clocks(day, got)
	assert.Equal(t, []int{1, 2}, stops)
}
