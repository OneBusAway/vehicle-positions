package rider

import (
	"slices"
	"testing"
	"time"

	gtfs "github.com/OneBusAway/go-gtfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ptr[T any](v T) *T { return &v }

func TestBuildIndex_TripsAndShapes(t *testing.T) {
	ix := fixtureIndex(t)
	st := ix.Stats()
	assert.Equal(t, 4, st.Trips, "T4 has no shape but is kept with one drawn through its stops")
	assert.Equal(t, 2, st.Shapes)
	assert.Equal(t, 1, st.StopShapes)
	assert.Equal(t, "fixture", st.Source)
	assert.Equal(t, fixtureLoadedAt, st.LoadedAt)
	assert.Equal(t, []string{"T1", "T2", "T3", "T4"}, ix.TripIDs())
	_, ok := ix.Trip("T4")
	assert.True(t, ok)
	assert.Equal(t, "America/Los_Angeles", ix.Timezone().String())
}

func TestBuildIndex_StopTimes_WithShapeDist(t *testing.T) {
	ix := fixtureIndex(t)
	trip, ok := ix.Trip("T1")
	require.True(t, ok)
	assert.Equal(t, "R1", trip.RouteID)
	assert.Equal(t, "WEEKDAY", trip.ServiceID)
	require.Len(t, trip.StopTimes, 3)
	assert.Equal(t, "ST2", trip.StopTimes[1].StopID)
	assert.Equal(t, 2, trip.StopTimes[1].Sequence)
	assert.InDelta(t, 500, trip.StopTimes[1].AlongShape, 1)
	assert.Equal(t, 8*time.Hour+5*time.Minute, trip.StopTimes[1].Arrival)
	assert.Equal(t, LatLon{47.6045, -122.3300}, trip.StopTimes[1].Pos)
	assert.InDelta(t, 1001, trip.StopTimes[2].AlongShape, 5)
}

func TestBuildIndex_StopTimes_ProjectedWhenNoShapeDist(t *testing.T) {
	ix := fixtureIndex(t)
	trip, ok := ix.Trip("T3")
	require.True(t, ok)
	require.Len(t, trip.StopTimes, 4)
	assert.InDelta(t, 0, trip.StopTimes[0].AlongShape, 2)
	assert.InDelta(t, trip.Shape.Cumulative[2], trip.StopTimes[1].AlongShape, 5)
	assert.InDelta(t, trip.Shape.Cumulative[3], trip.StopTimes[2].AlongShape, 5)
	assert.InDelta(t, trip.Shape.Length, trip.StopTimes[3].AlongShape, 5, "last LP1 must project to the END of the loop, not the start")
	assert.Equal(t, 25*time.Hour, trip.StopTimes[0].Arrival)
}

// A loop's terminal is often nearer the closing leg than the opening one. The trip
// still starts at the start of its shape, unless the shape itself starts earlier.
func TestStopTimesAlong_PlacesALoopsFirstStopAtItsStart(t *testing.T) {
	metres := func(north, east float64) LatLon { return OffsetMetres(LatLon{}, north, east) }
	loop := NewShapeGeom([]LatLon{metres(0, 0), metres(1000, 0), metres(1000, 1000), metres(0, 1000), metres(0, 0)})
	terminal, north, south := metres(0, 10), metres(1000, 500), metres(0, 500)
	twoLaps := NewShapeGeom(append(slices.Clone(loop.Points), loop.Points[1:]...))

	for name, tc := range map[string]struct {
		shape *ShapeGeom
		stops []LatLon
		want  []float64
	}{
		"terminal on the closing leg":          {loop, []LatLon{terminal, north, south, terminal}, []float64{0, 1500, 3500, 3990}},
		"trip that starts halfway round":       {loop, []LatLon{north, south, terminal}, []float64{1500, 3500, 3990}},
		"trip that starts at the closing pass": {twoLaps, []LatLon{terminal, north, south}, []float64{3990, 5500, 7500}},
	} {
		t.Run(name, func(t *testing.T) {
			var stopTimes []gtfs.ScheduledStopTime
			for i, stop := range tc.stops {
				stopTimes = append(stopTimes, gtfs.ScheduledStopTime{
					Stop:         &gtfs.Stop{Latitude: &stop.Lat, Longitude: &stop.Lon},
					StopSequence: i + 1,
				})
			}
			var got []float64
			for _, st := range stopTimesAlong(stopTimes, tc.shape, 0, true) {
				got = append(got, st.AlongShape)
			}
			assert.InDeltaSlice(t, tc.want, got, 15)
		})
	}
}

func TestBuildIndex_RescalesShapeDistUnits(t *testing.T) {
	// Same fixture but shape_dist_traveled in kilometres (0, 0.5, 1.001).
	ix := fixtureIndexWithShapeDistScale(t, 0.001)
	trip, _ := ix.Trip("T1")
	assert.InDelta(t, 500, trip.StopTimes[1].AlongShape, 2)
}

func TestBuildIndex_ProjectsWhenShapeDistIsAllZero(t *testing.T) {
	// Every stop time carries shape_dist_traveled, but the column never grows:
	// the values say nothing, so the stops must be projected instead of being
	// scaled to zero.
	ix := fixtureIndexEdited(t, "stop_times.txt",
		"trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n"+
			stopTimeRow("T1", "08:00:00", "ST1", 1, "0.000000")+
			stopTimeRow("T1", "08:05:00", "ST2", 2, "0.000000")+
			stopTimeRow("T1", "08:10:00", "ST3", 3, "0.000000"))

	trip, ok := ix.Trip("T1")
	require.True(t, ok)
	require.Len(t, trip.StopTimes, 3)
	assert.InDelta(t, 0, trip.StopTimes[0].AlongShape, 2)
	assert.InDelta(t, 500, trip.StopTimes[1].AlongShape, 5, "projected, not scaled to zero")
	assert.InDelta(t, trip.Shape.Length, trip.StopTimes[2].AlongShape, 5)
}

func TestBuildIndex_SkipsTripsWithoutStopTimes(t *testing.T) {
	// T5 has a perfectly good shape but no stop_times rows: nothing can be
	// interpolated for it, so it is skipped. The shapeless T4 is kept.
	ix := fixtureIndexEdited(t, "trips.txt", "route_id,service_id,trip_id,shape_id\n"+
		"R1,WEEKDAY,T1,S1\n"+
		"R1,SAT,T2,S1\n"+
		"R2,WEEKDAY,T3,S2\n"+
		"R1,WEEKDAY,T4,\n"+
		"R1,WEEKDAY,T5,S1\n")

	_, ok := ix.Trip("T5")
	assert.False(t, ok, "a trip with no stop times is not indexed")
	assert.Equal(t, []string{"T1", "T2", "T3", "T4"}, ix.TripIDs())
	assert.Equal(t, 4, ix.Stats().Trips)
}

func TestBuildIndex_ShapelessTripGetsShapeThroughItsStops(t *testing.T) {
	ix := fixtureIndex(t)
	trip, ok := ix.Trip("T4") // ST1 -> ST3, no shape_id
	require.True(t, ok)
	require.NotNil(t, trip.Shape)
	assert.True(t, trip.ShapeFromStops)
	assert.Equal(t, []LatLon{{47.6000, -122.3300}, {47.6090, -122.3300}}, trip.Shape.Points)
	require.Len(t, trip.StopTimes, 2)
	assert.InDelta(t, 0, trip.StopTimes[0].AlongShape, 1)
	assert.InDelta(t, trip.Shape.Length, trip.StopTimes[1].AlongShape, 1)
}

func TestBuildIndex_StopShapeIgnoresShapeDist(t *testing.T) {
	// shape_dist_traveled is measured along a shapes.txt shape; on a shape
	// drawn through the stops it would misplace them, so stops are projected.
	ix := fixtureIndexEdited(t, "stop_times.txt",
		"trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n"+
			stopTimeRow("T1", "08:00:00", "ST1", 1, "0")+
			stopTimeRow("T1", "08:10:00", "ST3", 2, "1001")+
			stopTimeRow("T4", "10:00:00", "ST1", 1, "0")+
			stopTimeRow("T4", "10:05:00", "ST2", 2, "9")+
			stopTimeRow("T4", "10:10:00", "ST3", 3, "10"))
	trip, ok := ix.Trip("T4")
	require.True(t, ok)
	assert.InDelta(t, 500, trip.StopTimes[1].AlongShape, 5, "projected, not read from shape_dist_traveled")
}

func TestBuildIndex_SkipsShapelessTripWithOneLocatedStop(t *testing.T) {
	// Both of T4's stop times are at ST1: no length, so no shape can be drawn.
	ix := fixtureIndexEdited(t, "stop_times.txt",
		"trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n"+
			stopTimeRow("T1", "08:00:00", "ST1", 1, "")+
			stopTimeRow("T1", "08:10:00", "ST3", 2, "")+
			stopTimeRow("T4", "10:00:00", "ST1", 1, "")+
			stopTimeRow("T4", "10:10:00", "ST1", 2, ""))
	_, ok := ix.Trip("T4")
	assert.False(t, ok)
	assert.Zero(t, ix.Stats().StopShapes)
}

func TestActiveOn(t *testing.T) {
	ix := fixtureIndex(t)
	t1, _ := ix.Trip("T1")                       // WEEKDAY
	t2, _ := ix.Trip("T2")                       // SAT
	assert.True(t, ix.ActiveOn(t1, "20260902"))  // Wednesday
	assert.False(t, ix.ActiveOn(t1, "20260905")) // Saturday
	assert.True(t, ix.ActiveOn(t2, "20260905"))
	assert.False(t, ix.ActiveOn(t1, "20260907")) // Labor Day removed
	assert.True(t, ix.ActiveOn(t2, "20260907"))  // added
	assert.False(t, ix.ActiveOn(t1, "20251231")) // Wednesday before the calendar starts
	assert.True(t, ix.ActiveOn(t1, "20351231"))  // Monday, the calendar's last day
	assert.False(t, ix.ActiveOn(t1, "20360102")) // Wednesday after the calendar ends
	assert.False(t, ix.ActiveOn(t1, "garbage"))
}

// TestActiveOn_MidnightSkippedDST verifies calendar exceptions and weekly
// schedules keep the requested civil date when local 00:00 does not exist
// (America/Santiago springs forward from 00:00 -04 to 01:00 -03 on 2026-09-06).
func TestActiveOn_MidnightSkippedDST(t *testing.T) {
	files := fixtureFiles("America/Santiago", 1)
	for i := range files {
		switch files[i].name {
		case "calendar.txt":
			files[i].body = "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n" +
				"SUN,0,0,0,0,0,0,1,20260101,20261231\n"
		case "calendar_dates.txt":
			files[i].body = "service_id,date,exception_type\n" +
				"ADDED_ONLY,20260906,1\n"
		case "trips.txt":
			files[i].body = "route_id,service_id,trip_id,shape_id,trip_headsign,direction_id\n" +
				"R1,ADDED_ONLY,T1,S1,North,0\n" +
				"R1,SUN,T2,S1,North,0\n"
		case "stop_times.txt":
			files[i].body = "trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n" +
				stopTimeRow("T1", "08:00:00", "ST1", 1, "0") +
				stopTimeRow("T1", "08:10:00", "ST3", 2, "1001") +
				stopTimeRow("T2", "08:00:00", "ST1", 1, "0") +
				stopTimeRow("T2", "08:10:00", "ST3", 2, "1001")
		}
	}
	static, err := parseStatic(zipFixtureFiles(t, files), "santiago")
	require.NoError(t, err)
	ix, err := BuildIndex(static, "santiago", fixtureLoadedAt)
	require.NoError(t, err)

	t1, ok := ix.Trip("T1")
	require.True(t, ok)
	t2, ok := ix.Trip("T2")
	require.True(t, ok)

	assert.True(t, ix.ActiveOn(t1, "20260906"), "added exception on midnight-DST date must be active")
	assert.False(t, ix.ActiveOn(t1, "20260905"))
	assert.True(t, ix.ActiveOn(t2, "20260906"), "Sunday weekday bit must match 2026-09-06 even when midnight is skipped")
	assert.False(t, ix.ActiveOn(t2, "20260905"))

	begins, err := ix.ServiceDateBegins("20260906")
	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 9, 6, 3, 0, 0, 0, ix.Timezone()), begins)
}

