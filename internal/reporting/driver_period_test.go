package reporting_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

func pct(p float64) *float64 { return &p }

// driverHours is one driver's day on one route.
func driverHours(userID int64, routeID string, hours ...reporting.DriverHourTotals) reporting.DriverDayTotals {
	return reporting.DriverDayTotals{UserID: userID, Routes: []reporting.DriverRouteDayTotals{{RouteID: routeID, Hours: hours}}}
}

func TestNewDriverPeriods_AddsADriverUpOverTheDays(t *testing.T) {
	r1 := reporting.RouteDayTotals{RouteID: "R1", ShortName: "1", LongName: "Straight"}
	r6 := reporting.RouteDayTotals{RouteID: "R6", ShortName: "6", LongName: "Peak by timetable"}
	days := []reporting.DayTotals{
		{Date: "2026-09-01", Routes: []reporting.RouteDayTotals{{RouteID: "R1", ShortName: "1", LongName: "Its old name"}, r6}, Drivers: []reporting.DriverDayTotals{
			driverHours(1, "R1", reporting.DriverHourTotals{Hour: 8, Trips: 1, Timetabled: 1, OnTime: 3, FirstOnTime: 1}),
			driverHours(2, "R1", reporting.DriverHourTotals{Hour: 8, Trips: 1, Timetabled: 1, Late: 3, FirstLate: 1}),
		}},
		{Date: "2026-09-02", Routes: []reporting.RouteDayTotals{r6, r1}, Drivers: []reporting.DriverDayTotals{
			{UserID: 1, Routes: []reporting.DriverRouteDayTotals{
				{RouteID: "R6", Hours: []reporting.DriverHourTotals{
					{Hour: 7, Trips: 1, Timetabled: 1, OnTime: 3, FirstOnTime: 1},
					{Hour: 9, Trips: 1, Timetabled: 1, OnTime: 2, Unknown: 1, FirstOnTime: 1},
				}},
				{RouteID: "R1", Hours: []reporting.DriverHourTotals{{Hour: 8, Trips: 1, Timetabled: 1, OnTime: 2, Early: 1, FirstEarly: 1}}},
			}},
		}},
	}

	// User 2 has no account any more.
	drivers := reporting.NewDriverPeriods(days, map[int64]string{1: "asha"})
	require.Len(t, drivers, 2)
	asha, gone := drivers[0], drivers[1]

	assert.Equal(t, int64(1), asha.UserID)
	assert.Equal(t, "asha", asha.DriverName)
	assert.Equal(t, 4, asha.TripsRun)
	assert.Equal(t, [4]int{10, 1, 0, 1}, [4]int{asha.StopsOnTime, asha.StopsEarly, asha.StopsLate, asha.StopsUnknown})
	assert.Equal(t, [3]int{3, 1, 0}, [3]int{asha.FirstStopsOnTime, asha.FirstStopsEarly, asha.FirstStopsLate})
	assert.Equal(t, pct(90.9), asha.OnTimePercent, "10 of the 11 known stops")
	assert.Equal(t, pct(9.1), asha.EarlyPercent)
	assert.Equal(t, pct(0), asha.LatePercent)
	assert.Equal(t, pct(8.3), asha.UnknownPercent, "1 of 12")
	assert.Equal(t, []reporting.DriverRoutePeriod{
		{RouteID: "R6", ShortName: "6", LongName: "Peak by timetable", TripsRun: 2, StopsOnTime: 5, StopsUnknown: 1, FirstStopsOnTime: 2, OnTimePercent: pct(100),
			Comparison: reporting.DriverComparison{Status: reporting.DriverNoOthers}},
		{RouteID: "R1", ShortName: "1", LongName: "Straight", TripsRun: 2, StopsOnTime: 5, StopsEarly: 1, FirstStopsOnTime: 1, FirstStopsEarly: 1, OnTimePercent: pct(83.3),
			Comparison: reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 2, Stops: 6, OthersStops: 3}},
	}, asha.Routes, "in the newest day's order, named as the newest day named them")
	assert.Equal(t, reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 2, Stops: 6, OthersStops: 3}, asha.Comparison)
	assert.Equal(t, []reporting.DriverDayPeriod{
		{Date: "2026-09-01", TripsRun: 1, StopsOnTime: 3, OnTimePercent: pct(100)},
		{Date: "2026-09-02", TripsRun: 3, StopsOnTime: 7, StopsEarly: 1, StopsUnknown: 1, OnTimePercent: pct(87.5)},
	}, asha.Days)

	assert.Equal(t, "Driver 2", gone.DriverName, "an account that is gone is named by its id")
	assert.Equal(t, [4]int{0, 0, 3, 0}, [4]int{gone.StopsOnTime, gone.StopsEarly, gone.StopsLate, gone.StopsUnknown})
	assert.Equal(t, pct(0), gone.OnTimePercent)
	assert.Equal(t, pct(100), gone.LatePercent)
	assert.Equal(t, []reporting.DriverDayPeriod{
		{Date: "2026-09-01", TripsRun: 1, StopsLate: 3, OnTimePercent: pct(0)},
		{Date: "2026-09-02"},
	}, gone.Days, "every day of the period, driven or not")
}

