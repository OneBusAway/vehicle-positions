package store_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

func TestListTripsFiltersAndOrder(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	driver1 := storetest.SetupTripUser(t, store, "Alice Driver", "alice-trips@test.com", "bus-list-1", "Bus List 1")
	trip1, err := store.StartTrip(ctx, driver1, "bus-list-1", "route-1", "gtfs-1")
	require.NoError(t, err)
	storetest.MustEndTrip(t, store, ctx, trip1.ID, driver1)

	// Small delay to ensure the second trip's start_time is strictly newer,
	// so the "newest first" ordering assertion below is deterministic.
	time.Sleep(time.Millisecond)

	driver2 := storetest.SetupTripUser(t, store, "Bob Driver", "bob-trips@test.com", "bus-list-2", "Bus List 2")
	_, err = store.StartTrip(ctx, driver2, "bus-list-2", "route-2", "gtfs-2")
	require.NoError(t, err)

	all, err := store.ListTrips(ctx, model.TripFilter{Limit: 200})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(all), 2)
	// newest first
	for i := 1; i < len(all); i++ {
		assert.True(t, !all[i-1].StartTime.Before(all[i].StartTime))
	}

	active, err := store.ListTrips(ctx, model.TripFilter{Status: "active", Limit: 200})
	require.NoError(t, err)
	require.NotEmpty(t, active)
	for _, tr := range active {
		assert.Equal(t, "active", tr.Status)
	}

	byVehicle, err := store.ListTrips(ctx, model.TripFilter{VehicleID: "bus-list-1", Limit: 200})
	require.NoError(t, err)
	require.NotEmpty(t, byVehicle)
	for _, tr := range byVehicle {
		assert.Equal(t, "bus-list-1", tr.VehicleID)
	}

	byQ, err := store.ListTrips(ctx, model.TripFilter{Q: "Alice", Limit: 200})
	require.NoError(t, err)
	assert.NotEmpty(t, byQ)

	page1, err := store.ListTrips(ctx, model.TripFilter{Limit: 1})
	require.NoError(t, err)
	assert.Len(t, page1, 1)
	page2, err := store.ListTrips(ctx, model.TripFilter{Limit: 1, Offset: 1})
	require.NoError(t, err)
	require.Len(t, page2, 1)
	assert.NotEqual(t, page1[0].ID, page2[0].ID)
}

// TestListTripsUserIDFilter covers the user_id filter: it must narrow results
// to one driver, compose with the other filters, and treat 0 as "all drivers"
// so the zero value cannot silently hide rows.
func TestListTripsUserIDFilter(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	driver1 := storetest.SetupTripUser(t, store, "Cara Driver", "cara-trips@test.com", "bus-user-1", "Bus User 1")
	trip1, err := store.StartTrip(ctx, driver1, "bus-user-1", "route-1", "gtfs-1")
	require.NoError(t, err)
	storetest.MustEndTrip(t, store, ctx, trip1.ID, driver1)

	driver2 := storetest.SetupTripUser(t, store, "Dan Driver", "dan-trips@test.com", "bus-user-2", "Bus User 2")
	_, err = store.StartTrip(ctx, driver2, "bus-user-2", "route-2", "gtfs-2")
	require.NoError(t, err)

	byUser, err := store.ListTrips(ctx, model.TripFilter{UserID: driver1, Limit: 200})
	require.NoError(t, err)
	require.NotEmpty(t, byUser)
	for _, tr := range byUser {
		assert.Equal(t, driver1, tr.UserID)
	}

	// Composes with status: driver1's only trip is completed, so filtering
	// for their active trips must come back empty rather than falling back
	// to an unfiltered list.
	activeForUser1, err := store.ListTrips(ctx, model.TripFilter{UserID: driver1, Status: "active", Limit: 200})
	require.NoError(t, err)
	assert.Empty(t, activeForUser1)

	activeForUser2, err := store.ListTrips(ctx, model.TripFilter{UserID: driver2, Status: "active", Limit: 200})
	require.NoError(t, err)
	require.Len(t, activeForUser2, 1)
	assert.Equal(t, driver2, activeForUser2[0].UserID)

	// A user with no trips at all yields an empty result, not everyone's.
	absent, err := store.ListTrips(ctx, model.TripFilter{UserID: driver2 + 100_000, Limit: 200})
	require.NoError(t, err)
	assert.Empty(t, absent)

	// Zero means "no driver filter": both drivers' trips come back.
	all, err := store.ListTrips(ctx, model.TripFilter{UserID: 0, Limit: 200})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(all), 2)
}

func TestGetTripSummary(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-9", "gtfs-9")
	require.NoError(t, err)

	summary, err := store.GetTripSummary(ctx, trip.ID)
	require.NoError(t, err)
	assert.Equal(t, trip.ID, summary.ID)
	assert.Equal(t, "bus-trip-1", summary.VehicleID)
	assert.Equal(t, "Bus 1", summary.VehicleLabel)
	assert.Equal(t, userID, summary.UserID)
	assert.Equal(t, "Trip Driver", summary.DriverName)
	assert.Equal(t, "route-9", summary.RouteID)
	assert.Equal(t, "gtfs-9", summary.GtfsTripID)
	assert.Equal(t, "active", summary.Status)
	assert.Nil(t, summary.EndTime)

	_, err = store.GetTripSummary(ctx, 99999999)
	assert.ErrorIs(t, err, ErrTripNotFound)
}

func TestListTripLocationsWindow(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "gtfs-5")
	require.NoError(t, err)

	driverIDStr := strconv.FormatInt(userID, 10)
	otherDriverIDStr := strconv.FormatInt(userID+999999, 10)

	time.Sleep(time.Millisecond)

	// In window: correct driver + vehicle, between start_time and end_time.
	require.NoError(t, store.SaveLocation(ctx, &model.LocationReport{
		VehicleID: "bus-trip-1",
		DriverID:  driverIDStr,
		Latitude:  1.0,
		Longitude: 2.0,
		Timestamp: time.Now().Unix(),
	}))

	// Excluded: wrong driver_id, same vehicle and time window.
	require.NoError(t, store.SaveLocation(ctx, &model.LocationReport{
		VehicleID: "bus-trip-1",
		DriverID:  otherDriverIDStr,
		Latitude:  1.1,
		Longitude: 2.1,
		Timestamp: time.Now().Unix(),
	}))

	time.Sleep(time.Millisecond)
	storetest.MustEndTrip(t, store, ctx, trip.ID, userID)
	time.Sleep(time.Millisecond)

	// Excluded: correct driver+vehicle but received after end_time.
	require.NoError(t, store.SaveLocation(ctx, &model.LocationReport{
		VehicleID: "bus-trip-1",
		DriverID:  driverIDStr,
		Latitude:  1.2,
		Longitude: 2.2,
		Timestamp: time.Now().Unix(),
	}))

	pts, err := store.ListTripLocations(ctx, trip.ID)
	require.NoError(t, err)
	require.Len(t, pts, 1)
	assert.InDelta(t, 1.0, pts[0].Latitude, 0.0001)
	assert.InDelta(t, 2.0, pts[0].Longitude, 0.0001)
}