func TestServiceDate_ThreeAMBoundary(t *testing.T) {
	ix := fixtureIndex(t)
	la := ix.Timezone()
	assert.Equal(t, "20260901", ix.ServiceDate(time.Date(2026, 9, 2, 2, 59, 0, 0, la)))
	assert.Equal(t, "20260902", ix.ServiceDate(time.Date(2026, 9, 2, 3, 0, 0, 0, la)))
	// A UTC instant is converted to agency local time first: 09:30Z = 02:30 PDT.
	assert.Equal(t, "20260901", ix.ServiceDate(time.Date(2026, 9, 2, 9, 30, 0, 0, time.UTC)))
}

// TestServiceDateFor_PicksTheNearestRun: a trip on a daily calendar runs on
// both the calendar day and the day before, so neither the 03:00 cutoff nor
// the calendar day alone names the run in progress. A trip that ran the day
// before but not today keeps the day before only while a late vehicle could
// still be on that run; otherwise the date is one the caller refuses. A run
// early the next day counts from 90 minutes before it leaves.
func TestServiceDateFor_PicksTheNearestRun(t *testing.T) {
	ix := fixtureIndexEditedFiles(t, map[string]string{
		"calendar.txt": "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n" +
			"WEEKDAY,1,1,1,1,1,0,0,20260101,20261231\n" +
			"SAT,0,0,0,0,0,1,0,20260101,20261231\n" +
			"DAILY,1,1,1,1,1,1,1,20260101,20261231\n",
		"trips.txt": "route_id,service_id,trip_id,shape_id,trip_headsign,direction_id\n" +
			"R1,WEEKDAY,T1,S1,North,0\n" +
			"R2,WEEKDAY,T3,S2,Loop,1\n" +
			"R1,WEEKDAY,EARLY_WEEKDAY,S1,North,0\n" +
			"R1,DAILY,EARLY_DAILY,S1,North,0\n" +
			"R1,DAILY,LATE_DAILY,S1,North,0\n",
		"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n" +
			stopTimeRow("T1", "08:00:00", "ST1", 1, "0") +
			stopTimeRow("T1", "08:10:00", "ST3", 3, "1001") +
			stopTimeRow("T3", "25:00:00", "LP1", 1, "") +
			stopTimeRow("T3", "25:20:00", "LP1", 4, "") +
			stopTimeRow("EARLY_WEEKDAY", "00:30:00", "ST1", 1, "0") +
			stopTimeRow("EARLY_WEEKDAY", "00:40:00", "ST3", 3, "1001") +
			stopTimeRow("EARLY_DAILY", "00:30:00", "ST1", 1, "0") +
			stopTimeRow("EARLY_DAILY", "00:40:00", "ST3", 3, "1001") +
			stopTimeRow("LATE_DAILY", "27:30:00", "ST1", 1, "0") +
			stopTimeRow("LATE_DAILY", "27:40:00", "ST3", 3, "1001"),
	})
	la := ix.Timezone()
	cases := []struct {
		name, trip string
		now        time.Time
		want       string
		runs       bool
	}{
		{"00:30 daily run on its own day, before the cutoff", "EARLY_DAILY", time.Date(2026, 9, 2, 0, 32, 0, 0, la), "20260902", true},
		{"27:30 daily run of the day before, after the cutoff", "LATE_DAILY", time.Date(2026, 9, 2, 3, 32, 0, 0, la), "20260901", true},
		{"25:00 run of the day before", "T3", time.Date(2026, 9, 2, 1, 5, 0, 0, la), "20260901", true},
		{"00:30 weekday run on Monday, Sunday has none", "EARLY_WEEKDAY", time.Date(2026, 9, 14, 0, 32, 0, 0, la), "20260914", true},
		{"00:30 daily run, started before midnight", "EARLY_DAILY", time.Date(2026, 9, 1, 23, 50, 0, 0, la), "20260902", true},
		{"00:30 daily run, 90 minutes before it leaves", "EARLY_DAILY", time.Date(2026, 9, 1, 23, 0, 0, 0, la), "20260902", true},
		{"00:30 daily run, earlier than that", "EARLY_DAILY", time.Date(2026, 9, 1, 22, 59, 59, 0, la), "20260901", true},
		{"00:30 weekday run, started on Sunday night", "EARLY_WEEKDAY", time.Date(2026, 9, 13, 23, 50, 0, 0, la), "20260914", true},
		{"00:30 weekday run on Friday night, Saturday has none", "EARLY_WEEKDAY", time.Date(2026, 9, 11, 23, 50, 0, 0, la), "20260911", true},
		{"25:00 run of today, before midnight", "T3", time.Date(2026, 9, 2, 23, 50, 0, 0, la), "20260902", true},
		{"27:30 daily run of today, before midnight", "LATE_DAILY", time.Date(2026, 9, 2, 23, 50, 0, 0, la), "20260902", true},
		{"daytime run later today, before the cutoff", "T1", time.Date(2026, 9, 2, 1, 0, 0, 0, la), "20260902", true},
		{"no run on either day gives the calendar day", "T1", time.Date(2026, 9, 6, 10, 0, 0, 0, la), "20260906", false},
		{"Friday's 08:00 run, Saturday mid-morning", "T1", time.Date(2026, 9, 12, 10, 0, 0, 0, la), "20260912", false},
		{"Friday's 08:00 run, Saturday before the cutoff", "T1", time.Date(2026, 9, 12, 2, 0, 0, 0, la), "20260912", false},
		{"Friday's 25:00 run, running late at the end of the grace", "T3", time.Date(2026, 9, 12, 2, 50, 0, 0, la), "20260911", true},
		{"Friday's 25:00 run, past the grace", "T3", time.Date(2026, 9, 12, 2, 51, 0, 0, la), "20260912", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			trip, ok := ix.Trip(tc.trip)
			require.True(t, ok)
			got := ix.ServiceDateFor(trip, tc.now)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.runs, ix.ActiveOn(trip, got), "whether the caller accepts the date")
		})
	}

	// How early a run may be started does not follow how late one may be.
	trip, ok := ix.Trip("EARLY_DAILY")
	require.True(t, ok)
	assert.Equal(t, "20260902", ix.WithLateGrace(0).ServiceDateFor(trip, time.Date(2026, 9, 1, 23, 50, 0, 0, la)))
	assert.Equal(t, "20260901", ix.WithLateGrace(24*time.Hour).ServiceDateFor(trip, time.Date(2026, 9, 1, 22, 50, 0, 0, la)))

	// In frequencies.txt the trip's stop times are only a pattern, often written
	// from midnight: with a window to 22:00, a late run is still today's.
	trip.frequencies = []gtfs.Frequency{{StartTime: 6 * time.Hour, EndTime: 22 * time.Hour, Headway: 10 * time.Minute, ExactTimes: gtfs.ScheduleBased}}
	assert.Equal(t, "20260901", ix.ServiceDateFor(trip, time.Date(2026, 9, 1, 23, 50, 0, 0, la)))
}

