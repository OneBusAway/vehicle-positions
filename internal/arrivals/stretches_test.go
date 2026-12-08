package arrivals_test

import (
	"slices"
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

var hms = reportingtest.HMS

// stretchesOf is the stretches points, one run's trail, shows of trip.
func stretchesOf(t *testing.T, ix *rider.Index, trip *rider.TripInfo, points []model.LocationPoint) []arrivals.Stretch {
	t.Helper()
	return arrivals.Stretches(trip, points, rider.DefaultThresholds().MaxShapeDistance, ix.Timezone())
}

func driven(trip *rider.TripInfo, dayStart time.Time, legs func(*rider.TripInfo) []reportingtest.ReportLeg) []model.LocationPoint {
	return reportingtest.DriveTrip(trip, dayStart, legs(trip), nil)
}

// T1 is scheduled to leave ST1 at 08:00 and reach ST2 at 08:05 and ST3 at
// 08:10. StopLegs drives each 500 m in 100 s, so the vehicle is 30 m past ST1
// 6 s after leaving it and 30 m short of the next stop 94 s after leaving
// the one before.
func TestStretches(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	day := reportingtest.ReportDayStart

	got := stretchesOf(t, ix, t1, driven(t1, day, reportingtest.StopLegs(hms(7, 58, 0), hms(8, 0, 0), hms(8, 5, 0))))

	assert.Equal(t, []arrivals.Stretch{
		// From leaving ST1 at 08:00:06 to reaching ST2 at 08:01:34.
		{FromStopID: "ST1", ToStopID: "ST2", DayType: arrivals.Weekday, Hour: 8, Took: 88 * time.Second, Scheduled: 5 * time.Minute},
		// From reaching ST2 to reaching ST3 at 08:06:34: the wait at ST2 is in it.
		{FromStopID: "ST2", ToStopID: "ST3", DayType: arrivals.Weekday, Hour: 8, Took: 5 * time.Minute, Scheduled: 5 * time.Minute},
	}, got)
}

func TestStretches_DayAndHourAreTheAgencysClock(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	wednesday := reportingtest.ReportDayStart

	cases := []struct {
		name     string
		trip     string
		dayStart time.Time
		leave    time.Duration
		dayType  arrivals.DayType
		hour     int
	}{
		{"a weekday morning", "T1", wednesday, hms(8, 0, 0), arrivals.Weekday, 8},
		{"a Friday", "T1", wednesday.AddDate(0, 0, 2), hms(8, 0, 0), arrivals.Weekday, 8},
		{"a Saturday", "T1", wednesday.AddDate(0, 0, 3), hms(8, 0, 0), arrivals.Saturday, 8},
		{"a Sunday", "T1", wednesday.AddDate(0, 0, 4), hms(8, 0, 0), arrivals.Sunday, 8},
		{"a Monday", "T1", wednesday.AddDate(0, 0, 5), hms(8, 0, 0), arrivals.Weekday, 8},
		{"the hour it began in, not the one it ended in", "T1", wednesday, hms(8, 59, 0), arrivals.Weekday, 8},
		{"after midnight on Friday's service is Saturday morning", "RM", wednesday.AddDate(0, 0, 2), hms(24, 10, 0), arrivals.Saturday, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			trip := ridertest.MustTrip(t, ix, tc.trip)
			got := stretchesOf(t, ix, trip, driven(trip, tc.dayStart, reportingtest.StopLegs(tc.leave-time.Minute, tc.leave, tc.leave+5*time.Minute)))
			require.Len(t, got, 2)
			assert.Equal(t, tc.dayType, got[0].DayType)
			assert.Equal(t, tc.hour, got[0].Hour)
		})
	}
}

