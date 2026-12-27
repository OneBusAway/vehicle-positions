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
	return driverReportOf(t, reportingtest.DriverDayRuns)
}

// driverReportOf is the report of ReportDay with runs driven on it.
func driverReportOf(t *testing.T, runs []reportingtest.DriverRun) *reporting.ServiceReport {
	t.Helper()
	ix := reportingtest.TimetableFixtureIndex(t)
	trips, trails := reportingtest.DriverTrips(t, ix, 1, runs)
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

// TestServiceReporter_ATripStartedAgainIsOneTripRun: Asha ends 6B past ST2
// and starts it again, two driver trips of one scheduled trip. She ran one
// trip, as the route did, and with nobody else on it she has the trip's
// stops, which the day's totals keep once. Both runs are still listed.
func TestServiceReporter_ATripStartedAgainIsOneTripRun(t *testing.T) {
	rep := driverReportOf(t, []reportingtest.DriverRun{
		{UserID: 1, TripID: "6B", Legs: func(*rider.TripInfo) []reportingtest.ReportLeg {
			return []reportingtest.ReportLeg{
				{At: reportingtest.HMS(6, 57, 0), Along: 0}, {At: reportingtest.HMS(7, 0, 0), Along: 0},
				{At: reportingtest.HMS(7, 1, 40), Along: 500}, {At: reportingtest.HMS(7, 5, 0), Along: 500}, {At: reportingtest.HMS(7, 5, 40), Along: 700},
			}
		}},
		{UserID: 1, TripID: "6B", Legs: func(trip *rider.TripInfo) []reportingtest.ReportLeg {
			return []reportingtest.ReportLeg{
				{At: reportingtest.HMS(7, 20, 0), Along: 650}, {At: reportingtest.HMS(7, 21, 10), Along: trip.Shape.Length}, {At: reportingtest.HMS(7, 23, 0), Along: trip.Shape.Length},
			}
		}},
	})

	r6 := reportertest.Route(t, rep, "R6")
	assert.Equal(t, 1, r6.TripsRun)
	b6 := reportertest.Trip(t, r6, "6B")
	require.Len(t, b6.Runs, 2)
	assert.Equal(t, [4]int{2, 0, 1, 0}, [4]int{b6.StopsOnTime, b6.StopsEarly, b6.StopsLate, b6.StopsUnknown})
	// The two are judged together and the figures are on her first run.
	first, again := b6.Runs[0], b6.Runs[1]
	assert.Equal(t, [4]int{2, 0, 1, 0}, [4]int{first.StopsOnTime, first.StopsEarly, first.StopsLate, first.StopsUnknown})
	assert.Equal(t, b6.DepartureDeviationS, first.DepartureDeviationS)
	assert.Equal(t, b6.ArrivalDeviationS, first.ArrivalDeviationS)
	require.NotNil(t, first.ArrivalDeviationS, "the last stop was reached on the second run")
	assert.Equal(t, [4]int{}, [4]int{again.StopsOnTime, again.StopsEarly, again.StopsLate, again.StopsUnknown})
	assert.Nil(t, again.DepartureDeviationS)
	assert.Nil(t, again.ArrivalDeviationS)

	require.Len(t, rep.Drivers, 1)
	asha := rep.Drivers[0]
	assert.Equal(t, 1, asha.TripsRun)
	assert.Equal(t, [4]int{2, 0, 1, 0}, [4]int{asha.StopsOnTime, asha.StopsEarly, asha.StopsLate, asha.StopsUnknown})
	assert.Equal(t, [3]int{1, 0, 0}, [3]int{asha.FirstStopsOnTime, asha.FirstStopsEarly, asha.FirstStopsLate})
	assert.Equal(t, []reporting.DriverRouteReport{{RouteID: "R6", TripsRun: 1, StopsOnTime: 2, StopsLate: 1, FirstStopsOnTime: 1}}, asha.Routes)

	assert.Equal(t, []reporting.DriverDayTotals{{UserID: 1, Routes: []reporting.DriverRouteDayTotals{
		{RouteID: "R6", Hours: []reporting.DriverHourTotals{{Hour: 7, Trips: 1, Timetabled: 1, OnTime: 2, Late: 1, FirstOnTime: 1}}},
	}}}, reporting.NewDayTotals(rep, reportertest.Settings).Drivers)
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

// TestNewDayTotals_Drivers: a day's totals keep each driver's runs by route
// and by the hour their trips are scheduled to leave in, which is the hour
// the route's own totals count the trip in, and by user id alone.
func TestNewDayTotals_Drivers(t *testing.T) {
	totals := reporting.NewDayTotals(driverDayReport(t), reportertest.Settings)

	assert.Equal(t, reporting.DayTotalsVersion, totals.Version)
	assert.Equal(t, []reporting.DriverDayTotals{
		{UserID: 1, Routes: []reporting.DriverRouteDayTotals{
			{RouteID: "R1", Hours: []reporting.DriverHourTotals{
				{Hour: 8, Trips: 1, Timetabled: 1, OnTime: 3, FirstOnTime: 1},
				{Hour: 9, Trips: 1, Timetabled: 1, Early: 3, FirstEarly: 1},
			}},
			{RouteID: "R6", Hours: []reporting.DriverHourTotals{{Hour: 7, Trips: 1, Timetabled: 1, OnTime: 2, FirstOnTime: 1}}},
			// 7F is in frequencies.txt: counted in the hour she started it,
			// 08:19, with no stop judged, and not as a timetabled trip.
			{RouteID: "R7", Hours: []reporting.DriverHourTotals{{Hour: 8, Trips: 1}}},
		}},
		{UserID: 2, Routes: []reporting.DriverRouteDayTotals{
			{RouteID: "R1", Hours: []reporting.DriverHourTotals{
				{Hour: 11, Trips: 1, Timetabled: 1, OnTime: 1, Late: 2, FirstLate: 1},
				{Hour: 13, Trips: 1, Timetabled: 1, OnTime: 2, Unknown: 1, FirstOnTime: 1},
			}},
		}},
		{UserID: 3, Routes: []reporting.DriverRouteDayTotals{
			{RouteID: "R6", Hours: []reporting.DriverHourTotals{{Hour: 7, Trips: 1, Timetabled: 1, Late: 1}}},
		}},
	}, totals.Drivers)

	encoded, err := json.Marshal(totals.Drivers[2])
	require.NoError(t, err)
	assert.JSONEq(t, `{"user_id": 3, "routes": [{"route_id": "R6", "hours": [
		{"hour": 7, "trips": 1, "timetabled": 1, "on_time": 0, "early": 0, "late": 1, "unknown": 0,
		 "first_on_time": 0, "first_early": 0, "first_late": 0}]}]}`, string(encoded), "no name is kept")
}

// TestNewDayTotals_DriversAfterMidnight: a trip that leaves after midnight
// counts for its driver in an hour past 23, as it does for its route.
func TestNewDayTotals_DriversAfterMidnight(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	totals := reporting.NewDayTotals(rep, reportertest.Settings)

	// RM, the fifth fixture run and so user 5's, leaves at 24:10.
	for _, d := range totals.Drivers {
		if d.UserID == 5 {
			assert.Equal(t, []reporting.DriverRouteDayTotals{
				{RouteID: "R1", Hours: []reporting.DriverHourTotals{{Hour: 24, Trips: 1, Timetabled: 1, OnTime: 3, FirstOnTime: 1}}},
			}, d.Routes)
			return
		}
	}
	t.Fatal("user 5 is not in the day's totals")
}

// TestServiceReporter_ADayKeptBeforeDriversIsWorkedOutAgain: a day kept by a
// server that did not add up drivers, version 4, is not read as kept. It is
// worked out again from its trails and kept with its drivers. The pruner
// deletes a kept day on the cutoff it deletes trails on, which retention's
// TestLocationPruner_PrunesServiceDaysAtTheSameCutoff pins, so every kept
// day still has the trails to work it out from.
func TestServiceReporter_ADayKeptBeforeDriversIsWorkedOutAgain(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	_, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	r.WaitForSaves()
	want := store.Days["2026-09-02"].Totals
	require.Len(t, want.Drivers, 7)

	old := store.Days["2026-09-02"]
	old.Totals.Version, old.Totals.Drivers = 4, nil
	store.Days["2026-09-02"] = old
	reads, saves := store.Reads, store.Saves

	again := reporting.NewServiceReporter(store, r.Index, reportertest.Settings)
	again.SetClock(r.Now)
	days, err := again.StoredDays(context.Background(), reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	assert.Empty(t, days, "a day kept before drivers is not read as kept")

	_, err = again.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	again.WaitForSaves()
	assert.Equal(t, reads+1, store.Reads, "worked out again")
	assert.Equal(t, saves+1, store.Saves, "and kept again")
	assert.Equal(t, want, store.Days["2026-09-02"].Totals, "with its drivers")
}

// TestServiceReporter_ADayPastRetentionIsNotWorkedOutAgain: a version 4 day
// from before the pruner's cutoff has no trails left to work it out from.
// It is not read as kept, and warming does not keep it again as a day that
// nobody drove.
func TestServiceReporter_ADayPastRetentionIsNotWorkedOutAgain(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	// The cutoff is 12:00 on 15 August, as in
	// TestServiceReporter_WarmStopsAtTheRetentionCutoff.
	r.SetRetention(20 * 24 * time.Hour)
	gone := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	old := reporting.StoredServiceDay{
		Date: gone, OnTimeEarly: reportertest.Settings.OnTimeEarly, OnTimeLate: reportertest.Settings.OnTimeLate,
		Totals: reporting.DayTotals{Version: 4, Routes: make([]reporting.RouteDayTotals, 0), Arrivals: make([]reporting.ArrivalMinute, 0)},
	}
	require.NoError(t, store.SaveServiceDay(context.Background(), old))

	require.NoError(t, r.Warm(context.Background()))
	r.WaitForSaves()
	assert.Equal(t, 4, store.Days["2026-08-10"].Totals.Version, "left for the pruner, not saved again with no drivers")
	days, err := r.StoredDays(context.Background(), gone, gone)
	require.NoError(t, err)
	assert.Empty(t, days)
}

// TestServiceReporter_RunsAreJudgedOnTheirOwn: each run says how its own
// vehicle did, which for a trip two drivers ran is not what the trip says,
// and a driver's totals are their runs added up.
func TestServiceReporter_RunsAreJudgedOnTheirOwn(t *testing.T) {
	rep := driverDayReport(t)

	b6 := reportertest.Trip(t, reportertest.Route(t, rep, "R6"), "6B")
	require.Len(t, b6.Runs, 2)
	asha, chege := b6.Runs[0], b6.Runs[1]
	assert.Equal(t, [4]int{2, 0, 0, 0}, [4]int{asha.StopsOnTime, asha.StopsEarly, asha.StopsLate, asha.StopsUnknown}, "the two stops she reached")
	assert.Equal(t, b6.DepartureDeviationS, asha.DepartureDeviationS, "she left the first stop")
	require.NotNil(t, asha.DepartureDeviationS)
	assert.Nil(t, asha.ArrivalDeviationS, "and never reached the last")
	assert.Equal(t, [4]int{0, 0, 1, 0}, [4]int{chege.StopsOnTime, chege.StopsEarly, chege.StopsLate, chege.StopsUnknown}, "only the last stop is his")
	assert.Nil(t, chege.DepartureDeviationS)
	assert.Equal(t, b6.ArrivalDeviationS, chege.ArrivalDeviationS)
	require.NotNil(t, chege.ArrivalDeviationS)

	f7 := reportertest.Trip(t, reportertest.Route(t, rep, "R7"), "7F")
	require.Len(t, f7.Runs, 1)
	assert.Equal(t, reporting.TripRun{ID: f7.Runs[0].ID, VehicleID: f7.Runs[0].VehicleID, VehicleLabel: f7.Runs[0].VehicleLabel, UserID: 1, DriverName: "Asha"},
		f7.Runs[0], "a trip in frequencies.txt is not judged")

	stops, trips := map[int64][4]int{}, map[int64]int{}
	for _, route := range rep.Routes {
		for _, trip := range route.Trips {
			for _, run := range trip.Runs {
				sum := stops[run.UserID]
				for i, n := range [4]int{run.StopsOnTime, run.StopsEarly, run.StopsLate, run.StopsUnknown} {
					sum[i] += n
				}
				stops[run.UserID] = sum
				trips[run.UserID]++
			}
		}
	}
	require.NotEmpty(t, rep.Drivers)
	for _, d := range rep.Drivers {
		assert.Equal(t, [4]int{d.StopsOnTime, d.StopsEarly, d.StopsLate, d.StopsUnknown}, stops[d.UserID], d.DriverName)
		assert.Equal(t, d.TripsRun, trips[d.UserID], d.DriverName)
	}
}
