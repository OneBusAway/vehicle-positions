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

// driverReport is the driver report of the DriverMonthRuns reporter.
func driverReport(t *testing.T, date string, days int) *reporting.DriverPeriodReport {
	t.Helper()
	r, _, _ := reportertest.NewDriverReporter(t)
	rep, err := r.DriverReport(context.Background(), date, days, nil)
	require.NoError(t, err)
	return rep
}

// TestServiceReporter_DriverReportOverFourWeeks runs the whole way, from
// 102 driver trips and their trails to each driver beside the others.
func TestServiceReporter_DriverReportOverFourWeeks(t *testing.T) {
	rep := driverReport(t, "", 28)

	assert.Equal(t, "2026-08-07", rep.FirstDate)
	assert.Equal(t, "2026-09-03", rep.Date, "yesterday when no date is asked for")
	assert.Equal(t, 28, rep.Days)
	assert.Equal(t, "America/Los_Angeles", rep.Timezone)
	assert.Equal(t, [2]int{60, 300}, [2]int{rep.OnTimeEarlyS, rep.OnTimeLateS})
	require.Len(t, rep.Drivers, 4)
	asha, brian, chege, dalia := rep.Drivers[0], rep.Drivers[1], rep.Drivers[2], rep.Drivers[3]

	assert.Equal(t, "Asha", asha.DriverName)
	assert.Equal(t, 40, asha.TripsRun)
	assert.Equal(t, [4]int{120, 0, 0, 0}, [4]int{asha.StopsOnTime, asha.StopsEarly, asha.StopsLate, asha.StopsUnknown})
	assert.Equal(t, [3]int{40, 0, 0}, [3]int{asha.FirstStopsOnTime, asha.FirstStopsEarly, asha.FirstStopsLate})
	assert.Equal(t, reporting.DriverComparison{
		Status: reporting.DriverCompared, Trips: 40, Stops: 120, OthersStops: 180,
		OnTimePercent: pct(100), OthersOnTimePercent: pct(66.7), DifferencePoints: pct(33.3),
	}, asha.Comparison)
	require.Len(t, asha.Days, 28)
	assert.Equal(t, "2026-08-07", asha.Days[0].Date)
	assert.Equal(t, 2, asha.Days[0].TripsRun)
	assert.Equal(t, pct(66.7), asha.Days[0].OthersOnTimePercent)
	assert.Zero(t, asha.Days[1].TripsRun, "8 August is a Saturday")
	assert.Nil(t, asha.Days[1].OthersOnTimePercent)

	assert.Equal(t, [4]int{80, 40, 0, 0}, [4]int{brian.StopsOnTime, brian.StopsEarly, brian.StopsLate, brian.StopsUnknown})
	assert.Equal(t, [3]int{0, 40, 0}, [3]int{brian.FirstStopsOnTime, brian.FirstStopsEarly, brian.FirstStopsLate})
	assert.Equal(t, reporting.DriverComparison{
		Status: reporting.DriverCompared, Trips: 40, Stops: 120, OthersStops: 180,
		OnTimePercent: pct(66.7), OthersOnTimePercent: pct(88.9), DifferencePoints: pct(-22.2), Marked: true,
	}, brian.Comparison)

	assert.Equal(t, [3]int{0, 0, 20}, [3]int{chege.FirstStopsOnTime, chege.FirstStopsEarly, chege.FirstStopsLate})
	assert.Equal(t, reporting.DriverComparison{
		Status: reporting.DriverCompared, Trips: 20, Stops: 60, OthersStops: 240,
		OnTimePercent: pct(66.7), OthersOnTimePercent: pct(83.3), DifferencePoints: pct(-16.6),
	}, chege.Comparison, "as far below, but over 20 trips: not marked")

	assert.Equal(t, 2, dalia.TripsRun)
	assert.Equal(t, 3, dalia.StopsOnTime, "T1's stops; her run of 7F has none judged")
	assert.Equal(t, reporting.DriverComparison{Status: reporting.DriverNoOthers}, dalia.Comparison)
	require.Len(t, dalia.Routes, 2)
	assert.Equal(t, reporting.DriverNothingJudged, dalia.Routes[1].Comparison.Status)
}

// TestServiceReporter_DriverReportOverAWeekAndADay: the same drivers over
// shorter periods have too little to compare.
func TestServiceReporter_DriverReportOverAWeekAndADay(t *testing.T) {
	week := driverReport(t, "2026-09-03", 7)
	assert.Equal(t, "2026-08-28", week.FirstDate)
	require.Len(t, week.Drivers, 4)
	assert.Equal(t, reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 10, Stops: 30, OthersStops: 45}, week.Drivers[0].Comparison)
	assert.Equal(t, pct(100), week.Drivers[0].OnTimePercent, "her own share is shown all the same")

	day := driverReport(t, "2026-09-01", 1)
	assert.Equal(t, "2026-09-01", day.FirstDate)
	require.Len(t, day.Drivers, 3, "Dalia did not drive on the 1st")
	assert.Equal(t, 2, day.Drivers[0].TripsRun)

	weekend := driverReport(t, "2026-08-30", 1)
	assert.NotNil(t, weekend.Drivers)
	assert.Empty(t, weekend.Drivers)
}

func TestServiceReporter_DriverReportErrors(t *testing.T) {
	ctx := context.Background()
	r, store, _ := reportertest.NewDriverReporter(t)

	for _, days := range []int{0, -7, 2, 14, 56} {
		_, err := r.DriverReport(ctx, "2026-09-03", days, nil)
		assert.ErrorIs(t, err, reporting.ErrBadReportDays, "%d days", days)
	}
	assert.Zero(t, store.Reads, "nothing is read for a period that is refused")

	_, err := r.DriverReport(ctx, "3 September", 7, nil)
	assert.ErrorIs(t, err, reporting.ErrBadReportDate)

	none := reporting.NewServiceReporter(store, func() *rider.Index { return nil }, reportertest.Settings)
	_, err = none.DriverReport(ctx, "2026-09-03", 7, nil)
	assert.ErrorIs(t, err, reporting.ErrNoSchedule)

	store.NamesErr = errors.New("database is away")
	_, err = r.DriverReport(ctx, "2026-09-03", 7, nil)
	assert.ErrorIs(t, err, store.NamesErr)
}