// A stretch is known only when the reports show both its ends.
func TestStretches_LeavesOutWhatTheReportsDoNotShow(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	day := reportingtest.ReportDayStart
	whole := driven(t1, day, reportingtest.StopLegs(hms(7, 58, 0), hms(8, 0, 0), hms(8, 5, 0)))
	pairs := func(stretches []arrivals.Stretch) []string {
		out := make([]string, 0, len(stretches))
		for _, s := range stretches {
			out = append(out, s.FromStopID+">"+s.ToStopID)
		}
		return out
	}

	t.Run("a silence over the stop between them hides both", func(t *testing.T) {
		// Silent from 07:59:20 to 08:03:50: over two minutes either side of
		// reaching ST2 at 08:01:34, and of leaving ST1.
		points := reportingtest.WithoutFixes(whole, day, hms(7, 59, 20), hms(8, 3, 50))
		assert.Empty(t, stretchesOf(t, ix, t1, points))
	})
	t.Run("a silence while it stands at a stop hides neither", func(t *testing.T) {
		points := reportingtest.WithoutFixes(whole, day, hms(8, 2, 0), hms(8, 4, 50))
		assert.Equal(t, []string{"ST1>ST2", "ST2>ST3"}, pairs(stretchesOf(t, ix, t1, points)))
	})
	t.Run("a run that began past the first stop", func(t *testing.T) {
		legs := func(*rider.TripInfo) []reportingtest.ReportLeg {
			return []reportingtest.ReportLeg{{At: hms(8, 0, 0), Along: 250}, {At: hms(8, 0, 50), Along: 500}, {At: hms(8, 5, 0), Along: 500}, {At: hms(8, 6, 40), Along: 1001}}
		}
		assert.Equal(t, []string{"ST2>ST3"}, pairs(stretchesOf(t, ix, t1, driven(t1, day, legs))))
	})
	t.Run("a run that ended before the last stop", func(t *testing.T) {
		legs := func(*rider.TripInfo) []reportingtest.ReportLeg {
			return []reportingtest.ReportLeg{{At: hms(7, 58, 0), Along: 0}, {At: hms(8, 0, 0), Along: 0}, {At: hms(8, 1, 40), Along: 500}, {At: hms(8, 3, 0), Along: 900}}
		}
		assert.Equal(t, []string{"ST1>ST2"}, pairs(stretchesOf(t, ix, t1, driven(t1, day, legs))))
	})
	t.Run("no reports", func(t *testing.T) {
		got := stretchesOf(t, ix, t1, nil)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})
	t.Run("a shape drawn through the stops", func(t *testing.T) {
		drawn := *t1
		drawn.ShapeFromStops = true
		assert.Empty(t, stretchesOf(t, ix, &drawn, whole))
	})
	t.Run("two stops at one place on the shape", func(t *testing.T) {
		// Reached in the same second, so the stretch between them took no time.
		same := *t1
		same.StopTimes = slices.Clone(t1.StopTimes)
		same.StopTimes[2].AlongShape = same.StopTimes[1].AlongShape
		assert.Equal(t, []string{"ST1>ST2"}, pairs(stretchesOf(t, ix, &same, whole)))
	})
	t.Run("a timetable that runs backwards", func(t *testing.T) {
		// ST3 half a minute before ST2: a stretch scheduled to take less
		// than no time, which the five minutes it took are well within
		// three times that plus ten minutes of.
		backwards := *t1
		backwards.StopTimes = slices.Clone(t1.StopTimes)
		backwards.StopTimes[2].Arrival, backwards.StopTimes[2].Departure = hms(8, 4, 30), hms(8, 4, 30)
		assert.Equal(t, []string{"ST1>ST2"}, pairs(stretchesOf(t, ix, &backwards, whole)))
	})
}

// The GTFS parser leaves a stop's blank times at 0 when no timed stop follows
// it, so the stops without a time are a trip's last ones. Neither the stretch
// into the first of them nor the one between two of them is learned: the
// second would otherwise pass for a stretch the timetable gives no time.
func TestStretches_LeavesOutStopsTheTimetableHasNoTimeFor(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	ob := *ridertest.MustTrip(t, ix, "OB")
	ob.StopTimes = slices.Clone(ob.StopTimes)
	for _, i := range []int{3, 4} {
		ob.StopTimes[i].Arrival, ob.StopTimes[i].Departure = 0, 0
	}
	leaves := []time.Duration{hms(14, 0, 0), hms(14, 5, 0), hms(14, 10, 0), hms(14, 15, 0)}

	got := stretchesOf(t, ix, &ob, driven(&ob, reportingtest.ReportDayStart, reportingtest.StopLegs(hms(13, 58, 0), leaves...)))

	require.Len(t, got, 2)
	assert.Equal(t, [2]string{"OB1", "OB2"}, [2]string{got[0].FromStopID, got[0].ToStopID})
	assert.Equal(t, [2]string{"OB2", "OB3"}, [2]string{got[1].FromStopID, got[1].ToStopID})
}