func TestListTripLocationsBeyond10000(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "gtfs-5")
	require.NoError(t, err)

	// Build a completed trip in the recent past, then insert enough eligible
	// points to cross the old ListTrails 10,000-row ceiling.
	start := time.Now().UTC().Add(-4 * time.Hour).Truncate(time.Second)
	end := start.Add(3 * time.Hour)
	_, err = store.Pool().Exec(ctx,
		`UPDATE trips SET start_time = $1, end_time = $2, status = 'completed' WHERE id = $3`,
		start, end, trip.ID,
	)
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, `
		INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
		SELECT 'bus-trip-1', $1, 'gtfs-5', -1.0 + i / 100000.0, 2.0,
		       $2::bigint + i,
		       to_timestamp(($2::bigint + i)::double precision) + interval '1 second'
		FROM generate_series(0, 10004) AS i
	`, strconv.FormatInt(userID, 10), start.Unix())
	require.NoError(t, err)

	// The public trip-detail store method must assemble every bounded page.
	points, err := store.ListTripLocations(ctx, trip.ID)
	require.NoError(t, err)
	require.Len(t, points, 10005)
	assert.Equal(t, start.Unix(), points[0].Timestamp)
	assert.Equal(t, start.Unix()+10004, points[len(points)-1].Timestamp)
	assert.NotZero(t, points[0].ID)
	assert.NotEqual(t, points[0].ID, points[len(points)-1].ID)
}

func TestListTripLocationUpdatesFindsBackfilledReport(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()
	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "gtfs-5")
	require.NoError(t, err)

	start := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	_, err = store.Pool().Exec(ctx,
		`UPDATE trips SET start_time = $1, end_time = NULL, status = 'active' WHERE id = $2`,
		start, trip.ID,
	)
	require.NoError(t, err)

	driverID := strconv.FormatInt(userID, 10)
	firstTimestamp := start.Unix() + 120
	_, err = store.Pool().Exec(ctx, `
		INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
		VALUES ('bus-trip-1', $1, 'gtfs-5', 1, 2, $2, NOW())
	`, driverID, firstTimestamp)
	require.NoError(t, err)
	initial, err := store.ListTripLocationUpdates(ctx, trip.ID, 0, time.Now().UTC().Add(-time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, initial.Points, 1)
	afterID := initial.Points[0].ID

	// This report is uploaded later but was recorded before the first one.
	backfillTimestamp := firstTimestamp - 30
	_, err = store.Pool().Exec(ctx, `
		INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
		VALUES ('bus-trip-1', $1, 'gtfs-5', 1.1, 2.1, $2, NOW())
	`, driverID, backfillTimestamp)
	require.NoError(t, err)

	updates, err := store.ListTripLocationUpdates(ctx, trip.ID, afterID, time.Now().UTC().Add(-time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, updates.Points, 1)
	assert.Greater(t, updates.Points[0].ID, afterID)
	assert.Less(t, updates.Points[0].Timestamp, initial.Points[0].Timestamp)
}

func TestListTripLocationPage_Boundaries(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()
	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "gtfs-5")
	require.NoError(t, err)

	start := time.Now().UTC().Add(-4 * time.Hour).Truncate(time.Second)
	end := start.Add(3 * time.Hour)
	_, err = store.Pool().Exec(ctx,
		`UPDATE trips SET start_time = $1, end_time = $2, status = 'completed' WHERE id = $3`,
		start, end, trip.ID,
	)
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, `
		INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
		SELECT 'bus-trip-1', $1, 'gtfs-5', 1.0, 2.0,
		       $2::bigint + i,
		       to_timestamp(($2::bigint + i)::double precision) + interval '1 second'
		FROM generate_series(0, 2004) AS i
	`, strconv.FormatInt(userID, 10), start.Unix())
	require.NoError(t, err)

	var cursor *TripLocationCursor
	var ids []int64
	for pageNumber := 0; ; pageNumber++ {
		page, pageErr := store.ListTripLocationPage(ctx, trip.ID, cursor, 1000)
		require.NoError(t, pageErr)
		if pageNumber < 2 {
			assert.Len(t, page.Points, 1000)
			assert.True(t, page.HasMore)
		} else {
			assert.Len(t, page.Points, 5)
			assert.False(t, page.HasMore)
		}
		for _, point := range page.Points {
			ids = append(ids, point.ID)
		}
		if !page.HasMore {
			break
		}
		require.NotNil(t, page.NextCursor)
		cursor = page.NextCursor
	}
	assert.Len(t, ids, 2005)
	assert.Len(t, slices.Compact(slices.Clone(ids)), 2005, "pagination must not repeat a point")
}

// TestStore_ListTrails reads the trails of four trips at once: two back to
// back on one vehicle with a two-minute layover, a third on another vehicle
// at the same time as the first, and a fourth that never reported. Each trail
// is the one ListTripLocations gives its trip. Points are stored straight into
// the table so each one's received time is exact.
func TestStore_ListTrails(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	driver := storetest.SetupTripUser(t, store, "Trail Driver", "trail-driver@test.com", "bus-trail", "Bus Trail")
	otherDriver := storetest.SetupTripUser(t, store, "Other Driver", "trail-other@test.com", "bus-trail-other", "Bus Trail Other")
	point := func(vehicleID string, driverID int64, lat float64, ts, receivedAt time.Time) {
		t.Helper()
		_, err := store.Pool().Exec(ctx,
			`INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
			 VALUES ($1, $2, '', $3, $3, $4, $5)`,
			vehicleID, strconv.FormatInt(driverID, 10), lat, ts.Unix(), receivedAt)
		require.NoError(t, err)
	}

	// Trips start and end half a second into a second, as start_time and
	// end_time carry fractions that timestamp does not.
	base := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	at := func(d time.Duration) time.Time { return base.Add(d) }
	half := 500 * time.Millisecond
	firstEnd, nextEnd := at(10*time.Minute+half), at(20*time.Minute+half)
	first := storetest.InsertReportTrip(t, store, driver, "bus-trail", "R1", "T1", at(half), &firstEnd)
	next := storetest.InsertReportTrip(t, store, driver, "bus-trail", "R1", "T2", at(12*time.Minute+half), &nextEnd)
	other := storetest.InsertReportTrip(t, store, otherDriver, "bus-trail-other", "R1", "T3", at(half), &firstEnd)
	silent := storetest.InsertReportTrip(t, store, otherDriver, "bus-trail-other", "R1", "T4", at(12*time.Minute+half), &nextEnd)

	// The first trip: a fix in its first second, one mid-trip, a backlog fix
	// uploaded during the next trip, a fix young enough to count as live
	// that arrived once the next trip had begun, and a fix in its last second
	// received before the trip ended.
	point("bus-trail", driver, 1.1, at(0), at(time.Second))
	point("bus-trail", driver, 1.2, at(5*time.Minute), at(5*time.Minute+time.Second))
	point("bus-trail", driver, 1.3, at(7*time.Minute), at(14*time.Minute))
	point("bus-trail", driver, 1.4, at(9*time.Minute), at(12*time.Minute+30*time.Second))
	point("bus-trail", driver, 1.5, at(10*time.Minute), at(10*time.Minute+200*time.Millisecond))
	// The next trip: a fix in its first second, one mid-trip, and one in its
	// last second received after it ended, which may be from after the end
	// and is in no trail.
	point("bus-trail", driver, 2.1, at(12*time.Minute), at(12*time.Minute+time.Second))
	point("bus-trail", driver, 2.2, at(15*time.Minute), at(15*time.Minute+time.Second))
	point("bus-trail", driver, 2.3, at(20*time.Minute), at(20*time.Minute+time.Second))
	// The other vehicle, during the first trip.
	point("bus-trail-other", otherDriver, 3.1, at(5*time.Minute), at(5*time.Minute+time.Second))

	trails, err := store.ListTrails(ctx, []int64{first, next, other, silent})
	require.NoError(t, err)
	require.Len(t, trails, 4)
	latitudes := func(points []model.LocationPoint) []float64 {
		out := make([]float64, len(points))
		for i, p := range points {
			out[i] = p.Latitude
		}
		return out
	}
	assert.Equal(t, []float64{1.1, 1.2, 1.3, 1.4, 1.5}, latitudes(trails[first]), "in the order driven")
	assert.Equal(t, []float64{2.1, 2.2}, latitudes(trails[next]), "nothing from the trip before, nor from after the end")
	assert.Equal(t, []float64{3.1}, latitudes(trails[other]))
	assert.NotNil(t, trails[silent], "a trip with no points has an empty trail, not a missing one")
	assert.Empty(t, trails[silent])

	for id, trail := range trails {
		alone, err := store.ListTripLocations(ctx, id)
		require.NoError(t, err)

		// Normalize nil and empty slices: both represent a trip with no reports.
		want := append([]model.LocationPoint{}, alone...)
		got := append([]model.LocationPoint{}, trail...)

		assert.Equal(t, want, got, "trip %d", id)
	}
}

