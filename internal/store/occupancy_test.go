package store_test

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/migrations"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// occupancyStatusMigration adds location_points.occupancy_status.
const occupancyStatusMigration = 21

// The tracker is seeded from GetRecentLocations at startup, so the feed's
// occupancy_status has to come back after a restart the way the vehicle's
// latest report left it.
func TestStore_OccupancyStatusRoundTrip(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()
	now := time.Now().Unix()

	save := func(vehicleID string, ts int64, occupancy *string) {
		t.Helper()
		require.NoError(t, store.SaveLocation(ctx, &model.LocationReport{
			VehicleID: vehicleID, Latitude: 1, Longitude: 2, Timestamp: ts, DriverID: "7", OccupancyStatus: occupancy,
		}))
	}
	save("bus-full", now, stringptr("FULL"))
	save("bus-unsaid", now, nil)
	save("bus-cleared", now-10, stringptr("CRUSHED_STANDING_ROOM_ONLY"))
	save("bus-cleared", now, nil)

	storetest.OnActiveTrips(t, store)
	locs, err := store.GetRecentLocations(ctx, time.Now().Add(-5*time.Minute))
	require.NoError(t, err)
	byID := make(map[string]*model.LocationReport)
	for _, loc := range locs {
		byID[loc.VehicleID] = loc
	}
	require.Len(t, byID, 3)
	require.NotNil(t, byID["bus-full"].OccupancyStatus)
	assert.Equal(t, "FULL", *byID["bus-full"].OccupancyStatus)
	assert.Nil(t, byID["bus-unsaid"].OccupancyStatus)
	assert.Nil(t, byID["bus-cleared"].OccupancyStatus, "the latest report's value, not the last one that said")

	var stored *string
	require.NoError(t, store.Pool().QueryRow(ctx,
		"SELECT occupancy_status FROM location_points WHERE vehicle_id = 'bus-unsaid'").Scan(&stored))
	assert.Nil(t, stored, "a report that did not say is stored as NULL, not as an empty string")
}

// A value the handler would have refused is refused by the column too, and
// the transaction leaves nothing behind.
func TestStore_SaveLocation_RejectsUnknownOccupancyStatus(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	err := store.SaveLocation(ctx, &model.LocationReport{
		VehicleID: "bus-lower", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), OccupancyStatus: stringptr("full"),
	})
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "location_points_occupancy_status_check", pgErr.ConstraintName)

	var vehicles int
	require.NoError(t, store.Pool().QueryRow(ctx, "SELECT COUNT(*) FROM vehicles WHERE id = 'bus-lower'").Scan(&vehicles))
	assert.Zero(t, vehicles, "the vehicle upsert rolled back with the point")
}

// History uploads do not take occupancy_status, but the store keeps whatever
// a report it is handed carries, so taking it there would need no store change.
func TestStore_SaveLocationHistory_KeepsOccupancyStatus(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	userID := storetest.SetupTripUser(t, store, "Offline Driver", "offline-occupancy@test.com", "bus-off", "Bus Off")
	driverID := strconv.FormatInt(userID, 10)
	ts := time.Now().Add(-time.Hour).Unix()
	saved, err := store.SaveLocationHistory(ctx, userID, "bus-off", []*model.LocationReport{
		{VehicleID: "bus-off", DriverID: driverID, Latitude: 1, Longitude: 2, Timestamp: ts, OccupancyStatus: stringptr("STANDING_ROOM_ONLY")},
		{VehicleID: "bus-off", DriverID: driverID, Latitude: 1, Longitude: 2, Timestamp: ts + 5},
	})
	require.NoError(t, err)
	require.Equal(t, 2, saved)

	rows, err := store.Pool().Query(ctx, "SELECT occupancy_status FROM location_points WHERE vehicle_id = 'bus-off' ORDER BY timestamp")
	require.NoError(t, err)
	stored, err := pgx.CollectRows(rows, pgx.RowTo[*string])
	require.NoError(t, err)
	require.Len(t, stored, 2)
	require.NotNil(t, stored[0])
	assert.Equal(t, "STANDING_ROOM_ONLY", *stored[0])
	assert.Nil(t, stored[1])
}

// The migration runs on a database of its own: taking the shared test
// database down a version would drop the column under every other test, and
// a fresh one proves the up migration itself adds it.
func TestMigration_OccupancyStatusUpAndDown(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	name := fmt.Sprintf("occupancy_migration_%d", time.Now().UnixNano())
	_, err := store.Pool().Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := store.Pool().Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		assert.NoError(t, err)
	})
	dbURL, err := url.Parse(storetest.TestDatabaseURL(t))
	require.NoError(t, err)
	dbURL.Path = "/" + name

	src, err := iofs.New(migrations.Files, ".")
	require.NoError(t, err)
	m, err := migrate.NewWithSourceInstance("iofs", src, dbURL.String())
	require.NoError(t, err)
	t.Cleanup(func() { m.Close() })
	conn, err := pgx.Connect(ctx, dbURL.String())
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close(context.Background()) })

	hasColumn := func() bool {
		t.Helper()
		var exists bool
		require.NoError(t, conn.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'location_points' AND column_name = 'occupancy_status')`).Scan(&exists))
		return exists
	}
	timestamp := 0
	insert := func(occupancy *string) error {
		timestamp++
		_, err := conn.Exec(ctx,
			"INSERT INTO location_points (vehicle_id, latitude, longitude, timestamp, occupancy_status) VALUES ('bus-1', 1, 2, $1, $2)",
			timestamp, occupancy)
		return err
	}

	require.NoError(t, m.Migrate(occupancyStatusMigration-1))
	require.False(t, hasColumn())
	_, err = conn.Exec(ctx, "INSERT INTO vehicles (id) VALUES ('bus-1')")
	require.NoError(t, err)
	_, err = conn.Exec(ctx, "INSERT INTO location_points (vehicle_id, latitude, longitude, timestamp) VALUES ('bus-1', 1, 2, 1000)")
	require.NoError(t, err)

	require.NoError(t, m.Migrate(occupancyStatusMigration))
	require.True(t, hasColumn())
	var existing *string
	require.NoError(t, conn.QueryRow(ctx, "SELECT occupancy_status FROM location_points WHERE timestamp = 1000").Scan(&existing))
	assert.Nil(t, existing, "a row from before the migration reads as NULL")
	for _, name := range occupancyStatusNames {
		assert.NoError(t, insert(stringptr(name)), "the column must accept %s", name)
	}
	assert.NoError(t, insert(nil))
	for _, bad := range []string{"", "full", "NO_DATA_AVAILABLE", "NOT_BOARDABLE"} {
		var pgErr *pgconn.PgError
		if assert.ErrorAs(t, insert(stringptr(bad)), &pgErr, "the column must refuse %q", bad) {
			assert.Equal(t, "location_points_occupancy_status_check", pgErr.ConstraintName)
		}
	}

	require.NoError(t, m.Migrate(occupancyStatusMigration-1))
	assert.False(t, hasColumn(), "down drops the column")
	require.NoError(t, m.Migrate(occupancyStatusMigration), "up applies again after down")
	assert.True(t, hasColumn())
}