// A stretch is worth learning from up to three times its scheduled time plus
// ten minutes. ST2 to ST3 is scheduled 300 s, so 1500 s is the most; the
// vehicle reaches ST2 at 08:01:34 and ST3 94 s after it leaves ST2.
func TestStretches_LeavesOutAStretchThatTookTooLong(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	day := reportingtest.ReportDayStart
	second := func(leaveST2 time.Duration) (arrivals.Stretch, bool) {
		got := stretchesOf(t, ix, t1, driven(t1, day, reportingtest.StopLegs(hms(7, 58, 0), hms(8, 0, 0), leaveST2)))
		i := slices.IndexFunc(got, func(s arrivals.Stretch) bool { return s.FromStopID == "ST2" })
		if i < 0 {
			return arrivals.Stretch{}, false
		}
		return got[i], true
	}

	longest, ok := second(hms(8, 25, 0))
	require.True(t, ok, "exactly three times the scheduled time plus ten minutes is learned")
	assert.Equal(t, 1500*time.Second, longest.Took)

	_, ok = second(hms(8, 25, 10))
	assert.False(t, ok, "ten seconds more is not")
}

// Two stops in the same scheduled minute are a stretch the timetable gives no
// time: the ten minutes are what let it be learned.
func TestStretches_AStretchTheTimetableGivesNoTime(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := *ridertest.MustTrip(t, ix, "T1")
	t1.StopTimes = slices.Clone(t1.StopTimes)
	t1.StopTimes[1].Arrival, t1.StopTimes[1].Departure = hms(8, 0, 0), hms(8, 0, 0)

	got := stretchesOf(t, ix, &t1, driven(&t1, reportingtest.ReportDayStart, reportingtest.StopLegs(hms(7, 58, 0), hms(8, 0, 0), hms(8, 5, 0))))

	require.Len(t, got, 2)
	assert.Equal(t, 88*time.Second, got[0].Took)
	assert.Zero(t, got[0].Scheduled)
	assert.Equal(t, 10*time.Minute, got[1].Scheduled)
}

// The first stretch starts when the vehicle leaves the first stop, by the
// timetable's departure there; every other starts when it reaches its stop,
// by the arrival. OB is the trip whose first stop has the two apart: it
// arrives at OB1 at 13:58 and leaves at 14:00.
func TestStretches_TheFirstStretchStartsOnLeaving(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	ob := ridertest.MustTrip(t, ix, "OB")
	leaves := []time.Duration{hms(14, 0, 0), hms(14, 5, 0), hms(14, 10, 0), hms(14, 15, 0)}

	got := stretchesOf(t, ix, ob, driven(ob, reportingtest.ReportDayStart, reportingtest.StopLegs(hms(13, 50, 0), leaves...)))

	require.Len(t, got, 4)
	assert.Equal(t, "OB1", got[0].FromStopID)
	assert.Equal(t, 5*time.Minute, got[0].Scheduled, "from the 14:00 departure, not the 13:58 arrival")
	assert.Less(t, got[0].Took, 2*time.Minute, "the ten minutes it stood at OB1 before leaving are not in it")
	assert.Equal(t, 5*time.Minute, got[3].Scheduled, "to OB5's arrival at 14:20, not its departure at 14:21")
}

// A loop passes its first stop again at the end: each pass is its own stretch
// on its own part of the shape.
func TestStretches_ALoop(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t3 := ridertest.MustTrip(t, ix, "T3")
	leaves := []time.Duration{hms(25, 0, 0), hms(25, 10, 0), hms(25, 15, 0)}

	got := stretchesOf(t, ix, t3, driven(t3, reportingtest.ReportDayStart, reportingtest.StopLegs(hms(24, 58, 0), leaves...)))

	require.Len(t, got, 3)
	assert.Equal(t, [2]string{"LP1", "LP2"}, [2]string{got[0].FromStopID, got[0].ToStopID})
	assert.Equal(t, [2]string{"LP3", "LP1"}, [2]string{got[2].FromStopID, got[2].ToStopID})
	assert.Equal(t, 1, got[0].Hour, "25:00 on the service day's clock is 01:00")
	assert.Equal(t, 5*time.Minute, got[2].Took, "from reaching LP3 to reaching LP1 again, not the start")
}

// A trip run by headway has no timetable to be late against, but its stop
// times still say how long each stretch should take.
func TestStretches_ATripRunByHeadway(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	gn := ridertest.MustTrip(t, ix, "GN")
	require.True(t, gn.FrequencyBased)

	got := stretchesOf(t, ix, gn, driven(gn, reportingtest.ReportDayStart, reportingtest.North(hms(7, 20, 0), hms(7, 26, 0))))

	require.Len(t, got, 2)
	assert.Equal(t, 7, got[0].Hour, "the hour it was driven in, not 06:00 where the pattern's stop times start")
	assert.Equal(t, 5*time.Minute, got[0].Scheduled)
	assert.Equal(t, 88*time.Second, got[0].Took)
}
