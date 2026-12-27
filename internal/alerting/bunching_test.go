package alerting

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// bunchedFound is what the bunched check found of one vehicle, in whole
// seconds.
type bunchedFound struct {
	ahead     string
	spacing   int64
	scheduled int64
}

func foundOf(found map[string]vehicleSpacing) map[string]bunchedFound {
	out := make(map[string]bunchedFound, len(found))
	for id, s := range found {
		out[id] = bunchedFound{s.ahead.VehicleID, int64(s.spacing / time.Second), int64(s.scheduled / time.Second)}
	}
	return out
}

// shortTurnFixtureIndex is the report fixture with route 8 north along S1,
// both trips every 10 and 30 minutes from 07:00 to 08:00 from frequencies.txt
// so that ST2 is served every 7.5 minutes then: LN through ST1, ST2 and ST3
// as GN runs, and SH, which turns short at STX, 600 m along, a minute after
// ST2.
func shortTurnFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	zip := reportingtest.ReportFixtureZip(t, func(name string, body []byte) []byte {
		switch name {
		case "routes.txt":
			return append(body, "R8,A,8,Short turns,3,8,,\n"...)
		case "stops.txt":
			return append(body, "STX,Stop STX,47.605396,-122.330000\n"...)
		case "trips.txt":
			return append(body, "R8,WEEKDAY,LN,S1,North,0\nR8,WEEKDAY,SH,S1,North,0\n"...)
		case "stop_times.txt":
			return append(body, strings.Join([]string{
				"LN,06:00:00,06:00:00,ST1,1,0.000000",
				"LN,06:05:00,06:05:00,ST2,2,500.000000",
				"LN,06:10:00,06:10:00,ST3,3,1001.000000",
				"SH,06:00:00,06:00:00,ST1,1,0.000000",
				"SH,06:05:00,06:05:00,ST2,2,500.000000",
				"SH,06:06:00,06:06:00,STX,3,600.000000",
			}, "\n")+"\n"...)
		}
		return body
	}, ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\nLN,07:00:00,08:00:00,600,0\nSH,07:00:00,08:00:00,1800,0\n"})
	ix, err := rider.IndexFromBytes(zip, "edited", ridertest.CatalogNow)
	require.NoError(t, err)
	return ix
}

// twoShapesFixtureIndex is the report fixture with route 9 north through
// ST1, ST2 and ST3 every 10 minutes from 07:00 to 08:00, NA along S1 and NB
// along S3, so ST2 is served every 5 minutes then.
func twoShapesFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	zip := reportingtest.ReportFixtureZip(t, func(name string, body []byte) []byte {
		switch name {
		case "routes.txt":
			return append(body, "R9,A,9,Two shapes,3,9,,\n"...)
		case "trips.txt":
			return append(body, "R9,WEEKDAY,NA,S1,North,0\nR9,WEEKDAY,NB,S3,North,0\n"...)
		case "stop_times.txt":
			lines := make([]string, 0, 6)
			for _, trip := range []string{"NA", "NB"} {
				lines = append(lines,
					trip+",06:00:00,06:00:00,ST1,1,0.000000",
					trip+",06:05:00,06:05:00,ST2,2,500.000000",
					trip+",06:10:00,06:10:00,ST3,3,1001.000000")
			}
			return append(body, strings.Join(lines, "\n")+"\n"...)
		}
		return body
	}, ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\nNA,07:00:00,08:00:00,600,0\nNB,07:00:00,08:00:00,600,0\n"})
	ix, err := rider.IndexFromBytes(zip, "edited", ridertest.CatalogNow)
	require.NoError(t, err)
	return ix
}