func TestServiceDateFor_SpringForwardAnchorAlreadyPassed(t *testing.T) {
	ix := fixtureIndexEditedFiles(t, map[string]string{
		"calendar.txt": "service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n" +
			"SUN,0,0,0,0,0,0,1,20260101,20261231\n",
		"calendar_dates.txt": "service_id,date,exception_type\n",
		"trips.txt": "route_id,service_id,trip_id,shape_id,trip_headsign,direction_id\n" +
			"R1,SUN,T_SUN,S1,North,0\n" +
			"R1,SUN,T_SUN_LATER,S1,North,0\n",
		"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n" +
			stopTimeRow("T_SUN", "00:20:00", "ST1", 1, "0") +
			stopTimeRow("T_SUN", "00:40:00", "ST3", 2, "1001") +
			stopTimeRow("T_SUN_LATER", "01:45:00", "ST1", 1, "0") +
			stopTimeRow("T_SUN_LATER", "01:55:00", "ST3", 2, "1001"),
	})
	la := ix.Timezone()
	trip, ok := ix.Trip("T_SUN")
	require.True(t, ok)

	// On 2026-03-07 at 23:30 PST, Sunday 2026-03-08's ServiceDayStart (23:00 PST)
	// has already begun because clocks spring forward at 02:00.
	assert.Equal(t, "20260308", ix.ServiceDateFor(trip, time.Date(2026, 3, 7, 23, 30, 0, 0, la)))
	// Before 23:00 PST it has not, and the run, which leaves at 23:20 PST, only
	// counts from 90 minutes before that.
	assert.Equal(t, "20260308", ix.ServiceDateFor(trip, time.Date(2026, 3, 7, 21, 50, 0, 0, la)))
	assert.Equal(t, "20260307", ix.ServiceDateFor(trip, time.Date(2026, 3, 7, 21, 49, 0, 0, la)))

	// Once it has begun, a run further off than that counts too: this one leaves
	// 100 minutes later.
	later, ok := ix.Trip("T_SUN_LATER")
	require.True(t, ok)
	assert.Equal(t, "20260308", ix.ServiceDateFor(later, time.Date(2026, 3, 7, 23, 5, 0, 0, la)))
}

