package store_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

func TestStore_ListTripsStartedBetween(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	driver := storetest.SetupTripUser(t, store, "Report Driver", "report-driver@test.com", "bus-report-1", "Bus Report 1")
	from := time.Date(2026, 9, 2, 7, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	ended := from.Add(2 * time.Hour)

	storetest.InsertReportTrip(t, store, driver, "bus-report-1", "R1", "BEFORE", from.Add(-time.Second), &ended)
	first := storetest.InsertReportTrip(t, store, driver, "bus-report-1", "R1", "AT_FROM", from, &ended)
	tie := storetest.InsertReportTrip(t, store, driver, "bus-report-1", "R1", "AT_FROM_TOO", from, &ended)
	storetest.InsertReportTrip(t, store, driver, "bus-report-1", "R1", "", from.Add(time.Hour), &ended)
	last := storetest.InsertReportTrip(t, store, driver, "bus-report-1", "R1", "BEFORE_TO", to.Add(-time.Second), nil)
	storetest.InsertReportTrip(t, store, driver, "bus-report-1", "R1", "AT_TO", to, &ended)

	trips, err := store.ListTripsStartedBetween(ctx, from, to)
	require.NoError(t, err)
	require.Len(t, trips, 3, "from is in the window, to is not, and a trip with no GTFS trip is left out")
	assert.Equal(t, []int64{first, tie, last}, []int64{trips[0].ID, trips[1].ID, trips[2].ID}, "oldest first, ties by id")

	assert.Equal(t, "AT_FROM", trips[0].GtfsTripID)
	assert.Equal(t, "bus-report-1", trips[0].VehicleID)
	assert.Equal(t, "Bus Report 1", trips[0].VehicleLabel)
	assert.Equal(t, driver, trips[0].UserID)
	assert.Equal(t, "Report Driver", trips[0].DriverName)
	assert.Equal(t, "R1", trips[0].RouteID)
	assert.True(t, from.Equal(trips[0].StartTime))
	require.NotNil(t, trips[0].EndTime)
	assert.True(t, ended.Equal(*trips[0].EndTime))
	assert.Equal(t, "completed", trips[0].Status)
	assert.Nil(t, trips[2].EndTime, "a trip still running has no end")
	assert.Equal(t, "active", trips[2].Status)

	none, err := store.ListTripsStartedBetween(ctx, to.Add(time.Hour), to.Add(2*time.Hour))
	require.NoError(t, err)
	assert.NotNil(t, none)
	assert.Empty(t, none)
}

// clearKeptReportDay removes the totals kept for the fixture day, now and when
// the test ends. A kept day is not saved again, so a test that checks what
// its own report kept must start with the day not kept.
func clearKeptReportDay(t *testing.T, store *Store) {
	t.Helper()
	clear := func() {
		_, err := store.Pool().Exec(context.Background(), `DELETE FROM service_day_totals WHERE service_date = $1`, reportingtest.ReportDay)
		require.NoError(t, err)
	}
	clear()
	t.Cleanup(clear)
}

// TestServiceReporter_ReadsTheFixtureDayFromTheStore stores the fixture day,
// each run's points received a second after the phone took them, and checks
// the report worked out from the database is the one worked out from memory:
// the trips are read around the day and each trail is the one the Trips
// page's View trail draws.
func TestServiceReporter_ReadsTheFixtureDayFromTheStore(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	clearKeptReportDay(t, store)
	ctx := context.Background()

	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	trips, trails = renumbered(t, store, trips, trails, storetest.StoreReportDay(t, store, trips, trails))

	memory := reporting.NewServiceReporter(&reportertest.Store{Trips: trips, Trails: trails}, func() *rider.Index { return ix }, reportertest.Settings)
	want, err := memory.Report(ctx, "2026-09-02")
	require.NoError(t, err)
	fromStore := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	got, err := fromStore.Report(ctx, "2026-09-02")
	require.NoError(t, err)

	require.NotZero(t, want.Routes[1].TripsRun)
	assertSameReport(t, want, got)

	// The day is long settled, so its totals were kept, and read back the
	// same through service_day_totals.
	fromStore.WaitForSaves()
	kept, err := store.ListServiceDays(ctx, reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	require.Len(t, kept, 1)
	assert.Equal(t, reporting.NewDayTotals(want, reportertest.Settings), kept[0].Totals)
}

// TestServiceReporter_ReadsTheHeadwayGapsFromTheStore: route 5's gaps are
// the same worked out from the database, where a trip's end time and its
// trail come from their own tables, as from memory, down to each run its
// day lists, and so are the gap totals kept through service_day_totals.
func TestServiceReporter_ReadsTheHeadwayGapsFromTheStore(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	clearKeptReportDay(t, store)
	ctx := context.Background()

	ix := reportingtest.GapFixtureIndex(t)
	trips, trails := reportingtest.GapFixtureTrips(t, ix)
	trips, trails = renumbered(t, store, trips, trails, storetest.StoreReportDay(t, store, trips, trails))

	memory := reporting.NewServiceReporter(&reportertest.Store{Trips: trips, Trails: trails}, func() *rider.Index { return ix }, reportertest.Settings)
	want, err := memory.Report(ctx, "2026-09-02")
	require.NoError(t, err)
	fromStore := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	got, err := fromStore.Report(ctx, "2026-09-02")
	require.NoError(t, err)

	assert.Contains(t, reportertest.RouteGapsJSON(t, reportertest.Route(t, got, "R5")), `"gaps_judged":13`)
	assertSameReport(t, want, got)

	fromStore.WaitForSaves()
	kept, err := store.ListServiceDays(ctx, reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	require.Len(t, kept, 1)
	assert.Equal(t, reporting.NewDayTotals(want, reportertest.Settings), kept[0].Totals)
	encoded, err := json.Marshal(kept[0].Totals)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"gap_ratios":[{"tenth":2,"gaps":5}`)
}

// TestServiceReporter_DriverReportFromTheStore: four weeks of drivers read
// through the real queries make the driver report they make from memory;
// the same again once every day is read back from service_day_totals; and a
// driver renamed since is named as their account is now.
func TestServiceReporter_DriverReportFromTheStore(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()
	first, last := reportingtest.ReportDay.AddDate(0, 0, -26), reportingtest.ReportDay.AddDate(0, 0, 1)
	clearKept := func() {
		_, err := store.Pool().Exec(ctx, `DELETE FROM service_day_totals WHERE service_date BETWEEN $1 AND $2`, first, last)
		require.NoError(t, err)
	}
	clearKept()
	t.Cleanup(clearKept)

	ix := reportingtest.TimetableFixtureIndex(t)
	trips, trails := reportingtest.DriverTrips(t, ix, 1, reportingtest.DriverMonthRuns())
	trips, trails = renumbered(t, store, trips, trails, storetest.StoreReportDay(t, store, trips, trails))

	memory := reporting.NewServiceReporter(&reportertest.Store{Trips: trips, Trails: trails}, func() *rider.Index { return ix }, reportertest.Settings)
	want, err := memory.DriverReport(ctx, "2026-09-03", 28, nil)
	require.NoError(t, err)
	require.Len(t, want.Drivers, 4)
	require.Equal(t, reporting.DriverCompared, want.Drivers[0].Comparison.Status)

	fromStore := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	got, err := fromStore.DriverReport(ctx, "2026-09-03", 28, nil)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	// Every day is long settled, so its totals are kept; a reporter that
	// has worked nothing out reads them all back.
	fromStore.WaitForSaves()
	kept, err := store.ListServiceDays(ctx, first, last)
	require.NoError(t, err)
	require.Len(t, kept, 28)
	again := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	got, err = again.DriverReport(ctx, "2026-09-03", 28, func(context.Context, time.Time) (*reporting.ServiceReport, error) {
		require.FailNow(t, "a kept day was worked out again")
		return nil, nil
	})
	require.NoError(t, err)
	assert.Equal(t, want, got)

	_, err = store.Pool().Exec(ctx, `UPDATE users SET name = 'Zawadi' WHERE id = $1`, want.Drivers[0].UserID)
	require.NoError(t, err)
	got, err = again.DriverReport(ctx, "2026-09-03", 28, nil)
	require.NoError(t, err)
	require.Len(t, got.Drivers, 4)
	assert.Equal(t, "Zawadi", got.Drivers[3].DriverName, "renamed, and so last in the order of names")
	assert.Equal(t, want.Drivers[0].Comparison, got.Drivers[3].Comparison)
}

// renumbered is trips and their trails under the ids the database gave them
// and their drivers (StoreReportDay), which numbers both its own way. A
// report worked out from them in memory then names each run and its driver
// as the one from the database does.
func renumbered(t *testing.T, store *Store, trips []model.TripSummary, trails map[int64][]model.LocationPoint, ids map[int64]int64) ([]model.TripSummary, map[int64][]model.LocationPoint) {
	t.Helper()
	outTrips := make([]model.TripSummary, 0, len(trips))
	outTrails := make(map[int64][]model.LocationPoint, len(trails))
	for _, tr := range trips {
		outTrails[ids[tr.ID]] = trails[tr.ID]
		tr.ID = ids[tr.ID]
		require.NoError(t, store.Pool().QueryRow(context.Background(), `SELECT user_id FROM trips WHERE id = $1`, tr.ID).Scan(&tr.UserID))
		outTrips = append(outTrips, tr)
	}
	return outTrips, outTrails
}

// assertSameReport holds a report worked out from the database to the one
// worked out from memory, route by route and then its drivers.
func assertSameReport(t *testing.T, want, got *reporting.ServiceReport) {
	t.Helper()
	require.Len(t, got.Routes, len(want.Routes))
	for i := range want.Routes {
		wantRoute, gotRoute := want.Routes[i], got.Routes[i]
		require.Len(t, gotRoute.Trips, len(wantRoute.Trips))
		for j := range wantRoute.Trips {
			require.Len(t, gotRoute.Trips[j].Runs, len(wantRoute.Trips[j].Runs))
		}
		assert.Equal(t, wantRoute, gotRoute, "route %s", wantRoute.RouteID)
	}
	assert.Equal(t, want.Drivers, got.Drivers)
}