func TestStopSchedules_Bunched(t *testing.T) {
	gapIx, timetableIx, shortIx, twoShapesIx := reportingtest.GapFixtureIndex(t), reportingtest.TimetableFixtureIndex(t), shortTurnFixtureIndex(t), twoShapesFixtureIndex(t)
	quiet := -(defaultAlertQuietAfter + time.Second)
	evening := reportingtest.ReportDayStart.Add(reportingtest.HMS(19, 20, 0))

	tests := []struct {
		name      string
		timetable bool
		shortTurn bool
		twoShapes bool
		clock     time.Time
		cars      []reportingtest.LiveCar
		want      map[string]bunchedFound
	}{
		{
			name: "75 s behind on a route every 10 minutes",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 250}},
			want: map[string]bunchedFound{"bus-F": {"bus-L", 75, 600}},
		},
		{
			name: "149 s behind, just under 25%",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125, Fix: -time.Second}, {Name: "L", Trip: "GN", Along: 375}},
			want: map[string]bunchedFound{"bus-F": {"bus-L", 149, 600}},
		},
		{
			name: "150 s behind, exactly 25%",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 375}},
			want: map[string]bunchedFound{},
		},
		{
			name: "the vehicle ahead reported later, so it is further on than its place",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 375, Fix: 30 * time.Second}},
			want: map[string]bunchedFound{"bus-F": {"bus-L", 120, 600}},
		},
		{
			name: "the vehicle behind reported later, so it is nearer than its place",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125, Fix: 80 * time.Second}, {Name: "L", Trip: "GN", Along: 250}},
			want: map[string]bunchedFound{},
		},
		{
			name: "the timetable gives no running time between two places the same",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 250}, {Name: "L", Trip: "GN", Along: 250}},
			want: map[string]bunchedFound{},
		},
		{
			name: "far apart",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 900}},
			want: map[string]bunchedFound{},
		},
		{
			name: "a vehicle heading to its last stop is judged only as the vehicle ahead",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 400}, {Name: "L", Trip: "GN", Along: 560}, {Name: "M", Trip: "GN", Along: 600}},
			want: map[string]bunchedFound{"bus-F": {"bus-L", 95, 600}},
		},
		{
			name:      "a vehicle heading to the stop it turns short at is the vehicle ahead",
			shortTurn: true,
			cars:      []reportingtest.LiveCar{{Name: "F", Trip: "LN", Along: 480}, {Name: "L", Trip: "SH", Along: 620}},
			want:      map[string]bunchedFound{"bus-F": {"bus-L", 83, 450}},
		},
		{
			name:      "a vehicle past its last stop is not",
			shortTurn: true,
			cars:      []reportingtest.LiveCar{{Name: "F", Trip: "LN", Along: 480}, {Name: "L", Trip: "SH", Along: 640}},
			want:      map[string]bunchedFound{},
		},
		{
			name: "a vehicle that has not left its first stop is not judged",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 25}, {Name: "L", Trip: "GN", Along: 100}},
			want: map[string]bunchedFound{},
		},
		{
			name: "a vehicle whose latest report was off its route is not judged",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125, Unplaced: true}, {Name: "L", Trip: "GN", Along: 250}},
			want: map[string]bunchedFound{},
		},
		{
			name: "nor is it the vehicle ahead",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 250, Unplaced: true}},
			want: map[string]bunchedFound{},
		},
		{
			name: "a vehicle heard from exactly ALERT_QUIET_AFTER ago is not quiet yet",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125, Heard: -defaultAlertQuietAfter}, {Name: "L", Trip: "GN", Along: 250}},
			want: map[string]bunchedFound{"bus-F": {"bus-L", 75, 600}},
		},
		{
			name: "a quiet vehicle is not judged",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125, Heard: quiet}, {Name: "L", Trip: "GN", Along: 250}},
			want: map[string]bunchedFound{},
		},
		{
			name: "a quiet vehicle ahead is passed over",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 250, Heard: quiet}, {Name: "M", Trip: "GN", Along: 350}},
			want: map[string]bunchedFound{"bus-F": {"bus-M", 135, 600}},
		},
		{
			name: "the vehicle ahead is the nearest",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 250}, {Name: "M", Trip: "GN", Along: 300}},
			want: map[string]bunchedFound{"bus-F": {"bus-L", 75, 600}, "bus-L": {"bus-M", 30, 600}},
		},
		{
			name: "of two vehicles in one place, the vehicle_id decides which is ahead",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 250}, {Name: "M", Trip: "GN", Along: 250}},
			want: map[string]bunchedFound{"bus-F": {"bus-M", 75, 600}},
		},
		{
			name: "the other way, judged against its own direction's service, every 15 minutes",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GS", Along: 125}, {Name: "L", Trip: "GS", Along: 250}},
			want: map[string]bunchedFound{"bus-F": {"bus-L", 74, 900}},
		},
		{
			name:      "a vehicle along another shape is not ahead",
			twoShapes: true,
			cars:      []reportingtest.LiveCar{{Name: "F", Trip: "NA", Along: 125}, {Name: "V", Trip: "NB", Along: 200}},
			want:      map[string]bunchedFound{},
		},
		{
			name:      "one along the same shape is, against the two shapes' trips together",
			twoShapes: true,
			cars:      []reportingtest.LiveCar{{Name: "F", Trip: "NA", Along: 125}, {Name: "L", Trip: "NA", Along: 200}},
			want:      map[string]bunchedFound{"bus-F": {"bus-L", 45, 300}},
		},
		{
			name: "a vehicle the other way is not ahead",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "S", Trip: "GS", Along: 300}},
			want: map[string]bunchedFound{},
		},
		{
			name:  "outside frequent service nothing is judged",
			clock: reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 0, 0)),
			cars:  []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 250}},
			want:  map[string]bunchedFound{},
		},
		{
			name:  "nor is a vehicle level with the vehicle ahead",
			clock: reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 0, 0)),
			cars:  []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 250, Fix: 2 * time.Minute}},
			want:  map[string]bunchedFound{},
		},
		{
			name:  "a vehicle ahead that does not stop there is passed over",
			clock: evening,
			cars:  []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "T", Trip: "GT", Along: 250}, {Name: "M", Trip: "GN", Along: 450}},
			want:  map[string]bunchedFound{},
		},
		{
			name:  "and the vehicle ahead of it is the one judged against",
			clock: evening,
			cars:  []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "T", Trip: "GT", Along: 250}, {Name: "M", Trip: "GN", Along: 350}},
			want:  map[string]bunchedFound{"bus-F": {"bus-M", 135, 600}},
		},
		{
			name:  "a timetabled trip apart from the frequent service is passed over",
			clock: reportingtest.ReportDayStart.Add(reportingtest.HMS(7, 38, 0)),
			cars:  []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "X", Trip: "GX", Along: 250}},
			want:  map[string]bunchedFound{},
		},
		{
			name:  "and is not judged",
			clock: reportingtest.ReportDayStart.Add(reportingtest.HMS(7, 38, 0)),
			cars:  []reportingtest.LiveCar{{Name: "X", Trip: "GX", Along: 125}, {Name: "F", Trip: "GN", Along: 250}},
			want:  map[string]bunchedFound{},
		},
		{
			name: "a run dated by its trip's start",
			cars: []reportingtest.LiveCar{
				{Name: "F", Trip: "GN", Along: 125, NoStartDate: true, StartedAt: reportingtest.HMS(7, 18, 0)},
				{Name: "L", Trip: "GN", Along: 250, NoStartDate: true, StartedAt: reportingtest.HMS(7, 17, 0)},
			},
			want: map[string]bunchedFound{"bus-F": {"bus-L", 75, 600}},
		},
		{
			name: "a run on a day its trip does not run is not the vehicle ahead",
			cars: []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 250, StartDate: "20260905"}},
			want: map[string]bunchedFound{},
		},
		{
			name:      "a timetable every 10 minutes: 6D 2 minutes behind 6C",
			timetable: true,
			clock:     reportingtest.ReportDayStart.Add(reportingtest.HMS(7, 16, 0)),
			cars:      []reportingtest.LiveCar{{Name: "6D", Trip: "6D", Along: 200}, {Name: "6C", Trip: "6C", Along: 400}},
			want:      map[string]bunchedFound{"bus-6D": {"bus-6C", 120, 600}},
		},
		{
			name:      "a vehicle that turns short, 66 s behind one that goes on",
			shortTurn: true,
			cars:      []reportingtest.LiveCar{{Name: "F", Trip: "SH", Along: 450}, {Name: "L", Trip: "LN", Along: 560}},
			want:      map[string]bunchedFound{"bus-F": {"bus-L", 66, 450}},
		},
		{
			name:      "the vehicle ahead less than 30 m past where the one behind turns short is at that stop",
			shortTurn: true,
			cars:      []reportingtest.LiveCar{{Name: "F", Trip: "SH", Along: 450}, {Name: "L", Trip: "LN", Along: 620}},
			want:      map[string]bunchedFound{"bus-F": {"bus-L", 90, 450}},
		},
		{
			name:      "the vehicle ahead past where the one behind turns short is beyond what its timetable covers",
			shortTurn: true,
			cars:      []reportingtest.LiveCar{{Name: "F", Trip: "SH", Along: 450}, {Name: "L", Trip: "LN", Along: 1000}},
			want:      map[string]bunchedFound{},
		},
		{
			name:      "a timetabled departure 13 minutes after the one before is not judged",
			timetable: true,
			clock:     reportingtest.ReportDayStart.Add(reportingtest.HMS(7, 57, 0)),
			cars:      []reportingtest.LiveCar{{Name: "6G", Trip: "6G", Along: 200}, {Name: "6F", Trip: "6F", Along: 300}},
			want:      map[string]bunchedFound{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ix, clock := gapIx, reportingtest.BunchClock
			switch {
			case tc.timetable:
				ix = timetableIx
			case tc.shortTurn:
				ix = shortIx
			case tc.twoShapes:
				ix = twoShapesIx
			}
			if !tc.clock.IsZero() {
				clock = tc.clock
			}
			// Both orders: the vehicles' order along the shape, not the
			// order of the trips, decides which is ahead.
			for _, cars := range [][]reportingtest.LiveCar{tc.cars, reversed(tc.cars)} {
				trips, states := reportingtest.LiveCars(t, ix, clock, clock, cars...)
				got := (&stopSchedules{}).bunched(ix, trips, states, clock, defaultAlertQuietAfter)
				assert.Equal(t, tc.want, foundOf(got))
			}
		})
	}
}