// TestWithLateGrace: the day before's run counts for as long after its last
// arrival as the index is told a run may be late, and the index it was made
// from keeps its own. T3 runs on weekdays from 25:00 to 25:20, so on Saturday
// morning only Friday's run can be the one a vehicle is on.
func TestWithLateGrace(t *testing.T) {
	base := fixtureIndex(t)
	la := base.Timezone()
	saturday := func(h, m int) time.Time { return time.Date(2026, 9, 12, h, m, 0, 0, la) }
	const friday, noRun = "20260911", "20260912"

	cases := []struct {
		name string
		late time.Duration
		now  time.Time
		want string
	}{
		{"three hours, 2 h 40 min late at 04:00", 3 * time.Hour, saturday(4, 0), friday},
		{"three hours, at the end of the grace", 3 * time.Hour, saturday(4, 20), friday},
		{"three hours, past the grace", 3 * time.Hour, saturday(4, 21), noRun},
		{"thirty minutes, at the end of the grace", 30 * time.Minute, saturday(1, 50), friday},
		{"thirty minutes, past the grace", 30 * time.Minute, saturday(1, 51), noRun},
		{"none, at the last arrival", 0, saturday(1, 20), friday},
		{"none, a minute after the last arrival", 0, saturday(1, 21), noRun},
		{"a negative one is none, while the run is on", -time.Hour, saturday(1, 10), friday},
		{"a negative one is none, at the last arrival", -time.Hour, saturday(1, 20), friday},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix := base.WithLateGrace(tc.late)
			trip, ok := ix.Trip("T3")
			require.True(t, ok)
			assert.Equal(t, tc.want, ix.ServiceDateFor(trip, tc.now))
		})
	}

	t3, ok := base.Trip("T3")
	require.True(t, ok)
	assert.Equal(t, friday, base.ServiceDateFor(t3, saturday(2, 50)), "the index a copy was made from keeps the default 90 minutes")
	assert.Equal(t, noRun, base.ServiceDateFor(t3, saturday(2, 51)))
	assert.Equal(t, base.Stats(), base.WithLateGrace(3*time.Hour).Stats(), "the copy is of the same schedule")
}

func TestServiceDayStart(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	require.NoError(t, err)
	start, err := ServiceDayStart("20260902", la)
	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 9, 2, 0, 0, 0, 0, la), start)

	santiago, err := time.LoadLocation("America/Santiago")
	require.NoError(t, err)
	santiagoStart, err := ServiceDayStart("20260906", santiago)
	require.NoError(t, err)
	want := time.Date(2026, 9, 5, 23, 0, 0, 0, santiago)
	assert.Equal(t, want, santiagoStart)
	_, offset := santiagoStart.Zone()
	assert.Equal(t, -4*3600, offset)
	assert.Equal(t, time.Date(2026, 9, 6, 12, 0, 0, 0, santiago), santiagoStart.Add(12*time.Hour))

	_, err = ServiceDayStart("2026-09-02", la)
	assert.Error(t, err)
}

// TestServiceDateBegins: ServiceDate names the date from the instant it
// begins, and the day before up to it, on DST days too.
func TestServiceDateBegins(t *testing.T) {
	ix := fixtureIndex(t)
	for _, tc := range []struct{ date, dayBefore string }{
		{"20260902", "20260901"},
		{"20260308", "20260307"}, // clocks go forward at 02:00
		{"20261101", "20261031"}, // and back
	} {
		begins, err := ix.ServiceDateBegins(tc.date)
		require.NoError(t, err)
		assert.Equal(t, tc.date, ix.ServiceDate(begins), tc.date)
		assert.Equal(t, tc.dayBefore, ix.ServiceDate(begins.Add(-time.Nanosecond)), tc.date)
	}
	begins, err := ix.ServiceDateBegins("20260902")
	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 9, 2, 3, 0, 0, 0, ix.Timezone()), begins)
	_, err = ix.ServiceDateBegins("2026-09-02")
	assert.Error(t, err)
}

