package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
)

func mustLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	tz, err := time.LoadLocation(name)
	require.NoError(t, err)
	return tz
}

func runsOf(t *testing.T, file string, tz *time.Location) ([]arrivals.Run, *events) {
	t.Helper()
	ev, err := readEvents(strings.NewReader(file))
	require.NoError(t, err)
	return slices.Collect(ev.runs(tz)), ev
}

// The columns may come in any order with others between them, and the rows
// in any order: a run is a trip on a service day, its stops by stop_sequence,
// and the runs come a day at a time.
func TestReadEvents(t *testing.T) {
	nairobi := mustLocation(t, "Africa/Nairobi")
	// A file saved from a spreadsheet starts with a byte order mark.
	file := "\ufeffstop_id,route,actual,scheduled,stop_sequence,trip_id,service_date\n" +
		"B,7,8:06:30,8:05:00,2,T9,2026-09-03\n" +
		"C,7,,8:10:00,5,T9,2026-09-03\n" +
		"A,7,8:01:00,8:00:00,1,T9,2026-09-03\n" +
		"B,7, 24:07:00 ,24:05:00,2,T9,20260902\n" +
		"A,7,23:59:59,24:00:00,1,T9,20260902\n" +
		"A,7,8:00:00,8:00:00,1,T1,2026-09-03\n"

	runs, ev := runsOf(t, file, nairobi)

	assert.Zero(t, ev.skipped)
	require.Len(t, runs, 3)
	second := time.Date(2026, 9, 2, 0, 0, 0, 0, nairobi)
	third := time.Date(2026, 9, 3, 0, 0, 0, 0, nairobi)

	// The day before comes first, with its clocks past midnight.
	late := runs[0]
	assert.Equal(t, "T9", late.Trip.ID)
	assert.True(t, late.DayStart.Equal(second))
	require.Len(t, late.Trip.StopTimes, 2)
	assert.Equal(t, 24*time.Hour, late.Trip.StopTimes[0].Arrival)
	assert.Equal(t, 24*time.Hour, late.Trip.StopTimes[0].Departure)
	assert.Equal(t, 24*time.Hour+5*time.Minute, late.Trip.StopTimes[1].Arrival)
	assert.True(t, late.Reached[0].Equal(third.Add(-time.Second)))
	assert.True(t, late.Reached[1].Equal(third.Add(7*time.Minute)))

	// Trips of a day come in the order the file first named them.
	run := runs[1]
	assert.Equal(t, "T9", run.Trip.ID)
	assert.True(t, run.DayStart.Equal(third))
	require.Len(t, run.Trip.StopTimes, 3)
	assert.Equal(t, []string{"A", "B", "C"}, []string{run.Trip.StopTimes[0].StopID, run.Trip.StopTimes[1].StopID, run.Trip.StopTimes[2].StopID})
	assert.Equal(t, []int{1, 2, 5}, []int{run.Trip.StopTimes[0].Sequence, run.Trip.StopTimes[1].Sequence, run.Trip.StopTimes[2].Sequence})
	assert.Equal(t, 8*time.Hour+10*time.Minute, run.Trip.StopTimes[2].Arrival)
	assert.True(t, run.Reached[1].Equal(third.Add(8*time.Hour+6*time.Minute+30*time.Second)))
	assert.True(t, run.Reached[2].IsZero(), "a blank actual is a stop whose time is not known")
	assert.False(t, run.Trip.InFrequencies())

	assert.Equal(t, "T1", runs[2].Trip.ID)
	assert.Len(t, runs[2].Reached, 1)
}

// A service day starts twelve hours before its noon, as in the server: 01:00
// on the day the clocks go back an hour.
func TestReadEvents_AServiceDayStartsOnTheAgencysClock(t *testing.T) {
	newYork := mustLocation(t, "America/New_York")

	runs, _ := runsOf(t, "service_date,trip_id,stop_sequence,stop_id,scheduled,actual\n2026-11-01,T,1,A,8:00:00,8:00:00\n", newYork)

	require.Len(t, runs, 1)
	assert.True(t, runs[0].DayStart.Equal(time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)))
	assert.Equal(t, 8, runs[0].Reached[0].In(newYork).Hour())
}