// TestStore_ListTrails_TimestampBounds pins the edges of the bounds on
// timestamp that ListTrails reads the index with: the trip's first second, and
// five minutes past the second it ended in.
func TestStore_ListTrails_TimestampBounds(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	driver := storetest.SetupTripUser(t, store, "Bounds Driver", "trail-bounds@test.com", "bus-bounds", "Bus Bounds")
	point := func(lat float64, ts, receivedAt time.Time) {
		t.Helper()
		_, err := store.Pool().Exec(ctx,
			`INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
			 VALUES ('bus-bounds', $1, '', $2, $2, $3, $4)`,
			strconv.FormatInt(driver, 10), lat, ts.Unix(), receivedAt)
		require.NoError(t, err)
	}

	base := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	at := func(d time.Duration) time.Time { return base.Add(d) }
	half := 500 * time.Millisecond
	end := at(10*time.Minute + half)
	trip := storetest.InsertReportTrip(t, store, driver, "bus-bounds", "R1", "T1", at(half), &end)

	// A fix from the second before the trip's first, received during it.
	point(0.1, at(-time.Second), at(time.Second))
	// A fix from the trip's first second.
	point(1.1, at(0), at(time.Second))
	// A backlog fix from the second the trip ended in.
	point(1.2, at(10*time.Minute), at(time.Hour))
	// A fix received just before the end from a phone whose clock runs five
	// minutes fast, the latest a live report received by then can be dated.
	point(1.3, at(15*time.Minute), at(10*time.Minute+200*time.Millisecond))
	// A fix dated a second later, received just before the end too. The server
	// refuses such a report unless the database's clock runs behind its own,
	// and it was not driven on the trip.
	point(0.2, at(15*time.Minute+time.Second), at(10*time.Minute+300*time.Millisecond))

	pts, err := store.ListTripLocations(ctx, trip)
	require.NoError(t, err)
	latitudes := make([]float64, len(pts))
	for i, p := range pts {
		latitudes[i] = p.Latitude
	}
	assert.Equal(t, []float64{1.1, 1.2, 1.3}, latitudes)
}

func TestStore_StartTrip_Success(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "route_5_0830")
	require.NoError(t, err)

	assert.Equal(t, userID, trip.UserID)
	assert.Equal(t, "bus-trip-1", trip.VehicleID)
	assert.Equal(t, "route-5", trip.RouteID)
	assert.Equal(t, "route_5_0830", trip.GtfsTripID)
	assert.Equal(t, "active", trip.Status)
	assert.NotZero(t, trip.ID)
	assert.NotZero(t, trip.StartTime)
	assert.Nil(t, trip.EndTime)
}

// TestStore_ListActiveTripsByVehicle_StartTime: a vehicle's active trip comes
// with when the driver started it, and an ended trip is not listed.
func TestStore_ListActiveTripsByVehicle_StartTime(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "route_5_0830")
	require.NoError(t, err)

	active, err := store.ListActiveTripsByVehicle(ctx)
	require.NoError(t, err)
	got, ok := active["bus-trip-1"]
	require.True(t, ok, "the running trip is listed under its vehicle")
	assert.Equal(t, trip.ID, got.TripID)
	assert.Equal(t, "route_5_0830", got.GtfsTripID)
	assert.False(t, got.StartTime.IsZero())
	assert.WithinDuration(t, trip.StartTime, got.StartTime, time.Microsecond)

	_, err = store.EndTrip(ctx, trip.ID, userID, nil)
	require.NoError(t, err)
	active, err = store.ListActiveTripsByVehicle(ctx)
	require.NoError(t, err)
	assert.NotContains(t, active, "bus-trip-1")
}

func TestStore_StartTrip_NotAssigned(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	_, err := store.StartTrip(ctx, userID, "bus-not-assigned", "route-5", "")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrNotAssigned)
}

func TestStore_StartTrip_AlreadyActive(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	// Start first trip.
	_, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "")
	require.NoError(t, err)

	// Second trip should fail.
	_, err = store.StartTrip(ctx, userID, "bus-trip-1", "route-6", "")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrActiveTripExists)
}

func TestStore_StartTrip_RollbackOnDuplicate(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	// Start first trip.
	_, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "")
	require.NoError(t, err)

	// Attempt second trip — should fail.
	_, err = store.StartTrip(ctx, userID, "bus-trip-1", "route-6", "")
	require.Error(t, err)

	// Verify only one trip exists (no stale rows from rolled-back attempt).
	var count int
	err = store.Pool().QueryRow(ctx, "SELECT COUNT(*) FROM trips WHERE user_id = $1", userID).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "rolled-back trip should not leave stale rows")
}

