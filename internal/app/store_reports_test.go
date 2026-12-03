package app

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// insertReportTrip stores a trip with the start and end given, as a driver
// starting and ending it then would have.
func insertReportTrip(t *testing.T, store *Store, userID int64, vehicleID, routeID, gtfsTripID string, start time.Time, end *time.Time) int64 {
	t.Helper()
	status := "completed"
	if end == nil {
		status = "active"
	}
	var id int64
	err := store.Pool().QueryRow(context.Background(),
		`INSERT INTO trips (user_id, vehicle_id, route_id, gtfs_trip_id, start_time, end_time, status)
		 VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		userID, vehicleID, routeID, gtfsTripID, start, end, status).Scan(&id)
	require.NoError(t, err)
	return id
}

func TestStore_ListTripsStartedBetween(t *testing.T) {
	store := newTestStore(t)
	clearTripTestData(t, store)
	t.Cleanup(func() { clearTripTestData(t, store) })
	ctx := context.Background()

	driver := setupTripUser(t, store, "Report Driver", "report-driver@test.com", "bus-report-1", "Bus Report 1")
	from := time.Date(2026, 9, 2, 7, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	ended := from.Add(2 * time.Hour)

	insertReportTrip(t, store, driver, "bus-report-1", "R1", "BEFORE", from.Add(-time.Second), &ended)
	first := insertReportTrip(t, store, driver, "bus-report-1", "R1", "AT_FROM", from, &ended)
	tie := insertReportTrip(t, store, driver, "bus-report-1", "R1", "AT_FROM_TOO", from, &ended)
	insertReportTrip(t, store, driver, "bus-report-1", "R1", "", from.Add(time.Hour), &ended)
	last := insertReportTrip(t, store, driver, "bus-report-1", "R1", "BEFORE_TO", to.Add(-time.Second), nil)
	insertReportTrip(t, store, driver, "bus-report-1", "R1", "AT_TO", to, &ended)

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
	store := newTestStore(t)
	clearTripTestData(t, store)
	t.Cleanup(func() { clearTripTestData(t, store) })
	clearKeptReportDay(t, store)
	ctx := context.Background()

	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	trips, trails = renumbered(trips, trails, storeReportDay(t, store, trips, trails))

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
	store := newTestStore(t)
	clearTripTestData(t, store)
	t.Cleanup(func() { clearTripTestData(t, store) })
	clearKeptReportDay(t, store)
	ctx := context.Background()

	ix := reportingtest.GapFixtureIndex(t)
	trips, trails := reportingtest.GapFixtureTrips(t, ix)
	trips, trails = renumbered(trips, trails, storeReportDay(t, store, trips, trails))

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

// storeReportDay stores trips with their points, each received a second
// after the phone took it. A trip that has no end time ends a minute after
// its last point, or an hour after it started when it has none. It returns
// the id the database gave each trip, by the id it had.
func storeReportDay(t *testing.T, store *Store, trips []model.TripSummary, trails map[int64][]model.LocationPoint) map[int64]int64 {
	t.Helper()
	ctx := context.Background()
	users := make(map[string]int64)
	ids := make(map[int64]int64, len(trips))
	for _, tr := range trips {
		if _, ok := users[tr.VehicleID]; !ok {
			users[tr.VehicleID] = setupTripUser(t, store, tr.DriverName, tr.VehicleID+"@test.com", tr.VehicleID, tr.VehicleLabel)
		}
		points := trails[tr.ID]
		end := tr.StartTime.Add(time.Hour)
		switch {
		case tr.EndTime != nil:
			end = *tr.EndTime
		case len(points) > 0:
			end = time.Unix(points[len(points)-1].Timestamp, 0).Add(time.Minute)
		}
		id := insertReportTrip(t, store, users[tr.VehicleID], tr.VehicleID, tr.RouteID, tr.GtfsTripID, tr.StartTime, &end)
		ids[tr.ID] = id

		batch := &pgx.Batch{}
		for _, p := range points {
			batch.Queue(`INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				tr.VehicleID, strconv.FormatInt(users[tr.VehicleID], 10), tr.GtfsTripID, p.Latitude, p.Longitude, p.Timestamp,
				time.Unix(p.Timestamp, 0).Add(time.Second))
		}
		require.NoError(t, store.Pool().SendBatch(ctx, batch).Close())

		stored, err := store.ListTripLocations(ctx, id)
		require.NoError(t, err)
		require.Len(t, stored, len(points), "trip %s's trail", tr.GtfsTripID)
	}
	return ids
}

// renumbered is trips and their trails under the ids the database gave them
// (storeReportDay), which numbers its trips its own way. A report worked out
// from them in memory then names each run as the one from the database does.
func renumbered(trips []model.TripSummary, trails map[int64][]model.LocationPoint, ids map[int64]int64) ([]model.TripSummary, map[int64][]model.LocationPoint) {
	outTrips := make([]model.TripSummary, 0, len(trips))
	outTrails := make(map[int64][]model.LocationPoint, len(trails))
	for _, tr := range trips {
		outTrails[ids[tr.ID]] = trails[tr.ID]
		tr.ID = ids[tr.ID]
		outTrips = append(outTrips, tr)
	}
	return outTrips, outTrails
}

// assertSameReport holds a report worked out from the database to the one
// worked out from memory, route by route.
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
}