func TestScheduledOffsetAt(t *testing.T) {
	ix := fixtureIndex(t)
	trip, _ := ix.Trip("T1") // ST1 08:00 @0, ST2 08:05 @500, ST3 08:10 @1001
	assert.Equal(t, 8*time.Hour, ScheduledOffsetAt(trip, -10))
	assert.InDelta(t, float64(8*time.Hour+150*time.Second), float64(ScheduledOffsetAt(trip, 250)), float64(3*time.Second))
	assert.Equal(t, 8*time.Hour+10*time.Minute, ScheduledOffsetAt(trip, 5000))
}

func TestBuildIndex_ErrorsWithoutTimezone(t *testing.T) {
	_, err := BuildIndex(fixtureStatic(t, "Not/AZone"), "x", time.Now())
	assert.Error(t, err)
}

// TestBuildIndex_TimezoneTrimmed: a feed that pads its columns with spaces
// still loads.
func TestBuildIndex_TimezoneTrimmed(t *testing.T) {
	ix, err := BuildIndex(fixtureStatic(t, " America/Los_Angeles  "), "x", time.Now())
	require.NoError(t, err)
	assert.Equal(t, "America/Los_Angeles", ix.Timezone().String())
}

// TestBuildIndex_ErrorsOnBlankTimezone: a timezone of only spaces is refused,
// not loaded as UTC.
func TestBuildIndex_ErrorsOnBlankTimezone(t *testing.T) {
	_, err := BuildIndex(fixtureStatic(t, "   "), "x", time.Now())
	assert.Error(t, err)
}

// shapeDistScale recovers the unit of shape_dist_traveled from its last value.
// The case that matters is a feed already in metres whose last stop falls short
// of the end of the shape: GTFS permits that, and reading the shortfall as a
// unit conversion would move every scheduled stop.
func TestShapeDistScale_RecoversUnit(t *testing.T) {
	stopsEndingAt := func(last float64) []gtfs.ScheduledStopTime {
		return []gtfs.ScheduledStopTime{
			{ShapeDistanceTraveled: ptr(0.0)},
			{ShapeDistanceTraveled: ptr(last / 2)},
			{ShapeDistanceTraveled: ptr(last)},
		}
	}
	const shape = 10000.0 // metres

	for _, tc := range []struct {
		name  string
		last  float64
		scale float64
		ok    bool
	}{
		{"metres to the end of the shape", 9800, 1, true},
		{"metres, last stop halfway along", 5000, 1, true},
		{"metres, last stop at a twentieth", 500, 1, true},
		{"kilometres", 9.8, 1000, true},
		{"feet", 9800 / 0.3048, 0.3048, true},
		{"miles", 9800 / 1609.344, 1609.344, true},
		{"past the end of the shape in every unit", 40000, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scale, ok := shapeDistScale(stopsEndingAt(tc.last), shape, 0)
			assert.Equal(t, tc.ok, ok)
			if tc.ok {
				assert.InDelta(t, tc.scale, scale, 1e-9)
			}
		})
	}
}

// TestShapeDistScale_ShapeEndSettlesUnit: a short-turn trip ends partway along
// a shared shape, so its last stop alone fits a larger unit too. The shape's
// own last shape_dist_traveled is the end of the shape and fits only the true
// one.
func TestShapeDistScale_ShapeEndSettlesUnit(t *testing.T) {
	const shape = 10000.0 // metres
	stopsEndingAt := func(last float64) []gtfs.ScheduledStopTime {
		return []gtfs.ScheduledStopTime{{ShapeDistanceTraveled: ptr(0.0)}, {ShapeDistanceTraveled: ptr(last)}}
	}
	for _, tc := range []struct {
		name           string
		last, shapeEnd float64
		scale          float64
	}{
		{"kilometres, last stop halfway along", 5, 10, 1000},
		{"feet, last stop at a fifth", 2000 / 0.3048, shape / 0.3048, 0.3048},
		{"metres, last stop at a twentieth", 500, shape, 1},
		{"a shape end no unit fits falls back to the last stop", 9.8, 3, 1000},
		{"stops running past the shape end fall back to the last stop", 9800, 10, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scale, ok := shapeDistScale(stopsEndingAt(tc.last), shape, tc.shapeEnd)
			require.True(t, ok)
			assert.InDelta(t, tc.scale, scale, 1e-9)
		})
	}
}

// TestBuildIndex_ShortTurnTripInKilometres: a trip that turns back halfway
// along a shape published in kilometres has its stops placed in metres, not
// read as miles.
func TestBuildIndex_ShortTurnTripInKilometres(t *testing.T) {
	ix := fixtureIndexEditedFiles(t, map[string]string{
		"shapes.txt": "shape_id,shape_pt_lat,shape_pt_lon,shape_pt_sequence,shape_dist_traveled\n" +
			shapeRows("S1", straightShape().Points, []string{"0", "0.5", "1.001"}) +
			shapeRows("S2", loopShape().Points, nil),
		"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n" +
			stopTimeRow("T1", "08:00:00", "ST1", 1, "0") +
			stopTimeRow("T1", "08:05:00", "ST2", 2, "0.25") +
			stopTimeRow("T1", "08:10:00", "ST3", 3, "0.5") +
			stopTimeRow("T3", "25:00:00", "LP1", 1, "") +
			stopTimeRow("T3", "25:20:00", "LP1", 4, ""),
		"trips.txt": "route_id,service_id,trip_id,shape_id,trip_headsign,direction_id\n" +
			"R1,WEEKDAY,T1,S1,North,0\n" +
			"R2,WEEKDAY,T3,S2,Loop,1\n",
	})
	trip, ok := ix.Trip("T1")
	require.True(t, ok)
	require.Len(t, trip.StopTimes, 3)
	assert.InDelta(t, 250, trip.StopTimes[1].AlongShape, 2)
	assert.InDelta(t, 500, trip.StopTimes[2].AlongShape, 2)
}

func TestShapeDistScale_RequiresEveryStopTime(t *testing.T) {
	stops := []gtfs.ScheduledStopTime{{ShapeDistanceTraveled: ptr(0.0)}, {}}
	_, ok := shapeDistScale(stops, 1000, 0)
	assert.False(t, ok, "a missing value makes the whole column unusable")

	_, ok = shapeDistScale([]gtfs.ScheduledStopTime{{ShapeDistanceTraveled: ptr(0.0)}}, 1000, 0)
	assert.False(t, ok, "all-zero values say nothing about the unit")
}