func TestStore_EndTrip_Success(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "")
	require.NoError(t, err)

	vehicleID, err := store.EndTrip(ctx, trip.ID, userID, nil)
	require.NoError(t, err)
	assert.Equal(t, "bus-trip-1", vehicleID, "the handler removes this vehicle from the feed")

	// Verify trip is completed in DB.
	var status string
	err = store.Pool().QueryRow(ctx, "SELECT status FROM trips WHERE id = $1", trip.ID).Scan(&status)
	require.NoError(t, err)
	assert.Equal(t, "completed", status)

	// Verify end_time is set.
	var endTimeSet bool
	err = store.Pool().QueryRow(ctx, "SELECT end_time IS NOT NULL FROM trips WHERE id = $1", trip.ID).Scan(&endTimeSet)
	require.NoError(t, err)
	assert.True(t, endTimeSet, "end_time should be set after ending trip")
}

// A phone that ended the trip offline sends the end later with the time it
// ended. That time is kept, held between the trip's start and now.
func TestStore_EndTrip_KeepsTheTimeThePhoneGives(t *testing.T) {
	startedAgo := 2 * time.Hour
	tests := []struct {
		name string
		// endTime is relative to the trip's start; nil sends no time.
		afterStart *time.Duration
		want       func(start, before, after time.Time) (time.Time, time.Time)
	}{
		{
			name:       "a time during the trip is kept as sent",
			afterStart: ptrTo(30 * time.Minute),
			want: func(start, _, _ time.Time) (time.Time, time.Time) {
				return start.Add(30 * time.Minute), start.Add(30 * time.Minute)
			},
		},
		{
			name: "no time is now",
			want: func(_, before, after time.Time) (time.Time, time.Time) { return before, after },
		},
		{
			name:       "a time after now is now",
			afterStart: ptrTo(startedAgo + time.Hour),
			want:       func(_, before, after time.Time) (time.Time, time.Time) { return before, after },
		},
		{
			name:       "a time before the start is the start",
			afterStart: ptrTo(-10 * time.Minute),
			want:       func(start, _, _ time.Time) (time.Time, time.Time) { return start, start },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := storetest.New(t)
			userID := storetest.SetupTripTestData(t, store)
			ctx := context.Background()

			trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "")
			require.NoError(t, err)
			var start time.Time
			require.NoError(t, store.Pool().QueryRow(ctx,
				"UPDATE trips SET start_time = date_trunc('second', NOW()) - $2 * interval '1 second' WHERE id = $1 RETURNING start_time",
				trip.ID, int64(startedAgo.Seconds())).Scan(&start))

			var endTime *time.Time
			if tc.afterStart != nil {
				at := start.Add(*tc.afterStart)
				endTime = &at
			}
			before := time.Now().Add(-time.Second)
			_, err = store.EndTrip(ctx, trip.ID, userID, endTime)
			require.NoError(t, err)
			after := time.Now().Add(time.Second)

			var got time.Time
			require.NoError(t, store.Pool().QueryRow(ctx, "SELECT end_time FROM trips WHERE id = $1", trip.ID).Scan(&got))
			earliest, latest := tc.want(start, before, after)
			assert.False(t, got.Before(earliest), "end_time %s is before %s", got, earliest)
			assert.False(t, got.After(latest), "end_time %s is after %s", got, latest)
		})
	}
}

func TestStore_EndTrip_NotFound(t *testing.T) {
	store := storetest.New(t)
	_ = storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	_, err := store.EndTrip(ctx, 99999, 1, nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTripNotFound)
}

func TestStore_EndTrip_WrongUser(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "")
	require.NoError(t, err)

	// Try to end with a different user ID.
	_, err = store.EndTrip(ctx, trip.ID, userID+999, nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTripNotFound, "should not allow ending another user's trip")
}

func TestStore_EndTrip_AlreadyEnded(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "")
	require.NoError(t, err)

	// End once.
	_, err = store.EndTrip(ctx, trip.ID, userID, nil)
	require.NoError(t, err)

	// End again — should fail.
	_, err = store.EndTrip(ctx, trip.ID, userID, nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTripNotFound, "ending an already-completed trip should return not found")
}

// TestStore_EndTripByID_FreesLockedOutDriver is the lockout from #164: a
// driver whose phone lost its trip cannot start another until something ends
// the old one.
func TestStore_EndTripByID_FreesLockedOutDriver(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "gtfs-5")
	require.NoError(t, err)
	_, err = store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "gtfs-5")
	require.ErrorIs(t, err, ErrActiveTripExists, "precondition: the driver is locked out")

	ended, err := store.EndTripByID(ctx, trip.ID)
	require.NoError(t, err)
	assert.Equal(t, trip.ID, ended.ID)
	assert.Equal(t, "completed", ended.Status)
	require.NotNil(t, ended.EndTime)
	assert.WithinDuration(t, time.Now(), *ended.EndTime, time.Minute)
	assert.Equal(t, userID, ended.UserID)
	assert.Equal(t, "Trip Driver", ended.DriverName)
	assert.Equal(t, "bus-trip-1", ended.VehicleID)
	assert.Equal(t, "Bus 1", ended.VehicleLabel)

	var status string
	err = store.Pool().QueryRow(ctx, "SELECT status FROM trips WHERE id = $1", trip.ID).Scan(&status)
	require.NoError(t, err)
	assert.Equal(t, "completed", status)

	_, err = store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "gtfs-5")
	assert.NoError(t, err, "the driver must be able to start again once the trip is ended")
}

// TestStore_EndTripByID_EndsAnyDriversTrip verifies the admin end has no
// driver check, which is what sets it apart from EndTrip, and that it ends
// only the trip it names.
func TestStore_EndTripByID_EndsAnyDriversTrip(t *testing.T) {
	store := storetest.New(t)
	driverA := storetest.SetupTripTestData(t, store)
	driverB := storetest.SetupTripUser(t, store, "Other Driver", "other@test.com", "bus-trip-2", "Bus 2")
	ctx := context.Background()

	tripA, err := store.StartTrip(ctx, driverA, "bus-trip-1", "route-5", "")
	require.NoError(t, err)
	tripB, err := store.StartTrip(ctx, driverB, "bus-trip-2", "route-6", "")
	require.NoError(t, err)

	ended, err := store.EndTripByID(ctx, tripA.ID)
	require.NoError(t, err)
	assert.Equal(t, driverA, ended.UserID)
	assert.Equal(t, "completed", ended.Status)

	summaryB, err := store.GetTripSummary(ctx, tripB.ID)
	require.NoError(t, err)
	assert.Equal(t, "active", summaryB.Status, "ending one trip must leave other drivers' trips running")
}

func TestStore_EndTripByID_NotFound(t *testing.T) {
	store := storetest.New(t)
	_ = storetest.SetupTripTestData(t, store)

	trip, err := store.EndTripByID(context.Background(), 99999999)
	assert.ErrorIs(t, err, ErrTripNotFound)
	assert.Nil(t, trip)
}

