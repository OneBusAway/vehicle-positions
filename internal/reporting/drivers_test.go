package reporting_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// driverDayReport is the report of DriverDayRuns' day.
func driverDayReport(t *testing.T) *reporting.ServiceReport {
	t.Helper()
	ix := reportingtest.TimetableFixtureIndex(t)
	trips, trails := reportingtest.DriverTrips(t, ix, 1, reportingtest.DriverDayRuns)
	store := &reportertest.Store{Trips: trips, Trails: trails}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	return rep
}

func TestServiceReporter_DriversOfADay(t *testing.T) {
	rep := driverDayReport(t)
	pct := func(p float64) *float64 { return &p }

	require.Len(t, rep.Drivers, 3)
	asha, brian, chege := rep.Drivers[0], rep.Drivers[1], rep.Drivers[2]
	assert.Equal(t, []string{"Asha", "Brian", "Chege"}, []string{asha.DriverName, brian.DriverName, chege.DriverName}, "by name")
	assert.Equal(t, []int64{1, 2, 3}, []int64{asha.UserID, brian.UserID, chege.UserID})

	// T1 on time at its three stops, RE early at its three, 6B on time at the
	// two she reached, and 7F, which has no stop to judge.
	assert.Equal(t, 4, asha.TripsRun)
	assert.Equal(t, [4]int{5, 3, 0, 0}, [4]int{asha.StopsOnTime, asha.StopsEarly, asha.StopsLate, asha.StopsUnknown})
	assert.Equal(t, [3]int{2, 1, 0}, [3]int{asha.FirstStopsOnTime, asha.FirstStopsEarly, asha.FirstStopsLate}, "T1 and 6B on time, RE early, 7F not judged")
	assert.Equal(t, pct(62.5), asha.OnTimePercent, "5 of 8")
	assert.Equal(t, pct(0), asha.UnknownPercent)
	assert.Equal(t, []reporting.DriverRouteReport{
		{RouteID: "R1", TripsRun: 2, StopsOnTime: 3, StopsEarly: 3, FirstStopsOnTime: 1, FirstStopsEarly: 1},
		{RouteID: "R6", TripsRun: 1, StopsOnTime: 2, FirstStopsOnTime: 1},
		{RouteID: "R7", TripsRun: 1},
	}, asha.Routes, "in the order of the report's routes")

	// RL late at its first two stops and on time at the last; RG on time
	// with ST2 unknown.
	assert.Equal(t, 2, brian.TripsRun)
	assert.Equal(t, [4]int{3, 0, 2, 1}, [4]int{brian.StopsOnTime, brian.StopsEarly, brian.StopsLate, brian.StopsUnknown})
	assert.Equal(t, [3]int{1, 0, 1}, [3]int{brian.FirstStopsOnTime, brian.FirstStopsEarly, brian.FirstStopsLate})
	assert.Equal(t, pct(60), brian.OnTimePercent, "3 of the 5 known stops")
	assert.Equal(t, pct(16.7), brian.UnknownPercent, "1 of 6")

	// Only the last stop of 6B is his, and he never left its first.
	assert.Equal(t, 1, chege.TripsRun)
	assert.Equal(t, [4]int{0, 0, 1, 0}, [4]int{chege.StopsOnTime, chege.StopsEarly, chege.StopsLate, chege.StopsUnknown})
	assert.Equal(t, [3]int{0, 0, 0}, [3]int{chege.FirstStopsOnTime, chege.FirstStopsEarly, chege.FirstStopsLate})
	assert.Equal(t, pct(0), chege.OnTimePercent)

	// The trip itself is still judged on the first vehicle to pass each stop.
	b6 := reportertest.Trip(t, reportertest.Route(t, rep, "R6"), "6B")
	assert.Equal(t, [4]int{2, 0, 1, 0}, [4]int{b6.StopsOnTime, b6.StopsEarly, b6.StopsLate, b6.StopsUnknown})
	require.Len(t, b6.Runs, 2)
	assert.Equal(t, []int64{1, 3}, []int64{b6.Runs[0].UserID, b6.Runs[1].UserID})
}

// TestServiceReporter_DriversAddUpToTheRoutes: on a day with no trip run by
// two drivers, the drivers' stops are the routes' stops, a stop with no
// report included, and their trips are the runs.
func TestServiceReporter_DriversAddUpToTheRoutes(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)

	var routes, drivers [4]int
	runs, trips := 0, 0
	for _, route := range rep.Routes {
		routes[0] += route.StopsOnTime
		routes[1] += route.StopsEarly
		routes[2] += route.StopsLate
		routes[3] += route.StopsUnknown
		for _, trip := range route.Trips {
			require.LessOrEqual(t, len(trip.Runs), 1, "the fixture day shares no trip")
			runs += len(trip.Runs)
		}
	}
	for _, d := range rep.Drivers {
		drivers[0] += d.StopsOnTime
		drivers[1] += d.StopsEarly
		drivers[2] += d.StopsLate
		drivers[3] += d.StopsUnknown
		trips += d.TripsRun
	}
	assert.Equal(t, [4]int{18, 3, 2, 1}, routes)
	assert.Equal(t, routes, drivers)
	assert.Equal(t, 7, runs)
	assert.Equal(t, runs, trips)
	assert.Len(t, rep.Drivers, 7, "each fixture trip has a driver of its own")
}

// Two accounts can have one name. They stay two drivers, in the order of
// their user ids, so the list is the same each time it is worked out.
func TestServiceReporter_DriversOfOneName(t *testing.T) {
	ix := reportingtest.TimetableFixtureIndex(t)
	trips, trails := reportingtest.DriverTrips(t, ix, 1, reportingtest.DriverDayRuns)
	for i := range trips {
		trips[i].DriverName = "Sam"
	}
	store := &reportertest.Store{Trips: trips, Trails: trails}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)

	require.Len(t, rep.Drivers, 3)
	assert.Equal(t, []int64{1, 2, 3}, []int64{rep.Drivers[0].UserID, rep.Drivers[1].UserID, rep.Drivers[2].UserID})
	assert.Equal(t, 4, rep.Drivers[0].TripsRun, "each keeps their own runs")
}

func TestServiceReporter_NoDriversIsAnEmptyList(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow.AddDate(0, 0, 10))
	rep, err := r.Report(context.Background(), "2026-09-06")
	require.NoError(t, err)

	encoded, err := json.Marshal(rep)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &fields))
	assert.JSONEq(t, `[]`, string(fields["drivers"]), "no drivers is an empty list, not null")
}

// TestServiceReporter_DriverJSON pins the names a driver's row goes out
// under, which the page and the CSV of the driver report read.
func TestServiceReporter_DriverJSON(t *testing.T) {
	rep := driverDayReport(t)
	encoded, err := json.Marshal(rep.Drivers[2])
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"user_id": 3, "driver_name": "Chege", "trips_run": 1,
		"stops_on_time": 0, "stops_early": 0, "stops_late": 1, "stops_unknown": 0,
		"first_stops_on_time": 0, "first_stops_early": 0, "first_stops_late": 0,
		"on_time_percent": 0, "unknown_percent": 0,
		"routes": [{"route_id": "R6", "trips_run": 1,
			"stops_on_time": 0, "stops_early": 0, "stops_late": 1, "stops_unknown": 0,
			"first_stops_on_time": 0, "first_stops_early": 0, "first_stops_late": 0}]
	}`, string(encoded))
}