func TestNewDriverPeriods_Order(t *testing.T) {
	day := reporting.DayTotals{Date: "2026-09-02", Drivers: []reporting.DriverDayTotals{
		driverHours(4, "R1", reporting.DriverHourTotals{Hour: 8, Trips: 1, Timetabled: 1}),
		driverHours(3, "R1", reporting.DriverHourTotals{Hour: 8, Trips: 1, Timetabled: 1}),
		driverHours(2, "R1", reporting.DriverHourTotals{Hour: 8, Trips: 1, Timetabled: 1}),
		driverHours(1, "R1", reporting.DriverHourTotals{Hour: 8, Trips: 1, Timetabled: 1}),
	}}
	drivers := reporting.NewDriverPeriods([]reporting.DayTotals{day}, map[int64]string{1: "Zawadi", 2: "brian", 3: "Asha", 4: "Asha"})

	ids := make([]int64, 0, len(drivers))
	for _, d := range drivers {
		ids = append(ids, d.UserID)
	}
	assert.Equal(t, []int64{3, 4, 2, 1}, ids, "by name whatever its case, two of one name by user id")
	assert.Nil(t, drivers[0].OnTimePercent, "no stop judged")
	assert.NotNil(t, drivers[0].Routes)
}

func TestNewDriverPeriods_NoDrivers(t *testing.T) {
	drivers := reporting.NewDriverPeriods([]reporting.DayTotals{{Date: "2026-09-02"}}, nil)
	assert.NotNil(t, drivers, "no drivers is an empty list, not null")
	assert.Empty(t, drivers)
}

// TestServiceReporter_DriverPeriodFromTheTrails runs the whole way: two days
// driven, each added up and then the two together, the drivers named by
// their accounts now.
func TestServiceReporter_DriverPeriodFromTheTrails(t *testing.T) {
	ix := reportingtest.TimetableFixtureIndex(t)
	runs := append([]reportingtest.DriverRun{}, reportingtest.DriverDayRuns...)
	for _, run := range reportingtest.DriverDayRuns {
		if run.UserID == 2 {
			run.Day = 1
			runs = append(runs, run)
		}
	}
	trips, trails := reportingtest.DriverTrips(t, ix, 1, runs)
	store := &reportertest.Store{Trips: trips, Trails: trails, Names: map[int64]string{1: "Asha Mwangi", 2: "Brian", 3: "Chege"}}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })

	days := make([]reporting.DayTotals, 0, 2)
	for _, date := range []string{"2026-09-02", "2026-09-03"} {
		rep, err := r.Report(context.Background(), date)
		require.NoError(t, err)
		days = append(days, reporting.NewDayTotals(rep, reportertest.Settings))
	}
	names, err := r.DriverNames(context.Background(), days)
	require.NoError(t, err)
	assert.Equal(t, store.Names, names)

	drivers := reporting.NewDriverPeriods(days, names)
	require.Len(t, drivers, 3)
	assert.Equal(t, "Asha Mwangi", drivers[0].DriverName, "the account's name now, not the one her trips were read with")
	brian := drivers[1]
	assert.Equal(t, 4, brian.TripsRun, "RL and RG on both days")
	assert.Equal(t, [4]int{6, 0, 4, 2}, [4]int{brian.StopsOnTime, brian.StopsEarly, brian.StopsLate, brian.StopsUnknown})
	assert.Equal(t, [3]int{2, 0, 2}, [3]int{brian.FirstStopsOnTime, brian.FirstStopsEarly, brian.FirstStopsLate})
	require.Len(t, brian.Days, 2)
	assert.Equal(t, brian.Days[0].StopsOnTime, brian.Days[1].StopsOnTime)
}

func TestServiceReporter_DriverNames(t *testing.T) {
	store := &reportertest.Store{NamesErr: errors.New("database is away")}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return nil }, reportertest.Settings)

	names, err := r.DriverNames(context.Background(), []reporting.DayTotals{{Date: "2026-09-02"}})
	require.NoError(t, err, "with no driver there is nothing to read")
	assert.Empty(t, names)

	_, err = r.DriverNames(context.Background(), []reporting.DayTotals{{Drivers: []reporting.DriverDayTotals{{UserID: 1}}}})
	assert.ErrorIs(t, err, store.NamesErr)
}