func TestBuildIndex_Routes(t *testing.T) {
	ix := fixtureIndex(t)
	routes := ix.Routes()
	require.Len(t, routes, 2)
	assert.Equal(t, "R2", routes[0].ID, "route_sort_order 1 lists before 2")
	assert.Equal(t, RouteInfo{ID: "R1", ShortName: "1", LongName: "Straight", Color: "0077C0", TextColor: "FFFFFF", Type: 3, SortOrder: ptr(int32(2))}, routes[1])
	assert.Equal(t, 2, ix.Stats().Routes)

	r, ok := ix.Route("R2")
	require.True(t, ok)
	assert.Equal(t, "Loop", r.LongName)
	assert.Equal(t, ptr(int32(1)), r.SortOrder, "R2's route_sort_order is 1, not absent")
	_, ok = ix.Route("R9")
	assert.False(t, ok)
}

func TestRoutes_NaturalOrderWithoutSortOrder(t *testing.T) {
	ix := fixtureIndexEdited(t, "routes.txt", "route_id,agency_id,route_short_name,route_long_name,route_type\n"+
		"R1,A,10,Ten,3\n"+
		"R2,A,7,Seven,3\n")
	var ids []string
	for _, r := range ix.Routes() {
		ids = append(ids, r.ID)
	}
	assert.Equal(t, []string{"R2", "R1"}, ids, "7 sorts before 10")
}

func TestRoutes_ExcludesRoutesWithoutIndexedTrips(t *testing.T) {
	ix := fixtureIndexEdited(t, "routes.txt", "route_id,agency_id,route_short_name,route_long_name,route_type\n"+
		"R1,A,1,Straight,3\n"+
		"R2,A,2,Loop,3\n"+
		"R3,A,3,Ghost,3\n")
	assert.Len(t, ix.Routes(), 2)
	_, ok := ix.Route("R3")
	assert.False(t, ok)
}

func TestBuildIndex_HeadsignDirectionAndStopNames(t *testing.T) {
	ix := fixtureIndex(t)
	t1, _ := ix.Trip("T1")
	assert.Equal(t, "North", t1.Headsign)
	assert.Equal(t, 0, t1.DirectionID)
	assert.Equal(t, "Stop ST2", t1.StopTimes[1].StopName)
	t2, _ := ix.Trip("T2")
	assert.Equal(t, -1, t2.DirectionID, "absent direction_id")
	t3, _ := ix.Trip("T3")
	assert.Equal(t, 1, t3.DirectionID)
}

func TestBuildIndex_ShortNameAndBlockID(t *testing.T) {
	ix := fixtureIndexEdited(t, "trips.txt", "route_id,service_id,trip_id,trip_short_name,shape_id,trip_headsign,direction_id,block_id\n"+
		"R1,WEEKDAY,T1,1503,S1,North,0,599-20\n"+
		"R1,SAT,T2,,S1,North,,\n"+
		"R2,WEEKDAY,T3,,S2,Loop,1,B-7\n"+
		"R1,WEEKDAY,T4,,,North,0,\n")
	tests := []struct{ id, shortName, blockID string }{
		{"T1", "1503", "599-20"},
		{"T2", "", ""},
		{"T3", "", "B-7"},
		{"T4", "", ""},
	}
	for _, tc := range tests {
		trip, ok := ix.Trip(tc.id)
		require.True(t, ok, tc.id)
		assert.Equal(t, tc.shortName, trip.ShortName, tc.id)
		assert.Equal(t, tc.blockID, trip.BlockID, tc.id)
	}
}

func TestBuildIndex_LogLeavesOutTheURL(t *testing.T) {
	logs := captureLogs(t)
	static := fixtureStatic(t, fixtureTimezone)
	static.Trips[0].StopTimes = nil
	_, err := BuildIndex(static, withCredentials("https://gtfs.example/feed.zip"), fixtureLoadedAt)
	require.NoError(t, err)

	assert.Contains(t, logs.String(), "skipped unusable GTFS trips")
	assert.Contains(t, logs.String(), "source=https://gtfs.example/feed.zip ")
	assert.NotContains(t, logs.String(), "secret")
}

func TestBuildIndex_FrequencyBased(t *testing.T) {
	files := append(fixtureFiles(fixtureTimezone, 1), fixtureFile{"frequencies.txt",
		"trip_id,start_time,end_time,headway_secs,exact_times\n" +
			"T1,06:00:00,22:00:00,600,0\n" +
			"T2,06:00:00,22:00:00,600,1\n" +
			"T3,06:00:00,09:00:00,900,\n"})
	static, err := parseStatic(zipFixtureFiles(t, files), "fixture")
	require.NoError(t, err)
	ix, err := BuildIndex(static, "fixture", fixtureLoadedAt)
	require.NoError(t, err)

	tests := []struct {
		id   string
		want bool
	}{
		{"T1", true},  // exact_times=0
		{"T2", false}, // exact_times=1 spells out a timetable
		{"T3", true},  // a blank exact_times means 0
		{"T4", false}, // not in frequencies.txt
	}
	for _, tc := range tests {
		trip, ok := ix.Trip(tc.id)
		require.True(t, ok, tc.id)
		assert.Equal(t, tc.want, trip.FrequencyBased, tc.id)
	}
}

func TestBuildIndex_ShortNameAndBlockIDEmptyWithoutTheColumns(t *testing.T) {
	ix := fixtureIndex(t) // trips.txt has neither trip_short_name nor block_id
	require.Len(t, ix.TripIDs(), 4)
	for _, id := range ix.TripIDs() {
		trip, _ := ix.Trip(id)
		assert.Equal(t, "", trip.ShortName, id)
		assert.Equal(t, "", trip.BlockID, id)
	}
}

func TestTripsOnRoute(t *testing.T) {
	ix := fixtureIndex(t)
	weekday := ix.TripsOnRoute("R1", "20260902") // Wednesday
	require.Len(t, weekday, 2)
	assert.Equal(t, "T1", weekday[0].ID)
	assert.Equal(t, "T4", weekday[1].ID, "the shapeless T4 is offered too")
	sat := ix.TripsOnRoute("R1", "20260905")
	require.Len(t, sat, 1)
	assert.Equal(t, "T2", sat[0].ID)
	assert.Empty(t, ix.TripsOnRoute("R9", "20260902"))
	assert.Empty(t, ix.TripsOnRoute("R1", "garbage"))
}