func reversed(cars []reportingtest.LiveCar) []reportingtest.LiveCar {
	out := slices.Clone(cars)
	slices.Reverse(out)
	return out
}

// TestStopSchedules_BunchedSpacing: what is found is the vehicle ahead's trip,
// the follower's, and when the two were last heard from.
func TestStopSchedules_BunchedSpacing(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	trips, states := reportingtest.LiveCars(t, ix, reportingtest.BunchClock, reportingtest.BunchClock,
		reportingtest.LiveCar{Name: "F", Trip: "GN", Along: 125, Heard: -20 * time.Second},
		reportingtest.LiveCar{Name: "L", Trip: "GN", Along: 250, Heard: -5 * time.Second})

	got := (&stopSchedules{}).bunched(ix, trips, states, reportingtest.BunchClock, defaultAlertQuietAfter)

	require.Contains(t, got, "bus-F")
	assert.Equal(t, vehicleSpacing{
		tripID:    1,
		ahead:     trips[1],
		spacing:   75 * time.Second,
		scheduled: 10 * time.Minute,
		at:        reportingtest.BunchClock.Add(-5 * time.Second),
	}, got["bus-F"])

	trips, states = reportingtest.LiveCars(t, ix, reportingtest.BunchClock, reportingtest.BunchClock,
		reportingtest.LiveCar{Name: "F", Trip: "GN", Along: 125, Heard: -5 * time.Second},
		reportingtest.LiveCar{Name: "L", Trip: "GN", Along: 250, Heard: -20 * time.Second})
	got = (&stopSchedules{}).bunched(ix, trips, states, reportingtest.BunchClock, defaultAlertQuietAfter)
	assert.Equal(t, reportingtest.BunchClock.Add(-5*time.Second), got["bus-F"].at, "the later of the two, whichever it is")
}

