package reportingtest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// GapFixtureIndex is the report fixture with route 5, run from frequencies.txt
// both ways along the S1 road. GN runs north through ST1, ST2 and ST3,
// leaving ST2 five minutes after ST1, every 10 minutes from 07:00 to 08:00
// and from 19:00 to 20:00, and every 30 minutes from 23:30 to 24:30. GT turns
// short at ST2 every 10 minutes from 19:05 to 20:05, so ST1 has a vehicle due
// every 5 minutes then and ST2 every 10. GS runs south along S1R through ST3,
// ST2 and ST1 every 15 minutes from 07:00 to 08:00. GX is a timetabled trip
// north at 07:35.
func GapFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	return GapFixtureIndexEdited(t, nil)
}

// GapFixtureNoPickupIndex makes GT drop-off-only at ST1 and GN drop-off-only at ST2.
func GapFixtureNoPickupIndex(t *testing.T) *rider.Index {
	t.Helper()
	return GapFixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name != "stop_times.txt" {
			return body
		}
		rows := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
		rows[0] += ",pickup_type"
		for i, row := range rows[1:] {
			value := ""
			if (strings.HasPrefix(row, "GT,") && strings.Contains(row, ",ST1,")) ||
				(strings.HasPrefix(row, "GN,") && strings.Contains(row, ",ST2,")) {
				value = "1"
			}
			rows[i+1] = row + "," + value
		}
		return []byte(strings.Join(rows, "\n") + "\n")
	})
}

// GapFixtureIndexEdited is GapFixtureIndex with each member of its feed then
// passed through edit when it is set.
func GapFixtureIndexEdited(t *testing.T, edit func(name string, body []byte) []byte) *rider.Index {
	t.Helper()
	zip := ReportFixtureZip(t, func(name string, body []byte) []byte {
		switch name {
		case "routes.txt":
			body = append(body, "R5,A,5,Every ten,3,5,,\n"...)
		case "shapes.txt":
			body = append(body, "S1R,47.609000,-122.330000,1,0.000000\nS1R,47.604500,-122.330000,2,501.000000\nS1R,47.600000,-122.330000,3,1001.000000\n"...)
		case "trips.txt":
			body = append(body, "R5,WEEKDAY,GN,S1,North,0\nR5,WEEKDAY,GT,S1,North,0\nR5,WEEKDAY,GS,S1R,South,1\nR5,WEEKDAY,GX,S1,North,0\n"...)
		case "stop_times.txt":
			body = append(body, strings.Join([]string{
				"GN,06:00:00,06:00:00,ST1,1,0.000000",
				"GN,06:05:00,06:05:00,ST2,2,500.000000",
				"GN,06:10:00,06:10:00,ST3,3,1001.000000",
				"GT,06:00:00,06:00:00,ST1,1,0.000000",
				"GT,06:05:00,06:05:00,ST2,2,500.000000",
				"GS,06:00:00,06:00:00,ST3,1,0.000000",
				"GS,06:05:00,06:05:00,ST2,2,501.000000",
				"GS,06:10:00,06:10:00,ST1,3,1001.000000",
				"GX,07:35:00,07:35:00,ST1,1,0.000000",
				"GX,07:40:00,07:40:00,ST2,2,500.000000",
				"GX,07:45:00,07:45:00,ST3,3,1001.000000",
			}, "\n")+"\n"...)
		}
		if edit != nil {
			return edit(name, body)
		}
		return body
	}, ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\n" +
		"GN,07:00:00,08:00:00,600,0\nGN,19:00:00,20:00:00,600,0\nGN,23:30:00,24:30:00,1800,0\n" +
		"GT,19:05:00,20:05:00,600,0\nGS,07:00:00,08:00:00,900,0\n"})
	ix, err := rider.IndexFromBytes(zip, "edited", ridertest.CatalogNow)
	require.NoError(t, err)
	return ix
}

// GapRun is one driver trip of route 5: its GTFS trip, the vehicle's
// waypoints, a stretch its phone was silent, and when the trip ended, a
// minute after the last waypoint unless end is set. A run with noFixes sent
// nothing between its first waypoint, its start, and its last.
type GapRun struct {
	Name    string
	TripID  string
	Legs    func(trip *rider.TripInfo) []ReportLeg
	Silent  [2]time.Duration
	End     time.Duration
	Running bool
	NoFixes bool
}

// North leaves ST1 at leave and ST2 at leaveST2, having waited at ST1 for a
// minute: it passes 30 m beyond each 6 s after leaving it.
func North(leave, leaveST2 time.Duration) func(trip *rider.TripInfo) []ReportLeg {
	return StraightLegs(leave-time.Minute, leave, leaveST2)
}

// South leaves ST3 at leave and ST2 at leaveST2, along S1R.
func South(leave, leaveST2 time.Duration) func(trip *rider.TripInfo) []ReportLeg {
	return StopLegs(leave-time.Minute, leave, leaveST2)
}