func TestTripsOnRoute_SortedByFirstDeparture(t *testing.T) {
	// T2 moved to weekday service and scheduled before T1, with an id that
	// sorts after it: departure order must win over id order.
	ix := fixtureIndexEditedFiles(t, map[string]string{
		"trips.txt": "route_id,service_id,trip_id,shape_id,trip_headsign,direction_id\n" +
			"R1,WEEKDAY,T1,S1,North,0\n" +
			"R1,WEEKDAY,T2,S1,North,\n" +
			"R2,WEEKDAY,T3,S2,Loop,1\n",
		"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n" +
			stopTimeRow("T1", "08:00:00", "ST1", 1, "0") +
			stopTimeRow("T1", "08:10:00", "ST3", 3, "1001") +
			stopTimeRow("T2", "07:00:00", "ST1", 1, "0") +
			stopTimeRow("T2", "07:10:00", "ST3", 3, "1001") +
			stopTimeRow("T3", "25:00:00", "LP1", 1, "") +
			stopTimeRow("T3", "25:20:00", "LP1", 4, ""),
	})
	trips := ix.TripsOnRoute("R1", "20260902")
	require.Len(t, trips, 2)
	assert.Equal(t, "T2", trips[0].ID)
	assert.Equal(t, "T1", trips[1].ID)
	// TripsOnRoute hands out a fresh slice: mutating it must not touch the index.
	trips[0] = nil
	assert.Equal(t, "T2", ix.TripsOnRoute("R1", "20260902")[0].ID)
}

func TestBuildIndex_Stops(t *testing.T) {
	ix := fixtureIndex(t)
	stops := ix.Stops()
	var ids []string
	for _, s := range stops {
		ids = append(ids, s.ID)
	}
	assert.Equal(t, []string{"LP1", "LP2", "LP3", "ST1", "ST2", "ST3"}, ids, "by name")

	st2, ok := ix.Stop("ST2")
	require.True(t, ok)
	assert.Equal(t, StopInfo{ID: "ST2", Name: "Stop ST2", Pos: LatLon{Lat: 47.6045, Lon: -122.33}, Routes: []string{"R1"}}, st2)
	lp1, ok := ix.Stop("LP1")
	require.True(t, ok)
	assert.Equal(t, []string{"R2"}, lp1.Routes, "the loop calls here twice, and is one route")
	_, ok = ix.Stop("ST9")
	assert.False(t, ok)

	// What a caller is handed is its own.
	st2.Routes[0], stops[0].Routes[0] = "changed", "changed"
	again, _ := ix.Stop("ST2")
	assert.Equal(t, []string{"R1"}, again.Routes)
	assert.Equal(t, []string{"R2"}, ix.Stops()[0].Routes)
}

func TestBuildIndex_StopsNameTheirRoutesInDisplayOrder(t *testing.T) {
	// The loop now calls at ST1 too. R2 lists before R1 (route_sort_order).
	ix := fixtureIndexEdited(t, "stop_times.txt", "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n"+
		"T1,08:00:00,08:00:00,ST1,1\nT1,08:05:00,08:05:00,ST2,2\nT1,08:10:00,08:10:00,ST3,3\n"+
		"T3,25:00:00,25:00:00,ST1,1\nT3,25:10:00,25:10:00,LP2,2\nT3,25:15:00,25:15:00,LP3,3\n")
	st1, ok := ix.Stop("ST1")
	require.True(t, ok)
	assert.Equal(t, []string{"R2", "R1"}, st1.Routes)
	_, ok = ix.Stop("LP1")
	assert.False(t, ok, "no trip calls at it now")
}

// TestBuildIndex_StopCodes: a stop keeps the code riders see on its sign, as
// TestBuildIndex_AgencyNameTrimmed: the agency's name is kept without the
// spaces a feed leaves around it.
func TestBuildIndex_AgencyNameTrimmed(t *testing.T) {
	ix := fixtureIndexEdited(t, "agency.txt", "agency_id,agency_name,agency_url,agency_timezone\n"+
		"A, Metro Transit ,http://example.com,America/Los_Angeles\n")
	assert.Equal(t, "Metro Transit", ix.AgencyName())
}

// the feed writes it, and a stop the feed gives none has none.
func TestBuildIndex_StopCodes(t *testing.T) {
	ix := fixtureIndexEdited(t, "stops.txt", "stop_id,stop_code,stop_name,stop_lat,stop_lon\n"+
		"ST1, 1201 ,Stop ST1,47.600000,-122.330000\nST2,,Stop ST2,47.604500,-122.330000\nST3,1203,Stop ST3,47.609000,-122.330000\n"+
		"LP1,,Stop LP1,47.600000,-122.330000\nLP2,,Stop LP2,47.604500,-122.323400\nLP3,,Stop LP3,47.600000,-122.323400\n")
	codes := map[string]string{}
	for _, stop := range ix.Stops() {
		codes[stop.ID] = stop.Code
	}
	assert.Equal(t, map[string]string{"ST1": "1201", "ST2": "", "ST3": "1203", "LP1": "", "LP2": "", "LP3": ""}, codes)
	st3, ok := ix.Stop("ST3")
	require.True(t, ok)
	assert.Equal(t, "1203", st3.Code)

	for _, stop := range fixtureIndex(t).Stops() {
		assert.Empty(t, stop.Code, "the fixture's stops.txt has no stop_code")
	}
}

// TestIndex_RouteTrips: every trip of a route, whatever day it runs, by its
// first departure; none for a route the schedule lacks.
func TestIndex_RouteTrips(t *testing.T) {
	ix := fixtureIndex(t)
	ids := func(trips []*TripInfo) []string {
		out := make([]string, len(trips))
		for i, trip := range trips {
			out[i] = trip.ID
		}
		return out
	}
	assert.Equal(t, []string{"T1", "T2", "T4"}, ids(ix.RouteTrips("R1")), "the weekday and Saturday trips alike")
	assert.Equal(t, []string{"T3"}, ids(ix.RouteTrips("R2")))
	assert.Empty(t, ix.RouteTrips("no-such-route"))

	trips := ix.RouteTrips("R1")
	trips[0] = nil
	assert.Equal(t, "T1", ix.RouteTrips("R1")[0].ID, "the list is the caller's to change")
}