// TestStore_EndTripByID_AlreadyEnded verifies an ended trip is refused with
// its own error and keeps the end_time it already had.
func TestStore_EndTripByID_AlreadyEnded(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "")
	require.NoError(t, err)
	// The driver ended it an hour ago.
	endedAt := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	_, err = store.Pool().Exec(ctx, "UPDATE trips SET status = 'completed', end_time = $2 WHERE id = $1", trip.ID, endedAt)
	require.NoError(t, err)

	ended, err := store.EndTripByID(ctx, trip.ID)
	assert.ErrorIs(t, err, ErrTripNotActive)
	assert.Nil(t, ended)

	var endAfter time.Time
	err = store.Pool().QueryRow(ctx, "SELECT end_time FROM trips WHERE id = $1", trip.ID).Scan(&endAfter)
	require.NoError(t, err)
	assert.True(t, endAfter.Equal(endedAt), "an ended trip's end_time must not be overwritten: got %v, want %v", endAfter, endedAt)
}

// TestStore_EndTripByID_Twice verifies a second end of the same trip, such as
// two admins clicking at once, is refused rather than ending it again.
func TestStore_EndTripByID_Twice(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "")
	require.NoError(t, err)

	_, err = store.EndTripByID(ctx, trip.ID)
	require.NoError(t, err)
	_, err = store.EndTripByID(ctx, trip.ID)
	assert.ErrorIs(t, err, ErrTripNotActive)
}

func TestStore_StartTrip_AfterEndingPrevious(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	// Start and end a trip.
	trip1, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "")
	require.NoError(t, err)
	_, err = store.EndTrip(ctx, trip1.ID, userID, nil)
	require.NoError(t, err)

	// Should be able to start a new trip.
	trip2, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-6", "")
	require.NoError(t, err)
	assert.NotEqual(t, trip1.ID, trip2.ID)
	assert.Equal(t, "active", trip2.Status)
}

func TestStore_StartTrip_ConcurrentAttempts(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)

	const goroutines = 10
	var wg sync.WaitGroup
	wg.Add(goroutines)

	successes := make(chan int64, goroutines)
	failures := make(chan error, goroutines)

	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			trip, err := store.StartTrip(context.Background(), userID, "bus-trip-1", "route-5", "")
			if err != nil {
				failures <- err
				return
			}
			successes <- trip.ID
		}()
	}

	wg.Wait()
	close(successes)
	close(failures)

	// Exactly one goroutine should succeed.
	var successCount int
	for range successes {
		successCount++
	}
	assert.Equal(t, 1, successCount, "exactly one concurrent StartTrip should succeed")

	// The rest should fail with ErrActiveTripExists (enforced by unique partial index).
	var failCount int
	for err := range failures {
		failCount++
		assert.ErrorIs(t, err, ErrActiveTripExists,
			"concurrent StartTrip should fail with ErrActiveTripExists, got: %v", err)
	}
	assert.Equal(t, goroutines-1, failCount)

	// Verify only one trip in DB.
	var count int
	err := store.Pool().QueryRow(context.Background(), "SELECT COUNT(*) FROM trips WHERE user_id = $1 AND status = 'active'", userID).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "only one active trip should exist after concurrent attempts")
}

func TestStore_StartTrip_EmptyOptionalFields(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	// route_id and gtfs_trip_id are optional — empty strings should work.
	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "", "")
	require.NoError(t, err)
	assert.Equal(t, "", trip.RouteID)
	assert.Equal(t, "", trip.GtfsTripID)
}

func TestStore_EndTrip_UpdatedAtChanges(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "route-5", "")
	require.NoError(t, err)

	var beforeUpdated time.Time
	err = store.Pool().QueryRow(ctx, "SELECT updated_at FROM trips WHERE id = $1", trip.ID).Scan(&beforeUpdated)
	require.NoError(t, err)

	// Small delay to ensure the DB clock advances.
	time.Sleep(time.Millisecond)

	_, err = store.EndTrip(ctx, trip.ID, userID, nil)
	require.NoError(t, err)

	var afterUpdated time.Time
	err = store.Pool().QueryRow(ctx, "SELECT updated_at FROM trips WHERE id = $1", trip.ID).Scan(&afterUpdated)
	require.NoError(t, err)
	assert.True(t, afterUpdated.After(beforeUpdated), "updated_at should advance after ending trip")
}

// TestStore_AuthorizeLocation walks the reported attack: a driver may
// publish only for a vehicle they are assigned to, that is active, and that
// they have an active trip on whose trip_id and route_id the report matches.
func TestStore_AuthorizeLocation(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	driver2 := storetest.SetupTripUser(t, store, "Driver Two", "driver2-auth@test.com", "bus-102", "Bus 102")
	_, err := store.Pool().Exec(ctx, "INSERT INTO vehicles (id, label) VALUES ('bus-101', 'Bus 101')")
	require.NoError(t, err)
	driverID := strconv.FormatInt(driver2, 10)
	report := func(vehicleID, tripID, routeID string) *model.LocationReport {
		return &model.LocationReport{DriverID: driverID, VehicleID: vehicleID, TripID: tripID, RouteID: routeID}
	}

	assert.ErrorIs(t, store.AuthorizeLocation(ctx, report("bus-101", "", "")), ErrNotAssigned, "vehicle assigned to someone else")
	assert.ErrorIs(t, store.AuthorizeLocation(ctx, report("ghost-999", "", "")), ErrNotAssigned, "unknown vehicle")
	assert.ErrorIs(t, store.AuthorizeLocation(ctx, &model.LocationReport{DriverID: "driver-1", VehicleID: "bus-102"}), ErrNotAssigned, "non-numeric subject")
	assert.ErrorIs(t, store.AuthorizeLocation(ctx, report("bus-102", "", "")), ErrNoActiveTrip, "assigned but no trip")

	trip, err := store.StartTrip(ctx, driver2, "bus-102", "route-1", "gtfs-1")
	require.NoError(t, err)
	assert.NoError(t, store.AuthorizeLocation(ctx, report("bus-102", "gtfs-1", "route-1")))
	assert.NoError(t, store.AuthorizeLocation(ctx, report("bus-102", "", "")), "trip fields are optional")
	assert.ErrorIs(t, store.AuthorizeLocation(ctx, report("bus-102", "FAKE-TRIP", "route-1")), ErrTripMismatch)
	assert.ErrorIs(t, store.AuthorizeLocation(ctx, report("bus-102", "gtfs-1", "NOPE")), ErrTripMismatch)

	require.NoError(t, store.DeactivateVehicle(ctx, "bus-102"))
	assert.ErrorIs(t, store.AuthorizeLocation(ctx, report("bus-102", "", "")), ErrVehicleInactive)

	_, err = store.Pool().Exec(ctx, "UPDATE vehicles SET active = true WHERE id = 'bus-102'")
	require.NoError(t, err)
	storetest.MustEndTrip(t, store, ctx, trip.ID, driver2)
	assert.ErrorIs(t, store.AuthorizeLocation(ctx, report("bus-102", "", "")), ErrNoActiveTrip, "trip ended")

	var ghosts int
	require.NoError(t, store.Pool().QueryRow(ctx, "SELECT COUNT(*) FROM vehicles WHERE id = 'ghost-999'").Scan(&ghosts))
	assert.Zero(t, ghosts, "authorizing must never create a vehicle")
}