// GapTrips are runs as the store holds them, numbered from first, each
// started at its first waypoint.
func GapTrips(t *testing.T, ix *rider.Index, first int64, runs []GapRun) ([]model.TripSummary, map[int64][]model.LocationPoint) {
	t.Helper()
	trips := make([]model.TripSummary, 0, len(runs))
	trails := make(map[int64][]model.LocationPoint, len(runs))
	for i, run := range runs {
		trip := ridertest.MustTrip(t, ix, run.TripID)
		legs := run.Legs(trip)
		id := first + int64(i)
		summary := model.TripSummary{
			ID: id, VehicleID: "bus-" + run.Name, VehicleLabel: "Bus " + run.Name, DriverName: "Driver " + run.Name,
			RouteID: trip.RouteID, GtfsTripID: run.TripID, StartTime: ReportDayStart.Add(legs[0].At), Status: "completed",
		}
		end := legs[len(legs)-1].At + time.Minute
		if run.End != 0 {
			end = run.End
		}
		if run.Running {
			summary.Status = "active"
		} else {
			ended := ReportDayStart.Add(end)
			summary.EndTime = &ended
		}
		trips = append(trips, summary)
		if run.NoFixes {
			continue
		}
		points := DriveTrip(trip, ReportDayStart, legs, nil)
		if run.Silent != [2]time.Duration{} {
			points = WithoutFixes(points, ReportDayStart, run.Silent[0], run.Silent[1])
		}
		trails[id] = points
	}
	return trips, trails
}

// GapDayRuns is route 5's day. North at ST1 (every 10 minutes): A first, B
// on the gap, C and D bunched 2 minutes apart, H 16 minutes after D (long),
// W on GX, a timetabled trip with no other within 12 minutes, which is not
// in the order, E and F on the gap, and G 15 minutes after F at 08:05, after
// the window ended: 150%, not long. North at
// ST2: C waits there while D overtakes it, H turned short before it and so
// did not serve it, leaving a long gap from C to E, and F's phone was silent
// as it left it, so the gap from E to G is unknown. I leaves at 23:58 and
// reaches ST2 after midnight, and J leaves at 00:31, after the 23:30 to 24:30
// window, dated to the day by the run late grace: 33 minutes after I, every
// 30. South at ST3 and ST2 (every 15 minutes): K first, L on the gap, M
// bunched, and N sent no fix from 07:30 to 07:45, so the gap from M to O is
// unknown at both.
var GapDayRuns = []GapRun{
	{Name: "A", TripID: "GN", Legs: North(HMS(7, 0, 0), HMS(7, 5, 0))},
	{Name: "B", TripID: "GN", Legs: North(HMS(7, 10, 0), HMS(7, 15, 0))},
	{Name: "C", TripID: "GN", Legs: North(HMS(7, 12, 0), HMS(7, 24, 0))},
	{Name: "D", TripID: "GN", Legs: North(HMS(7, 14, 0), HMS(7, 17, 0))},
	{Name: "H", TripID: "GN", End: HMS(7, 32, 0), Legs: func(*rider.TripInfo) []ReportLeg {
		return []ReportLeg{{HMS(7, 29, 0), 0}, {HMS(7, 30, 0), 0}, {HMS(7, 31, 0), 300}}
	}},
	{Name: "W", TripID: "GX", Legs: North(HMS(7, 35, 0), HMS(7, 40, 0))},
	{Name: "E", TripID: "GN", Legs: North(HMS(7, 40, 0), HMS(7, 45, 0))},
	{Name: "F", TripID: "GN", Legs: North(HMS(7, 50, 0), HMS(7, 55, 0)), Silent: [2]time.Duration{HMS(7, 53, 0), HMS(7, 56, 0)}},
	{Name: "G", TripID: "GN", Legs: North(HMS(8, 5, 0), HMS(8, 10, 0))},
	{Name: "I", TripID: "GN", Legs: North(HMS(23, 58, 0), HMS(24, 3, 0))},
	{Name: "J", TripID: "GN", Legs: North(HMS(24, 31, 0), HMS(24, 36, 0))},
	{Name: "K", TripID: "GS", Legs: South(HMS(7, 0, 0), HMS(7, 5, 0))},
	{Name: "L", TripID: "GS", Legs: South(HMS(7, 15, 0), HMS(7, 20, 0))},
	{Name: "M", TripID: "GS", Legs: South(HMS(7, 18, 0), HMS(7, 23, 0))},
	{Name: "N", TripID: "GS", NoFixes: true, Legs: func(*rider.TripInfo) []ReportLeg {
		return []ReportLeg{{HMS(7, 30, 0), 0}, {HMS(7, 44, 0), 0}}
	}},
	{Name: "O", TripID: "GS", Legs: South(HMS(7, 45, 0), HMS(7, 50, 0))},
}

// GapFixtureTrips is the report fixture's day with route 5's runs added.
func GapFixtureTrips(t *testing.T, ix *rider.Index) ([]model.TripSummary, map[int64][]model.LocationPoint) {
	t.Helper()
	trips, trails := ReportFixtureTrips(t, ix)
	more, moreTrails := GapTrips(t, ix, 200, GapDayRuns)
	for id, points := range moreTrails {
		trails[id] = points
	}
	return append(trips, more...), trails
}

// ServiceClock is d on the service day's clock, which runs past 24:00.
func ServiceClock(d time.Duration) string {
	s := int(d / time.Second)
	return fmt.Sprintf("%02d:%02d:%02d", s/3600, s/60%60, s%60)
}
