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

// HeadwayFixtureIndex is the report fixture with route 4, two trips along S1
// run from frequencies.txt. HW's pattern is 06:00 to 06:10, and it runs by
// headway every 10 minutes from 06:00 to 08:00, every 15 from 19:00 to 21:00
// and every 30 from 23:30 to 26:00: 12, 8 and 5 runs. HX's pattern is 08:00
// to 08:10, and it runs at exact times (exact_times=1) every 20 minutes from
// 09:00 to 10:00: 09:00, 09:20 and 09:40.
func HeadwayFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	pattern := func(trip, st1, st2, st3 string) string {
		return strings.Join([]string{
			trip + "," + st1 + "," + st1 + ",ST1,1,0.000000",
			trip + "," + st2 + "," + st2 + ",ST2,2,500.000000",
			trip + "," + st3 + "," + st3 + ",ST3,3,1001.000000",
		}, "\n")
	}
	zip := ReportFixtureZip(t, func(name string, body []byte) []byte {
		switch name {
		case "routes.txt":
			return append(body, "R4,A,4,Every ten,3,4,,\n"...)
		case "trips.txt":
			return append(body, "R4,WEEKDAY,HW,S1,North,0\nR4,WEEKDAY,HX,S1,North,0\n"...)
		case "stop_times.txt":
			return append(body, pattern("HW", "06:00:00", "06:05:00", "06:10:00")+"\n"+pattern("HX", "08:00:00", "08:05:00", "08:10:00")+"\n"...)
		}
		return body
	}, ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\n" +
		"HW,06:00:00,08:00:00,600,0\nHW,19:00:00,21:00:00,900,0\nHW,23:30:00,26:00:00,1800,0\n" +
		"HX,09:00:00,10:00:00,1200,1\n"})
	ix, err := rider.IndexFromBytes(zip, "edited", ridertest.CatalogNow)
	require.NoError(t, err)
	return ix
}

// HeadwayFixtureTrips is the report fixture's day with HW run seven times and
// HX once, each run driving the pattern from when it started. HW's runs
// at 19:02 and 20:00 are over twelve hours from its pattern, and the one at
// 24:05 is after midnight; a run of HW the next morning is the next day's.
// HX's run at 09:21 is 81 minutes after its pattern, which a timetable would
// call late at every stop.
func HeadwayFixtureTrips(t *testing.T, ix *rider.Index) ([]model.TripSummary, map[int64][]model.LocationPoint) {
	t.Helper()
	trips, trails := ReportFixtureTrips(t, ix)
	run := func(tripID string, dayStart time.Time, start time.Duration) {
		trip := ridertest.MustTrip(t, ix, tripID)
		id := int64(100 + len(trips))
		legs := StraightLegs(start, start+time.Minute, start+4*time.Minute)(trip)
		trips = append(trips, model.TripSummary{
			ID: id, VehicleID: fmt.Sprintf("bus-%d", id), VehicleLabel: fmt.Sprintf("Bus %d", id),
			DriverName: "Driver " + tripID, RouteID: trip.RouteID, GtfsTripID: tripID,
			StartTime: dayStart.Add(start), Status: "completed",
		})
		trails[id] = DriveTrip(trip, dayStart, legs, nil)
	}
	for _, start := range []time.Duration{HMS(6, 1, 0), HMS(6, 12, 0), HMS(6, 14, 0), HMS(7, 58, 0), HMS(19, 2, 0), HMS(20, 0, 0), HMS(24, 5, 0)} {
		run("HW", ReportDayStart, start)
	}
	run("HW", ReportDayStart.AddDate(0, 0, 1), HMS(6, 3, 0))
	run("HX", ReportDayStart, HMS(9, 21, 0))
	return trips, trails
}