// TestStore_AuthorizeLocation_SetsVehicleLabel: authorizing a report already
// reads the vehicle row, so it hands the feed the label without a query per
// feed request, and reads it fresh, so a rename shows with the next report.
func TestStore_AuthorizeLocation_SetsVehicleLabel(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	driver := storetest.SetupTripUser(t, store, "Label Driver", "label-auth@test.com", "bus-label", "Bus 42")
	driverID := strconv.FormatInt(driver, 10)

	refused := &model.LocationReport{DriverID: driverID, VehicleID: "bus-label"}
	require.ErrorIs(t, store.AuthorizeLocation(ctx, refused), ErrNoActiveTrip)
	assert.Empty(t, refused.VehicleLabel, "a refused report is not given a label")

	_, err := store.StartTrip(ctx, driver, "bus-label", "route-1", "gtfs-1")
	require.NoError(t, err)
	loc := &model.LocationReport{DriverID: driverID, VehicleID: "bus-label"}
	require.NoError(t, store.AuthorizeLocation(ctx, loc))
	assert.Equal(t, "Bus 42", loc.VehicleLabel)

	_, err = store.UpsertVehicle(ctx, "bus-label", "Bus 42A", "")
	require.NoError(t, err)
	loc = &model.LocationReport{DriverID: driverID, VehicleID: "bus-label"}
	require.NoError(t, store.AuthorizeLocation(ctx, loc))
	assert.Equal(t, "Bus 42A", loc.VehicleLabel, "a rename shows on the next report")
}

// TestStore_GetRecentLocations_SkipsInactiveVehicles keeps a restart from
// putting a deactivated vehicle back in the feed.
func TestStore_GetRecentLocations_SkipsInactiveVehicles(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	for _, id := range []string{"bus-on", "bus-off"} {
		require.NoError(t, store.SaveLocation(ctx, &model.LocationReport{VehicleID: id, Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}))
	}
	require.NoError(t, store.DeactivateVehicle(ctx, "bus-off"))
	storetest.OnActiveTrips(t, store)

	locs, err := store.GetRecentLocations(ctx, time.Now().Add(-time.Minute))
	require.NoError(t, err)
	require.Len(t, locs, 1)
	assert.Equal(t, "bus-on", locs[0].VehicleID)
}

// TestStore_GetRecentLocations_SkipsEndedTrips keeps a restart from putting a
// vehicle back in the feed on a trip that has ended: the tracker forgets the
// end when the process stops, so seeding must not republish its last report.
func TestStore_GetRecentLocations_SkipsEndedTrips(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	running := storetest.SetupTripUser(t, store, "Running Driver", "running@test.com", "bus-running", "Bus Running")
	done := storetest.SetupTripUser(t, store, "Done Driver", "done@test.com", "bus-done", "Bus Done")
	_, err := store.StartTrip(ctx, running, "bus-running", "R1", "T1")
	require.NoError(t, err)
	ended, err := store.StartTrip(ctx, done, "bus-done", "R1", "T2")
	require.NoError(t, err)
	for _, id := range []string{"bus-running", "bus-done"} {
		require.NoError(t, store.SaveLocation(ctx, &model.LocationReport{VehicleID: id, Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}))
	}
	_, err = store.EndTrip(ctx, ended.ID, done, nil)
	require.NoError(t, err)

	locs, err := store.GetRecentLocations(ctx, time.Now().Add(-time.Minute))
	require.NoError(t, err)
	require.Len(t, locs, 1, "the vehicle whose trip ended is not seeded")
	assert.Equal(t, "bus-running", locs[0].VehicleID)
}

// TestStore_StartTrip_OneActiveTripPerVehicle: a second driver cannot start a
// trip on a vehicle another driver is running, and nobody can start one on a
// deactivated vehicle.
func TestStore_StartTrip_OneActiveTripPerVehicle(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	driverA := storetest.SetupTripUser(t, store, "Driver A", "driver-a-busy@test.com", "bus-201", "Bus 201")
	driverB := storetest.SetupTripUser(t, store, "Driver B", "driver-b-busy@test.com", "bus-201", "Bus 201")

	tripA, err := store.StartTrip(ctx, driverA, "bus-201", "R1", "T1")
	require.NoError(t, err)
	_, err = store.StartTrip(ctx, driverB, "bus-201", "R1", "T2")
	assert.ErrorIs(t, err, ErrVehicleBusy)

	storetest.MustEndTrip(t, store, ctx, tripA.ID, driverA)
	_, err = store.StartTrip(ctx, driverB, "bus-201", "R1", "T2")
	assert.NoError(t, err, "the vehicle is free once the first trip ends")

	storetest.SetupTripUser(t, store, "Driver C", "driver-c-busy@test.com", "bus-102", "Bus 102")
	var driverC int64
	require.NoError(t, store.Pool().QueryRow(ctx, "SELECT id FROM users WHERE email = 'driver-c-busy@test.com'").Scan(&driverC))
	require.NoError(t, store.DeactivateVehicle(ctx, "bus-102"))
	_, err = store.StartTrip(ctx, driverC, "bus-102", "R1", "T1")
	assert.ErrorIs(t, err, ErrVehicleInactive)
}

// TestStore_StartTrip_ConcurrentDriversOneVehicle races two drivers onto one
// vehicle: the unique index must let exactly one through.
func TestStore_StartTrip_ConcurrentDriversOneVehicle(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	drivers := []int64{
		storetest.SetupTripUser(t, store, "Racer A", "racer-a@test.com", "bus-race", "Bus Race"),
		storetest.SetupTripUser(t, store, "Racer B", "racer-b@test.com", "bus-race", "Bus Race"),
	}
	errs := make(chan error, len(drivers))
	for _, d := range drivers {
		go func() {
			_, err := store.StartTrip(ctx, d, "bus-race", "R1", "T1")
			errs <- err
		}()
	}
	var ok, busy int
	for range drivers {
		err := <-errs
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrVehicleBusy):
			busy++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	assert.Equal(t, 1, ok)
	assert.Equal(t, 1, busy)
}

// dedicatedConn opens a connection outside the store's pool, for a
// transaction a test parks. pgxpool sizes the pool at max(4, CPUs), so on a
// small CI runner a parked transaction taken from the pool would leave the
// starts and unassigns under test waiting for a connection instead of a lock.
func dedicatedConn(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), storetest.TestDatabaseURL(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// holdVehicle parks every StartTrip on vehicleID between its assignment check
// and its insert, the window an unassign can land in: the holder transaction
// takes the vehicle row FOR UPDATE, so the start's FOR SHARE read of the
// vehicle, the step after its assignment check, waits for it. It returns the
// holder's backend pid, for blockedBehind, and release, which rolls the holder
// back and lets everything run on.
func holdVehicle(t *testing.T, store *Store, vehicleID string) (pid int, release func()) {
	t.Helper()
	ctx := context.Background()

	holder, err := dedicatedConn(t).Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	_, err = holder.Exec(ctx, "SELECT 1 FROM vehicles WHERE id = $1 FOR UPDATE", vehicleID)
	require.NoError(t, err)
	require.NoError(t, holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))
	return pid, func() { require.NoError(t, holder.Rollback(ctx)) }
}