func TestStopSchedulesDoesNotJudgeBunchingAtDropOffOnlyStop(t *testing.T) {
	ix := reportingtest.GapFixtureNoPickupIndex(t)
	now := reportingtest.BunchClock
	trips, states := reportingtest.LiveCars(t, ix, now, now,
		reportingtest.LiveCar{Name: "F", Trip: "GN", Along: 125},
		reportingtest.LiveCar{Name: "L", Trip: "GN", Along: 250})
	assert.Empty(t, (&stopSchedules{}).bunched(ix, trips, states, now, defaultAlertQuietAfter))
}

// TestStopSchedules_BunchedNeeds pins what the check reads: a schedule, and a
// vehicle in the tracker on the trip running.
func TestStopSchedules_BunchedNeeds(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	trips, states := reportingtest.LiveCars(t, ix, reportingtest.BunchClock, reportingtest.BunchClock,
		reportingtest.LiveCar{Name: "F", Trip: "GN", Along: 125}, reportingtest.LiveCar{Name: "L", Trip: "GN", Along: 250})
	require.Len(t, (&stopSchedules{}).bunched(ix, trips, states, reportingtest.BunchClock, defaultAlertQuietAfter), 1)

	assert.Empty(t, (&stopSchedules{}).bunched(nil, trips, states, reportingtest.BunchClock, defaultAlertQuietAfter), "no schedule")
	assert.Empty(t, (&stopSchedules{}).bunched(ix, trips, states[:1], reportingtest.BunchClock, defaultAlertQuietAfter), "the vehicle ahead not in the tracker")
	assert.Empty(t, (&stopSchedules{}).bunched(ix, trips[:1], states, reportingtest.BunchClock, defaultAlertQuietAfter), "the vehicle ahead on no active trip")

	onAnother := slices.Clone(trips)
	onAnother[0].GtfsTripID = "GX"
	assert.Empty(t, (&stopSchedules{}).bunched(ix, onAnother, states, reportingtest.BunchClock, defaultAlertQuietAfter), "the tracker has the vehicle on another trip")

	follower := *states[0]
	notInSchedule := []*tracking.VehicleState{&follower, states[1]}
	notInSchedule[0].TripID = "ZZ"
	unknown := slices.Clone(trips)
	unknown[0].GtfsTripID = "ZZ"
	assert.Empty(t, (&stopSchedules{}).bunched(ix, unknown, notInSchedule, reportingtest.BunchClock, defaultAlertQuietAfter), "a trip the schedule does not have")
}