func TestBuildIndex_AgenciesAndLanguage(t *testing.T) {
	ix := fixtureIndex(t)
	assert.Equal(t, []string{"A"}, ix.AgencyIDs())
	assert.Empty(t, ix.Language(), "the fixture gives no agency_lang")
	assert.Equal(t, "Test", ix.AgencyName())

	ix = fixtureIndexEdited(t, "agency.txt", "agency_id,agency_name,agency_url,agency_timezone,agency_lang\n"+
		"A,Test,http://example.com,America/Los_Angeles, sw \n"+
		"B,Other,http://example.com,America/Los_Angeles,en\n")
	assert.Equal(t, []string{"A", "B"}, ix.AgencyIDs())
	assert.Equal(t, "sw", ix.Language(), "the first agency's")
	assert.Equal(t, "Test", ix.AgencyName(), "the first agency's")
	assert.Equal(t, []string{"A"}, ix.StopAgencyIDs("ST1"), "only the agency whose routes call there")

	// Two agencies share a stop when a route of each calls there.
	ix = fixtureIndexEditedFiles(t, map[string]string{
		"agency.txt": "agency_id,agency_name,agency_url,agency_timezone\n" +
			"B,Other,http://example.com,America/Los_Angeles\nA,Test,http://example.com,America/Los_Angeles\n",
		"routes.txt": "route_id,agency_id,route_short_name,route_long_name,route_type\nR1,A,1,Straight,3\nR2,B,2,Loop,3\n",
		"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence\n" +
			"T1,08:00:00,08:00:00,ST1,1\nT1,08:05:00,08:05:00,ST2,2\nT1,08:10:00,08:10:00,ST3,3\n" +
			"T3,25:00:00,25:00:00,ST1,1\nT3,25:10:00,25:10:00,LP2,2\nT3,25:15:00,25:15:00,LP3,3\n",
	})
	assert.Equal(t, []string{"B", "A"}, ix.StopAgencyIDs("ST1"), "in the order of agency.txt")
	assert.Equal(t, []string{"B"}, ix.StopAgencyIDs("LP2"))
	assert.Empty(t, ix.StopAgencyIDs("no-such-stop"))

	// GTFS lets a feed with one agency leave its id out.
	ix = fixtureIndexEditedFiles(t, map[string]string{
		"agency.txt": "agency_name,agency_url,agency_timezone\nTest,http://example.com,America/Los_Angeles\n",
		"routes.txt": "route_id,route_short_name,route_long_name,route_type\nR1,1,Straight,3\nR2,2,Loop,3\n",
	})
	assert.Empty(t, ix.AgencyIDs())
	assert.Len(t, ix.Routes(), 2)
	assert.Empty(t, ix.StopAgencyIDs("ST1"), "an agency with no id cannot be named")

	// The parser gives that agency the id "Test_id". An agency the feed
	// itself gives that id has it, and is named like any other.
	ix = fixtureIndexEditedFiles(t, map[string]string{
		"agency.txt": "agency_id,agency_name,agency_url,agency_timezone\nTest_id,Test,http://example.com,America/Los_Angeles\n",
		"routes.txt": "route_id,agency_id,route_short_name,route_long_name,route_type\nR1,Test_id,1,Straight,3\nR2,,2,Loop,3\n",
	})
	assert.Equal(t, []string{"Test_id"}, ix.AgencyIDs())
	assert.Equal(t, []string{"Test_id"}, ix.StopAgencyIDs("ST1"))
	assert.Equal(t, []string{"Test_id"}, ix.StopAgencyIDs("LP2"), "a route that leaves the id out is the one agency's")

	// A column that is there and empty is no id either, and the header is
	// read past a byte order mark, as the parser reads it.
	ix = fixtureIndexEditedFiles(t, map[string]string{
		"agency.txt": "\ufeffagency_id,agency_name,agency_url,agency_timezone\n,Test,http://example.com,America/Los_Angeles\n",
		"routes.txt": "route_id,route_short_name,route_long_name,route_type\nR1,1,Straight,3\nR2,2,Loop,3\n",
	})
	assert.Empty(t, ix.AgencyIDs())
	ix = fixtureIndexEditedFiles(t, map[string]string{
		"agency.txt": "\ufeffagency_id,agency_name,agency_url,agency_timezone\nTest_id,Test,http://example.com,America/Los_Angeles\n",
		"routes.txt": "route_id,route_short_name,route_long_name,route_type\nR1,1,Straight,3\nR2,2,Loop,3\n",
	})
	assert.Equal(t, []string{"Test_id"}, ix.AgencyIDs())
}

func TestServiceDateAfterSkippedMidnight(t *testing.T) {
	ix, err := BuildIndex(fixtureStatic(t, "America/Santiago"), "fixture", fixtureLoadedAt)
	require.NoError(t, err)
	// September 6 starts at 01:00. On September 7, 00:30 is still part of
	// the September 6 service day even though that day had no 00:30.
	afterMidnight := time.Date(2026, 9, 7, 0, 30, 0, 0, ix.Timezone())
	assert.Equal(t, "20260906", ix.ServiceDate(afterMidnight))
}

func TestIndexDiscardsBacktrackingStopDistances(t *testing.T) {
	ix := fixtureIndexEditedFiles(t, map[string]string{
		"stop_times.txt": "trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n" +
			stopTimeRow("T1", "08:00:00", "ST1", 1, "0") +
			stopTimeRow("T1", "08:05:00", "ST2", 2, "900") +
			stopTimeRow("T1", "08:10:00", "ST3", 3, "800"),
	})
	trip, ok := ix.Trip("T1")
	require.True(t, ok)
	require.Len(t, trip.StopTimes, 3)
	for _, st := range trip.StopTimes {
		assert.InDelta(t, trip.Shape.Project(st.Pos, nil).AlongShape, st.AlongShape, 1, st.StopID)
	}
	next, ok := NextStop(trip, 700)
	require.True(t, ok)
	assert.Equal(t, "ST3", next.StopID)
}

func TestIndexReplacesZeroLengthShape(t *testing.T) {
	ix := fixtureIndexEdited(t, "shapes.txt",
		"shape_id,shape_pt_lat,shape_pt_lon,shape_pt_sequence\nS1,47.6,-122.33,1\nS1,47.6,-122.33,2\n")
	trip, ok := ix.Trip("T1")
	require.True(t, ok)
	assert.True(t, trip.ShapeFromStops)
	assert.InDelta(t, 1001, trip.Shape.Length, 5)
}