// blockedBehind counts the backends blocked depth hops away from pid: 1 is
// whatever waits on pid itself, 2 is whatever waits on one of those. It polls
// through the pool, not pid's own connection, because pg_stat_activity is
// snapshotted once per transaction and that connection's would never update.
func blockedBehind(store *Store, pid, depth int) int {
	query := "SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))"
	if depth == 2 {
		query = `SELECT count(DISTINCT waiter.pid)
			FROM pg_stat_activity waiter, unnest(pg_blocking_pids(waiter.pid)) AS holder(pid)
			WHERE $1 = ANY(pg_blocking_pids(holder.pid))`
	}
	var n int
	if err := store.Pool().QueryRow(context.Background(), query, pid).Scan(&n); err != nil {
		return 0
	}
	return n
}

// unassignDuringStart removes userID's assignment to vehicleID while a
// StartTrip for that pair is parked between its assignment check and its
// insert, then lets both finish. queued reports whether the unassign was seen
// waiting behind the start rather than finishing inside its window.
func unassignDuringStart(t *testing.T, store *Store, userID int64, vehicleID string) (startErr, unassignErr error, queued bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	holder, release := holdVehicle(t, store, vehicleID)

	started := make(chan error, 1)
	go func() {
		_, err := store.StartTrip(ctx, userID, vehicleID, "R1", "T1")
		started <- err
	}()
	require.Eventually(t, func() bool { return blockedBehind(store, holder, 1) == 1 },
		5*time.Second, 10*time.Millisecond, "the start never got past its assignment check")

	unassigned := make(chan error, 1)
	go func() { unassigned <- store.DeleteAssignment(ctx, userID, vehicleID) }()
	require.Eventually(t, func() bool { return len(unassigned) == 1 || blockedBehind(store, holder, 2) == 1 },
		5*time.Second, 10*time.Millisecond, "the unassign neither finished nor queued behind the start")
	// A queued unassign cannot finish while the start is parked.
	queued = len(unassigned) == 0

	release()
	return <-started, <-unassigned, queued
}

func assignmentExists(t *testing.T, store *Store, userID int64, vehicleID string) bool {
	t.Helper()
	var exists bool
	require.NoError(t, store.Pool().QueryRow(context.Background(),
		"SELECT EXISTS (SELECT 1 FROM user_vehicles WHERE user_id = $1 AND vehicle_id = $2)",
		userID, vehicleID).Scan(&exists))
	return exists
}

func activeTripExists(t *testing.T, store *Store, userID int64, vehicleID string) bool {
	t.Helper()
	var exists bool
	require.NoError(t, store.Pool().QueryRow(context.Background(),
		"SELECT EXISTS (SELECT 1 FROM trips WHERE user_id = $1 AND vehicle_id = $2 AND status = 'active')",
		userID, vehicleID).Scan(&exists))
	return exists
}

// TestStore_StartTrip_UnassignDuringStart lands an unassign between a trip
// start's assignment check and its insert. Whichever wins, the driver must not
// be left on a running trip on a vehicle they are no longer assigned to: the
// location ingest refuses every report from it, and the trip holds the driver
// and the vehicle until someone ends it.
func TestStore_StartTrip_UnassignDuringStart(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)

	unassignDuringStart(t, store, userID, "bus-trip-1")

	assert.False(t,
		activeTripExists(t, store, userID, "bus-trip-1") && !assignmentExists(t, store, userID, "bus-trip-1"),
		"the driver is on an active trip on a vehicle they are no longer assigned to")
}

// TestStore_DeleteAssignment_WaitsForAStartingTrip pins down how the test
// above passes: the unassign waits for the start holding the assignment, then
// sees the trip it committed and keeps the assignment.
func TestStore_DeleteAssignment_WaitsForAStartingTrip(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)

	startErr, unassignErr, queued := unassignDuringStart(t, store, userID, "bus-trip-1")

	assert.True(t, queued, "the unassign finished inside the start's window instead of waiting for it")
	require.NoError(t, startErr)
	assert.ErrorIs(t, unassignErr, ErrAssignmentInUse)
	assert.True(t, assignmentExists(t, store, userID, "bus-trip-1"), "a refused unassign must keep the assignment")
	assert.True(t, activeTripExists(t, store, userID, "bus-trip-1"))
}

// TestStore_StartTrip_WaitsForAnUncommittedUnassign is the other order: the
// unassign has deleted the assignment but not committed when the start checks
// it. The start waits for the unassign, then finds the assignment gone.
func TestStore_StartTrip_WaitsForAnUncommittedUnassign(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// unassign is DeleteAssignment stopped between its delete and its commit.
	unassign, err := dedicatedConn(t).Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = unassign.Rollback(context.Background()) })
	_, err = unassign.Exec(ctx, "DELETE FROM user_vehicles WHERE user_id = $1 AND vehicle_id = 'bus-trip-1'", userID)
	require.NoError(t, err)
	var unassignPID int
	require.NoError(t, unassign.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&unassignPID))

	started := make(chan error, 1)
	go func() {
		_, err := store.StartTrip(ctx, userID, "bus-trip-1", "R1", "T1")
		started <- err
	}()
	require.Eventually(t, func() bool { return len(started) == 1 || blockedBehind(store, unassignPID, 1) == 1 },
		5*time.Second, 10*time.Millisecond, "the start neither finished nor waited for the unassign")
	require.NoError(t, unassign.Commit(ctx))

	assert.ErrorIs(t, <-started, ErrNotAssigned)
	assert.False(t, activeTripExists(t, store, userID, "bus-trip-1"))
}

