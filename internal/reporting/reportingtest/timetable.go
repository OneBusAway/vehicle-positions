package reportingtest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// TimetableFixtureIndex is the report fixture with two more routes north
// along S1 through ST1, ST2 and ST3, each trip leaving ST2 five minutes after
// ST1. Route 6 runs by timetable alone, leaving ST1 at 06:30 (6A), every 10
// minutes from 07:00 to 07:30 (6B to 6E), at 07:42 (6F), 12 minutes later,
// and at 07:55 (6G), 13 minutes after that: frequent from 07:00 to 07:42.
// Route 7 mixes the two: 7F runs from frequencies.txt every 20 minutes from
// 08:00 to 09:00, and 7B, 7C and 7D by timetable at 08:05, 08:15 and 08:25,
// so a vehicle is due every 6m40s while both run.
func TimetableFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	trips := make([]string, 0)
	stopTimes := make([]string, 0)
	add := func(route, trip string, leave time.Duration) {
		trips = append(trips, route+",WEEKDAY,"+trip+",S1,North,0")
		for i, along := range []string{"0.000000", "500.000000", "1001.000000"} {
			at := ServiceClock(leave + time.Duration(i)*5*time.Minute)
			stopTimes = append(stopTimes, fmt.Sprintf("%s,%s,%s,ST%d,%d,%s", trip, at, at, i+1, i+1, along))
		}
	}
	for i, leave := range []time.Duration{HMS(6, 30, 0), HMS(7, 0, 0), HMS(7, 10, 0), HMS(7, 20, 0), HMS(7, 30, 0), HMS(7, 42, 0), HMS(7, 55, 0)} {
		add("R6", "6"+string(rune('A'+i)), leave)
	}
	add("R7", "7F", HMS(6, 0, 0))
	for i, leave := range []time.Duration{HMS(8, 5, 0), HMS(8, 15, 0), HMS(8, 25, 0)} {
		add("R7", "7"+string(rune('B'+i)), leave)
	}
	zip := ReportFixtureZip(t, func(name string, body []byte) []byte {
		switch name {
		case "routes.txt":
			return append(body, "R6,A,6,Peak by timetable,3,6,,\nR7,A,7,Mixed,3,7,,\n"...)
		case "trips.txt":
			return append(body, strings.Join(trips, "\n")+"\n"...)
		case "stop_times.txt":
			return append(body, strings.Join(stopTimes, "\n")+"\n"...)
		}
		return body
	}, ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\n7F,08:00:00,09:00:00,1200,0\n"})
	ix, err := rider.IndexFromBytes(zip, "edited", ridertest.CatalogNow)
	require.NoError(t, err)
	return ix
}

// TimetableDayRuns are routes 6 and 7 on the day, every run leaving ST2 five
// minutes after ST1. Route 6: 6A on time at 06:30, alone and so On time's
// only; 6B on time; 6C two minutes late, 12 minutes after 6B; 6D six minutes
// early, bunched 2 minutes behind 6C; 6E on time, 16 minutes after 6D, long
// against the 10 minutes up to its departure; 6F a minute late, 13 minutes
// after 6E against 12; and 6G five minutes early at 07:50, inside the
// stretch but not in the order, its departure 13 minutes after 6F's. Route
// 7: 7F's runs on the headway at 08:00, 08:20 and 08:40, 7B and 7D on time
// and 7C a minute late, 11 minutes after 7B and long against every 6m40s.
var TimetableDayRuns = []GapRun{
	{Name: "6A", TripID: "6A", Legs: North(HMS(6, 30, 0), HMS(6, 35, 0))},
	{Name: "6B", TripID: "6B", Legs: North(HMS(7, 0, 0), HMS(7, 5, 0))},
	{Name: "6C", TripID: "6C", Legs: North(HMS(7, 12, 0), HMS(7, 17, 0))},
	{Name: "6D", TripID: "6D", Legs: North(HMS(7, 14, 0), HMS(7, 19, 0))},
	{Name: "6E", TripID: "6E", Legs: North(HMS(7, 30, 0), HMS(7, 35, 0))},
	{Name: "6F", TripID: "6F", Legs: North(HMS(7, 43, 0), HMS(7, 48, 0))},
	{Name: "6G", TripID: "6G", Legs: North(HMS(7, 50, 0), HMS(7, 55, 0))},
	{Name: "F1", TripID: "7F", Legs: North(HMS(8, 0, 0), HMS(8, 5, 0))},
	{Name: "7B", TripID: "7B", Legs: North(HMS(8, 5, 0), HMS(8, 10, 0))},
	{Name: "7C", TripID: "7C", Legs: North(HMS(8, 16, 0), HMS(8, 21, 0))},
	{Name: "F2", TripID: "7F", Legs: North(HMS(8, 20, 0), HMS(8, 25, 0))},
	{Name: "7D", TripID: "7D", Legs: North(HMS(8, 25, 0), HMS(8, 30, 0))},
	{Name: "F3", TripID: "7F", Legs: North(HMS(8, 40, 0), HMS(8, 45, 0))},
}