func TestReadEvents_LeavesOutARowThatRepeatsItsRunsStopSequence(t *testing.T) {
	file := "service_date,trip_id,stop_sequence,stop_id,scheduled,actual\n" +
		"2026-09-03,T,1,A,8:00:00,8:00:00\n" +
		"2026-09-03,T,2,B,8:05:00,8:05:00\n" +
		"2026-09-03,T,2,X,8:06:00,8:06:00\n" +
		"2026-09-04,T,2,B,8:05:00,8:05:00\n"

	runs, ev := runsOf(t, file, time.UTC)

	assert.Equal(t, 1, ev.skipped)
	require.Len(t, runs, 2)
	require.Len(t, runs[0].Trip.StopTimes, 2)
	assert.Equal(t, "B", runs[0].Trip.StopTimes[1].StopID, "the first of the two is kept")
}

func TestReadEvents_Refuses(t *testing.T) {
	header := "service_date,trip_id,stop_sequence,stop_id,scheduled,actual\n"
	cases := []struct {
		name string
		file string
		want string
	}{
		{"an empty file", "", "read the header"},
		{"a missing column", "service_date,trip_id,stop_sequence,stop_id,scheduled\n", "no actual column"},
		{"a date that is not one", header + "2026-9-3,T,1,A,8:00:00,8:00:00\n", `line 2: service_date "2026-9-3" is not YYYY-MM-DD or YYYYMMDD`},
		{"no trip", header + "2026-09-03,T,1,A,8:00:00,8:00:00\n2026-09-03,,1,A,8:00:00,8:00:00\n", "line 3: a row needs a trip_id and a stop_id"},
		{"no stop", header + "2026-09-03,T,1,,8:00:00,8:00:00\n", "line 2: a row needs a trip_id and a stop_id"},
		{"a stop_sequence that is not a number", header + "2026-09-03,T,first,A,8:00:00,8:00:00\n", `line 2: stop_sequence "first" is not a whole number`},
		{"no scheduled time", header + "2026-09-03,T,1,A,,8:00:00\n", `line 2: scheduled: "" is not H:MM:SS`},
		{"a clock with no seconds", header + "2026-09-03,T,1,A,8:00,8:00:00\n", `line 2: scheduled: "8:00" is not H:MM:SS`},
		{"sixty minutes", header + "2026-09-03,T,1,A,8:00:00,8:60:00\n", `line 2: actual: "8:60:00" is not H:MM:SS`},
		{"a time of day with a date", header + "2026-09-03,T,1,A,8:00:00,2026-09-03T08:00:00Z\n", "line 2: actual:"},
		{"a negative clock", header + "2026-09-03,T,1,A,-1:00:00,8:00:00\n", `line 2: scheduled: "-1:00:00" is not H:MM:SS`},
		{"a row with too few cells", header + "2026-09-03,T,1\n", "wrong number of fields"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := readEvents(strings.NewReader(c.file))
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}
}

func TestParseClock(t *testing.T) {
	for in, want := range map[string]int32{"0:00:00": 0, "08:05:09": 29109, "8:05:09": 29109, "24:00:00": 86400, "99:59:59": 359999} {
		got, err := parseClock(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "8", "8:00", "8:00:00:00", "a:00:00", "8:0x:00", "8:00:60", "100:00:00"} {
		_, err := parseClock(in)
		assert.Error(t, err, in)
	}
}

func TestReadEventsSeparatesInstancesOfOneTrip(t *testing.T) {
	file := "service_date,trip_id,run_id,stop_sequence,stop_id,scheduled,actual\n" +
		"2026-09-03,T,early,1,A,8:00:00,8:01:00\n" +
		"2026-09-03,T,late,1,A,9:00:00,9:01:00\n" +
		"2026-09-03,T,early,2,B,8:15:00,8:17:00\n" +
		"2026-09-03,T,late,2,B,9:15:00,9:20:00\n" +
		"2026-09-03,T,late,2,B,9:15:00,9:20:00\n"
	runs, ev := runsOf(t, file, time.UTC)
	require.Len(t, runs, 2)
	assert.Equal(t, 1, ev.skipped)
	assert.Equal(t, 8, runs[0].Reached[1].Hour())
	assert.Equal(t, 9, runs[1].Reached[1].Hour())
}