// TestStore_StartTrip_TwoStartsAndAnUnassignDoNotDeadlock overlaps two starts
// by one driver, from two phones, with an unassign of that driver. Both starts
// share-lock the same assignment row and the unassign waits on the pair. When
// they run on, one trip starts, the other start is told the driver already
// has one, and the unassign is refused, with no deadlock among the three.
func TestStore_StartTrip_TwoStartsAndAnUnassignDoNotDeadlock(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	holder, release := holdVehicle(t, store, "bus-trip-1")

	started := make(chan error, 2)
	start := func() {
		_, err := store.StartTrip(ctx, userID, "bus-trip-1", "R1", "T1")
		started <- err
	}
	// With FOR NO KEY UPDATE on vehicles, the first start waits directly on the
	// holder (depth 1) and the second start queues behind the first (depth 2).
	// The second begins once the first waits: the unassign waits on whichever
	// locked the assignment first, which has to be the one at depth 1.
	go start()
	require.Eventually(t, func() bool { return blockedBehind(store, holder, 1) == 1 },
		5*time.Second, 10*time.Millisecond, "the first start never got past its assignment check")
	go start()
	require.Eventually(t, func() bool {
		return blockedBehind(store, holder, 1) == 1 && blockedBehind(store, holder, 2) == 1
	}, 5*time.Second, 10*time.Millisecond, "the starts never both got past their assignment checks")

	unassigned := make(chan error, 1)
	go func() { unassigned <- store.DeleteAssignment(ctx, userID, "bus-trip-1") }()
	// The unassign waits on both starts' user_vehicles SHARE locks, putting it
	// at depth 2 behind the holder (via the first start) alongside the second start.
	require.Eventually(t, func() bool { return blockedBehind(store, holder, 2) == 2 },
		5*time.Second, 10*time.Millisecond, "the unassign never queued behind the starts")

	release()

	// A deadlock would come back here as an error with SQLSTATE 40P01.
	var ok, alreadyActive int
	for range 2 {
		switch err := <-started; {
		case err == nil:
			ok++
		case errors.Is(err, ErrActiveTripExists):
			alreadyActive++
		default:
			t.Errorf("unexpected start error: %v", err)
		}
	}
	assert.Equal(t, 1, ok)
	assert.Equal(t, 1, alreadyActive)
	assert.ErrorIs(t, <-unassigned, ErrAssignmentInUse)
	assert.True(t, assignmentExists(t, store, userID, "bus-trip-1"))
}

// TestStore_StartTrip_DeleteUserDuringStart deletes a driver while their first
// trip start is parked between its assignment check and its insert. The start
// holds the driver's row from its first statement, so the delete waits for it,
// then finds the trip and is refused. Had the start locked the assignment
// first, the delete would lock the driver's row and wait on the assignment
// for its cascade, while the start's insert waited on the driver's row for
// the trip's foreign key.
func TestStore_StartTrip_DeleteUserDuringStart(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	holder, release := holdVehicle(t, store, "bus-trip-1")

	started := make(chan error, 1)
	go func() {
		_, err := store.StartTrip(ctx, userID, "bus-trip-1", "R1", "T1")
		started <- err
	}()
	require.Eventually(t, func() bool { return blockedBehind(store, holder, 1) == 1 },
		5*time.Second, 10*time.Millisecond, "the start never got past its assignment check")

	deleted := make(chan error, 1)
	go func() { deleted <- store.DeleteUser(ctx, userID) }()
	require.Eventually(t, func() bool { return len(deleted) == 1 || blockedBehind(store, holder, 2) == 1 },
		5*time.Second, 10*time.Millisecond, "the delete neither finished nor queued behind the start")

	release()

	// A deadlock comes back from one of the two as SQLSTATE 40P01.
	require.NoError(t, <-started)
	assert.ErrorIs(t, <-deleted, ErrUserHasTrips)
	assert.True(t, activeTripExists(t, store, userID, "bus-trip-1"))
}

// TestStore_StartTrip_WaitsForADeleteHoldingTheDriver is the other order: a
// delete holds the driver's row, as DeleteUser's DELETE does before its cascade
// reaches the assignment, when the start begins. The start must wait at the
// driver's row holding nothing the cascade needs, then find the driver gone. A
// start that took the assignment first would hold it against the cascade while
// it waited on the driver's row.
func TestStore_StartTrip_WaitsForADeleteHoldingTheDriver(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	deleteUser, err := dedicatedConn(t).Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = deleteUser.Rollback(context.Background()) })
	_, err = deleteUser.Exec(ctx, "SELECT 1 FROM users WHERE id = $1 FOR UPDATE", userID)
	require.NoError(t, err)
	var deletePID int
	require.NoError(t, deleteUser.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&deletePID))

	started := make(chan error, 1)
	go func() {
		_, err := store.StartTrip(ctx, userID, "bus-trip-1", "R1", "T1")
		started <- err
	}()
	require.Eventually(t, func() bool { return blockedBehind(store, deletePID, 1) == 1 },
		5*time.Second, 10*time.Millisecond, "the start never waited for the driver's row")

	// A deadlock comes back from this delete or from the start as SQLSTATE 40P01.
	_, err = deleteUser.Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	require.NoError(t, err)
	require.NoError(t, deleteUser.Commit(ctx))

	assert.ErrorIs(t, <-started, ErrNotAssigned)
	assert.False(t, activeTripExists(t, store, userID, "bus-trip-1"))
}

func TestListTrips_StartDateFiltersUseTheAgencyClock(t *testing.T) {
	db := storetest.New(t)
	storetest.ClearTripTestData(t, db)
	t.Cleanup(func() { storetest.ClearTripTestData(t, db) })
	ctx := context.Background()
	driver := storetest.SetupTripUser(t, db, "Night Driver", "trip-dates@test.com", "bus-dates", "Night Bus")
	loc, err := time.LoadLocation("America/Havana")
	require.NoError(t, err)
	date := time.Date(2024, 11, 3, 0, 0, 0, 0, time.UTC)

	insertTrip := func(start time.Time) int64 {
		t.Helper()
		var id int64
		err := db.Pool().QueryRow(ctx, `INSERT INTO trips
		    (user_id, vehicle_id, route_id, start_time, end_time, status)
		    VALUES ($1, 'bus-dates', 'night', $2, $2::timestamptz + interval '1 hour', 'completed')
		    RETURNING id`, driver, start).Scan(&id)
		require.NoError(t, err)
		return id
	}

	before := insertTrip(date.Add(4*time.Hour - time.Second))
	first := insertTrip(date.Add(4*time.Hour + 15*time.Minute))
	second := insertTrip(date.Add(5*time.Hour + 15*time.Minute))
	last := insertTrip(date.Add(29*time.Hour - time.Second))
	after := insertTrip(date.Add(29 * time.Hour))
	require.Equal(t, "00:15", date.Add(4*time.Hour+15*time.Minute).In(loc).Format("15:04"))
	require.Equal(t, "00:15", date.Add(5*time.Hour+15*time.Minute).In(loc).Format("15:04"))

	filters := model.TripFilter{
		VehicleID: "bus-dates", Status: "completed", Q: "night", Limit: 10,
		StartedFrom: &date, StartedThrough: &date, StartDateLocation: loc,
	}
	ids := func(filter model.TripFilter) []int64 {
		t.Helper()
		trips, err := db.ListTrips(ctx, filter)
		require.NoError(t, err)
		out := make([]int64, 0, len(trips))
		for _, trip := range trips {
			out = append(out, trip.ID)
		}
		return out
	}

	assert.Equal(t, []int64{last, second, first}, ids(filters), "include both occurrences of 00:15")
	page := filters
	page.Limit, page.Offset = 1, 1
	assert.Equal(t, []int64{second}, ids(page))
	firstDay := filters
	firstDay.StartedThrough = nil
	assert.Equal(t, []int64{after, last, second, first}, ids(firstDay))
	lastDay := filters
	lastDay.StartedFrom = nil
	assert.Equal(t, []int64{last, second, first, before}, ids(lastDay))
}