// TestStopSchedules_KeepsOnlyTheLatestDates: the stops laid out are kept for
// the next look, for the service dates the look used, and laid out again for
// a new schedule.
func TestStopSchedules_KeepsOnlyTheLatestDates(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	c := &stopSchedules{}
	trips, states := reportingtest.LiveCars(t, ix, reportingtest.BunchClock, reportingtest.BunchClock,
		reportingtest.LiveCar{Name: "F", Trip: "GN", Along: 125}, reportingtest.LiveCar{Name: "L", Trip: "GN", Along: 250})
	c.bunched(ix, trips, states, reportingtest.BunchClock, defaultAlertQuietAfter)
	require.Len(t, c.byStop, 1)
	// GN is in direction 0, and ST2 is its second stop, visited once.
	gn := ridertest.MustTrip(t, ix, "GN")
	require.Equal(t, 0, gn.DirectionID)
	require.Equal(t, "ST2", gn.StopTimes[1].StopID)
	var laidOut *reporting.StopSchedule
	for key, s := range c.byStop {
		assert.Equal(t, stopScheduleKey{"R5", reporting.DirectionOf(gn), reporting.StopKeys(gn.StopTimes)[1], "20260902"}, key)
		laidOut = s
	}

	c.bunched(ix, trips, states, reportingtest.BunchClock, defaultAlertQuietAfter)
	for _, s := range c.byStop {
		assert.Same(t, laidOut, s, "laid out once")
	}

	nextDay := reportingtest.BunchClock.AddDate(0, 0, 1)
	trips, states = reportingtest.LiveCars(t, ix, nextDay, nextDay,
		reportingtest.LiveCar{Name: "F", Trip: "GN", Along: 125, StartDate: "20260903"}, reportingtest.LiveCar{Name: "L", Trip: "GN", Along: 250, StartDate: "20260903"})
	c.bunched(ix, trips, states, nextDay, defaultAlertQuietAfter)
	require.Len(t, c.byStop, 1)
	for key := range c.byStop {
		assert.Equal(t, "20260903", key.date, "the day before is dropped")
	}

	refreshed := reportingtest.GapFixtureIndex(t)
	c.bunched(refreshed, trips, states, nextDay, defaultAlertQuietAfter)
	assert.Same(t, refreshed, c.ix)
	for _, s := range c.byStop {
		assert.NotSame(t, laidOut, s)
	}
}

// TestStopSchedules_BunchedOnALoop: on a loop that ends at the stop it
// starts from, a vehicle heading back to that stop is at the end of its
// trip, not the start, and is the vehicle ahead of one behind it. The
// report fixture's loop T3 (LP1, LP2, LP3, then LP1 again) runs every 10
// minutes here from 07:00 to 08:00.
func TestStopSchedules_BunchedOnALoop(t *testing.T) {
	zip := reportingtest.ReportFixtureZip(t, nil, ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT3,07:00:00,08:00:00,600,0\n"})
	ix, err := rider.IndexFromBytes(zip, "edited", ridertest.CatalogNow)
	require.NoError(t, err)
	stops := ridertest.MustTrip(t, ix, "T3").StopTimes
	require.Len(t, stops, 4)
	require.Equal(t, stops[0].StopID, stops[3].StopID, "the loop closes where it opens")
	between := func(i int, share float64) float64 {
		return stops[i].AlongShape + share*(stops[i+1].AlongShape-stops[i].AlongShape)
	}

	trips, states := reportingtest.LiveCars(t, ix, reportingtest.BunchClock, reportingtest.BunchClock,
		reportingtest.LiveCar{Name: "F", Trip: "T3", Along: between(1, 0.8)},
		reportingtest.LiveCar{Name: "L", Trip: "T3", Along: between(2, 0.2)})
	require.Equal(t, stops[3].Sequence, states[1].StopSequence, "the vehicle ahead is heading back to LP1")

	got := foundOf((&stopSchedules{}).bunched(ix, trips, states, reportingtest.BunchClock, defaultAlertQuietAfter))
	require.Contains(t, got, "bus-F")
	assert.Equal(t, "bus-L", got["bus-F"].ahead)
	assert.Equal(t, int64(600), got["bus-F"].scheduled)
}
