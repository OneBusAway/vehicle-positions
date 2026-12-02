package app

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

func testDatabaseURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		// CI runs a Postgres service, so an unset URL there means the service
		// went missing, and skipping would let every database test pass unrun.
		if os.Getenv("CI") == "true" {
			t.Fatal("DATABASE_URL not set on CI, so the database tests would skip instead of running")
		}
		t.Skip("DATABASE_URL not set, skipping database test")
	}
	return url
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	url := testDatabaseURL(t)

	// Use require to fail fast if store creation or migration fails
	store, err := NewStore(context.Background(), url)
	require.NoError(t, err)

	err = store.Migrate(url)
	require.NoError(t, err)

	// Ensure the connection is closed when the test finishes
	t.Cleanup(func() {
		store.Close()
	})

	return store
}

func TestStore_NewStore(t *testing.T) {
	url := testDatabaseURL(t)

	store, err := NewStore(context.Background(), url)
	assert.NoError(t, err)
	assert.NotNil(t, store)

	err = store.Migrate(url)
	assert.NoError(t, err, "Migrate should not fail")

	// This proves the schema exists without needing access to store.db
	err = store.SaveLocation(context.Background(), &model.LocationReport{
		VehicleID: "test-bus",
		Latitude:  12.34,
		Longitude: 56.78,
		Timestamp: 123456789,
	})
	assert.NoError(t, err, "Should be able to save a location after migration")
}

func TestStore_SaveLocation(t *testing.T) {
	store := newTestStore(t)
	url := testDatabaseURL(t)
	ctx := context.Background()

	store, err := NewStore(ctx, url)
	require.NoError(t, err)
	defer store.Close()

	// Clean up from prior runs
	_, err = store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	loc := &model.LocationReport{
		VehicleID: "test-bus-1",
		TripID:    "route-5",
		Latitude:  -1.29,
		Longitude: 36.82,
		Bearing:   float64ptr(180.0),
		Speed:     float64ptr(8.5),
		Accuracy:  float64ptr(12.0),
		Timestamp: 1752566400,
	}

	err = store.SaveLocation(ctx, loc)
	require.NoError(t, err)

	// Verify vehicle was created
	var vehicleID string
	err = store.pool.QueryRow(ctx, "SELECT id FROM vehicles WHERE id = $1", "test-bus-1").Scan(&vehicleID)
	require.NoError(t, err)
	assert.Equal(t, "test-bus-1", vehicleID)

	// Verify location was inserted
	var lat, lon float64
	var tripID string
	err = store.pool.QueryRow(ctx,
		"SELECT latitude, longitude, trip_id FROM location_points WHERE vehicle_id = $1",
		"test-bus-1",
	).Scan(&lat, &lon, &tripID)
	require.NoError(t, err)
	assert.Equal(t, -1.29, lat)
	assert.Equal(t, 36.82, lon)
	assert.Equal(t, "route-5", tripID)
}

func TestStore_SaveLocation_CreatesVehicleOnce(t *testing.T) {
	store := newTestStore(t)
	url := testDatabaseURL(t)
	ctx := context.Background()

	store, err := NewStore(ctx, url)
	require.NoError(t, err)
	defer store.Close()

	// Clean up
	_, err = store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	loc := &model.LocationReport{VehicleID: "test-bus-2", Latitude: 1, Longitude: 2, Timestamp: 100}

	// Save twice: the first creates the vehicle, the second must not fail
	require.NoError(t, store.SaveLocation(ctx, loc))
	require.NoError(t, store.SaveLocation(ctx, loc))

	// Should still be one vehicle
	var count int
	err = store.pool.QueryRow(ctx, "SELECT COUNT(*) FROM vehicles WHERE id = $1", "test-bus-2").Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	// And one location point: the same fix sent again is stored once
	err = store.pool.QueryRow(ctx, "SELECT COUNT(*) FROM location_points WHERE vehicle_id = $1", "test-bus-2").Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

// reportingVehicle writes a vehicle id as an admin added it an hour ago, and
// removes it and its points before and after the test.
func reportingVehicle(t *testing.T, store *Store, id string) {
	t.Helper()
	ctx := context.Background()
	remove := func() {
		for _, stmt := range []string{
			"DELETE FROM location_points WHERE vehicle_id = $1",
			"DELETE FROM vehicles WHERE id = $1",
		} {
			_, err := store.pool.Exec(ctx, stmt, id)
			require.NoError(t, err)
		}
	}
	remove()
	t.Cleanup(remove)
	_, err := store.pool.Exec(ctx, `INSERT INTO vehicles (id, label, agency_tag, created_at, updated_at)
		VALUES ($1, 'V9', 'north', NOW() - interval '1 hour', NOW() - interval '1 hour')`, id)
	require.NoError(t, err)
}

// TestStore_SaveLocation_LeavesTheVehicleRowAlone sends two reports from a
// vehicle that has a row. Neither writes to it: xmin, the transaction that
// wrote the row last, is still the admin's insert, and updated_at still says
// when the admin last changed the vehicle. An upsert made each report a new
// version of the row.
func TestStore_SaveLocation_LeavesTheVehicleRowAlone(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	const id = "veh-row-alone"
	reportingVehicle(t, store, id)

	type vehicleRow struct {
		xmin, label string
		updatedAt   time.Time
	}
	read := func() vehicleRow {
		var r vehicleRow
		require.NoError(t, store.pool.QueryRow(ctx, "SELECT xmin::text, label, updated_at FROM vehicles WHERE id = $1", id).
			Scan(&r.xmin, &r.label, &r.updatedAt))
		return r
	}
	before := read()

	now := time.Now().Unix()
	for i := range int64(2) {
		require.NoError(t, store.SaveLocation(ctx, &model.LocationReport{VehicleID: id, Latitude: 47.6, Longitude: -122.3, Timestamp: now + i}))
	}

	var points int
	require.NoError(t, store.pool.QueryRow(ctx, "SELECT count(*) FROM location_points WHERE vehicle_id = $1", id).Scan(&points))
	require.Equal(t, 2, points, "both reports were stored")
	assert.Equal(t, before, read())
}

// TestStore_SaveLocation_DoesNotWaitOnTheVehicleRow sends a report while
// another transaction holds the vehicle's row and has not committed. The
// report's foreign key check takes KEY SHARE, which neither hold blocks; the
// upsert this replaced locked the row to update it, so it waited for the
// holder to commit.
func TestStore_SaveLocation_DoesNotWaitOnTheVehicleRow(t *testing.T) {
	store := newTestStore(t)
	const id = "veh-row-held"
	for _, tc := range []struct {
		name string
		hold func(context.Context, *db.Queries) error
	}{
		{"an admin's edit of the vehicle", func(ctx context.Context, q *db.Queries) error {
			_, err := q.UpdateVehicleInfo(ctx, db.UpdateVehicleInfoParams{ID: id, Label: "V9 renamed", AgencyTag: "north"})
			return err
		}},
		{"a trip start's or an assignment's check of the vehicle", func(ctx context.Context, q *db.Queries) error {
			_, err := q.GetVehicleActiveForShare(ctx, id)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reportingVehicle(t, store, id)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			holder, err := dedicatedConn(t).Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			require.NoError(t, tc.hold(ctx, db.New(holder)))
			var pid int
			require.NoError(t, holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))

			saved := make(chan error, 1)
			go func() {
				saved <- store.SaveLocation(ctx, &model.LocationReport{VehicleID: id, Latitude: 47.6, Longitude: -122.3, Timestamp: time.Now().Unix()})
			}()
			require.Eventually(t, func() bool { return len(saved) == 1 || blockedBehind(store, pid, 1) == 1 },
				5*time.Second, 10*time.Millisecond, "the report neither finished nor waited on the held row")
			finished := len(saved) == 1

			require.NoError(t, holder.Rollback(ctx))
			require.NoError(t, <-saved)
			assert.True(t, finished, "the report waited for the holder to commit")
		})
	}
}

// onActiveTrips gives every vehicle in the table an active trip, each under a
// driver of its own (a driver holds one active trip at a time). A vehicle
// reports only while one of its trips is active, and GetRecentLocations seeds
// no other. The trips and drivers are removed when the test ends, so a later
// test can still clear the vehicles.
func onActiveTrips(t *testing.T, store *Store) {
	t.Helper()
	ctx := context.Background()
	rows, err := store.pool.Query(ctx, "SELECT id FROM vehicles WHERE id NOT IN (SELECT vehicle_id FROM trips WHERE status = 'active')")
	require.NoError(t, err)
	vehicleIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	for _, vehicleID := range vehicleIDs {
		var userID int64
		email := fmt.Sprintf("seed-%s-%d@test.com", vehicleID, time.Now().UnixNano())
		require.NoError(t, store.pool.QueryRow(ctx,
			"INSERT INTO users (name, email, password_hash) VALUES ('Seed Driver', $1, 'x') RETURNING id", email).Scan(&userID))
		_, err := store.pool.Exec(ctx, "INSERT INTO trips (user_id, vehicle_id) VALUES ($1, $2)", userID, vehicleID)
		require.NoError(t, err)
		// Its own connection: some callers close their store before cleanups run.
		url := testDatabaseURL(t)
		t.Cleanup(func() {
			conn, err := pgx.Connect(context.Background(), url)
			require.NoError(t, err)
			defer conn.Close(context.Background())
			_, err = conn.Exec(context.Background(), "DELETE FROM trips WHERE user_id = $1", userID)
			require.NoError(t, err)
			_, err = conn.Exec(context.Background(), "DELETE FROM users WHERE id = $1", userID)
			require.NoError(t, err)
		})
	}
}

func TestStore_GetRecentLocations(t *testing.T) {
	store := newTestStore(t)
	url := testDatabaseURL(t)
	ctx := context.Background()

	store, err := NewStore(ctx, url)
	require.NoError(t, err)
	defer store.Close()

	// Clean up
	_, err = store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	now := time.Now()

	// Insert an old location that should be filtered out
	_, err = store.pool.Exec(ctx, "INSERT INTO vehicles (id) VALUES ('bus-stale')")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "INSERT INTO location_points (vehicle_id, trip_id, latitude, longitude, timestamp, received_at) VALUES ('bus-stale', '', 1, 1, 1, $1)", now.Add(-10*time.Minute))
	require.NoError(t, err)

	// Insert a recent location that should be included
	_, err = store.pool.Exec(ctx, "INSERT INTO vehicles (id) VALUES ('bus-fresh')")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "INSERT INTO location_points (vehicle_id, trip_id, latitude, longitude, timestamp, received_at) VALUES ('bus-fresh', 'route-1', 2, 2, 2, $1)", now)
	require.NoError(t, err)

	// Insert an even more recent location for the same vehicle to test DISTINCT ON
	_, err = store.pool.Exec(ctx, "INSERT INTO location_points (vehicle_id, trip_id, latitude, longitude, timestamp, received_at) VALUES ('bus-fresh', 'route-1', 3, 3, 3, $1)", now.Add(1*time.Minute))
	require.NoError(t, err)

	// Query with a 5-minute staleness threshold
	cutoff := now.Add(-5 * time.Minute)
	onActiveTrips(t, store)
	locs, err := store.GetRecentLocations(ctx, cutoff)
	require.NoError(t, err)

	require.Len(t, locs, 1, "should only return 1 active vehicle")
	assert.Equal(t, "bus-fresh", locs[0].VehicleID)
	assert.Equal(t, float64(3), locs[0].Latitude, "should return the most recent point for the vehicle")
	assert.WithinDuration(t, now.Add(time.Minute), locs[0].ReceivedAt, time.Millisecond,
		"the seed carries when the point was received, which the tracker counts staleness from")
}

func TestStore_SaveLocation_CheckConstraints(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	tests := []struct {
		name      string
		loc       model.LocationReport
		vehicleID string
	}{
		{"empty vehicle ID", model.LocationReport{VehicleID: "", Latitude: 1, Longitude: 1, Timestamp: 1}, ""},
		{"latitude too high", model.LocationReport{VehicleID: "v", Latitude: 91, Longitude: 1, Timestamp: 1}, "v"},
		{"latitude too low", model.LocationReport{VehicleID: "v", Latitude: -91, Longitude: 1, Timestamp: 1}, "v"},
		{"longitude too high", model.LocationReport{VehicleID: "v", Latitude: 1, Longitude: 181, Timestamp: 1}, "v"},
		{"longitude too low", model.LocationReport{VehicleID: "v", Latitude: 1, Longitude: -181, Timestamp: 1}, "v"},
		{"zero timestamp", model.LocationReport{VehicleID: "v", Latitude: 1, Longitude: 1, Timestamp: 0}, "v"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := store.SaveLocation(ctx, &tt.loc)
			assert.Error(t, err)

			// Verify rollback: no stale vehicle or location rows were left behind
			if tt.vehicleID != "" {
				var count int
				err = store.pool.QueryRow(ctx, "SELECT COUNT(*) FROM vehicles WHERE id = $1", tt.vehicleID).Scan(&count)
				require.NoError(t, err)
				assert.Equal(t, 0, count, "transaction should have rolled back, no vehicle row expected")
			}
		})
	}
}

func TestStore_SaveLocation_NullableFieldRoundTrip(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	_, err := store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	loc := &model.LocationReport{
		VehicleID: "bus-nullable",
		TripID:    "route-1",
		Latitude:  -1.29,
		Longitude: 36.82,
		Bearing:   float64ptr(180.5),
		Speed:     float64ptr(8.5),
		Accuracy:  float64ptr(12.0),
		Timestamp: 1752566400,
	}

	err = store.SaveLocation(ctx, loc)
	require.NoError(t, err)

	cutoff := time.Now().Add(-5 * time.Minute)
	onActiveTrips(t, store)
	locs, err := store.GetRecentLocations(ctx, cutoff)
	require.NoError(t, err)
	require.Len(t, locs, 1)

	// updated as pointer fields, so we can distinguish between null and zero values
	require.NotNil(t, locs[0].Bearing)
	assert.Equal(t, 180.5, *locs[0].Bearing, "bearing should round-trip through save and read")

	require.NotNil(t, locs[0].Speed)
	assert.Equal(t, 8.5, *locs[0].Speed, "speed should round-trip through save and read")

	require.NotNil(t, locs[0].Accuracy)
	assert.Equal(t, 12.0, *locs[0].Accuracy, "accuracy should round-trip through save and read")
}

func TestStore_Migrate_Idempotent(t *testing.T) {
	store := newTestStore(t)
	err := store.Migrate(testDatabaseURL(t))
	assert.NoError(t, err, "second Migrate call should succeed")
}

func TestStore_SaveLocation_DriverIDPersisted(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	_, err := store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	loc := &model.LocationReport{
		VehicleID: "bus-driver-test",
		Latitude:  1.0,
		Longitude: 2.0,
		Timestamp: time.Now().Unix(),
		DriverID:  "99",
	}

	err = store.SaveLocation(ctx, loc)
	require.NoError(t, err)

	var driverID string
	err = store.pool.QueryRow(ctx,
		"SELECT driver_id FROM location_points WHERE vehicle_id = $1",
		"bus-driver-test",
	).Scan(&driverID)
	require.NoError(t, err)
	assert.Equal(t, "99", driverID, "driver_id must be persisted to location_points")
}

func TestStore_SaveLocation_DriverIDDefaultsToEmpty(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	_, err := store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	loc := &model.LocationReport{
		VehicleID: "bus-no-driver",
		Latitude:  1.0,
		Longitude: 2.0,
		Timestamp: time.Now().Unix(),
		// DriverID intentionally omitted
	}

	err = store.SaveLocation(ctx, loc)
	require.NoError(t, err)

	var driverID string
	err = store.pool.QueryRow(ctx,
		"SELECT driver_id FROM location_points WHERE vehicle_id = $1",
		"bus-no-driver",
	).Scan(&driverID)
	require.NoError(t, err)
	assert.Equal(t, "", driverID, "driver_id must default to empty string when not set")
}

func TestStore_GetRecentLocations_ReturnsDriverID(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	_, err := store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	loc := &model.LocationReport{
		VehicleID: "bus-driver-recent",
		Latitude:  1.0,
		Longitude: 2.0,
		Timestamp: time.Now().Unix(),
		DriverID:  "77",
	}
	err = store.SaveLocation(ctx, loc)
	require.NoError(t, err)

	cutoff := time.Now().Add(-5 * time.Minute)
	onActiveTrips(t, store)
	locs, err := store.GetRecentLocations(ctx, cutoff)
	require.NoError(t, err)
	require.Len(t, locs, 1)
	assert.Equal(t, "77", locs[0].DriverID, "driver_id must round-trip through save and GetRecentLocations")
}

// The tracker is seeded from GetRecentLocations at startup, and feeds.BuildFeed turns
// what it holds into a TripDescriptor, so a field that does not survive this
// round trip is a field the feed stops publishing after a restart.
func TestStore_GetRecentLocations_ReturnsTripContext(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	_, err := store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	loc := &model.LocationReport{
		VehicleID: "bus-trip-context",
		TripID:    "T1",
		RouteID:   "R1",
		StartDate: "20260906",
		Latitude:  1.0,
		Longitude: 2.0,
		Timestamp: time.Now().Unix(),
		DriverID:  "77",
	}
	require.NoError(t, store.SaveLocation(ctx, loc))

	onActiveTrips(t, store)
	locs, err := store.GetRecentLocations(ctx, time.Now().Add(-5*time.Minute))
	require.NoError(t, err)
	require.Len(t, locs, 1)
	assert.Equal(t, "T1", locs[0].TripID, "trip_id must round-trip through save and GetRecentLocations")
	assert.Equal(t, "R1", locs[0].RouteID, "route_id must round-trip through save and GetRecentLocations")
	assert.Equal(t, "20260906", locs[0].StartDate, "start_date must round-trip through save and GetRecentLocations")
}

// The tracker is seeded from GetRecentLocations at startup, so a label that
// does not survive this round trip drops out of the feed after a restart until
// the vehicle's next report. A vehicle with no label must stay unlabelled.
func TestStore_GetRecentLocations_ReturnsVehicleLabel(t *testing.T) {
	store := newTestStore(t)
	clearTripTestData(t, store)
	t.Cleanup(func() { clearTripTestData(t, store) })
	ctx := context.Background()

	_, err := store.UpsertVehicle(ctx, "bus-labelled", "Bus 42", "")
	require.NoError(t, err)
	now := time.Now().Unix()
	for _, id := range []string{"bus-labelled", "bus-unlabelled"} {
		require.NoError(t, store.SaveLocation(ctx, &model.LocationReport{VehicleID: id, Latitude: 1, Longitude: 2, Timestamp: now}))
	}
	onActiveTrips(t, store)

	locs, err := store.GetRecentLocations(ctx, time.Now().Add(-5*time.Minute))
	require.NoError(t, err)
	labels := make(map[string]string, len(locs))
	for _, loc := range locs {
		labels[loc.VehicleID] = loc.VehicleLabel
	}
	assert.Equal(t, map[string]string{"bus-labelled": "Bus 42", "bus-unlabelled": ""}, labels)

	// main seeds the tracker by passing each of these rows to Update.
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	for _, loc := range locs {
		tracker.Update(loc)
	}
	published := make(map[string]*string)
	for _, e := range feeds.BuildFeed(tracker.ActiveVehicles(), nil).Entity {
		published[e.GetId()] = e.Vehicle.Vehicle.Label
	}
	assert.Equal(t, map[string]*string{"bus-labelled": proto.String("Bus 42"), "bus-unlabelled": nil}, published)
}

// A driver who knows only the route is the case that degrades worst: route_id is
// the only thing a consumer can match on, and losing it leaves feeds.BuildFeed with
// nothing to put in a TripDescriptor at all.
func TestStore_GetRecentLocations_ReturnsRouteOnlyTripContext(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	_, err := store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	loc := &model.LocationReport{
		VehicleID: "bus-route-only",
		RouteID:   "R1",
		StartDate: "20260906",
		Latitude:  1.0,
		Longitude: 2.0,
		Timestamp: time.Now().Unix(),
	}
	require.NoError(t, store.SaveLocation(ctx, loc))

	onActiveTrips(t, store)
	locs, err := store.GetRecentLocations(ctx, time.Now().Add(-5*time.Minute))
	require.NoError(t, err)
	require.Len(t, locs, 1)
	require.Empty(t, locs[0].TripID)

	// The seeded report must still produce a TripDescriptor, which is what
	// feeds.BuildFeed omits when both trip_id and route_id are empty.
	feed := feeds.BuildFeed([]*tracking.VehicleState{{
		VehicleID: locs[0].VehicleID,
		TripID:    locs[0].TripID,
		RouteID:   locs[0].RouteID,
		StartDate: locs[0].StartDate,
		Latitude:  locs[0].Latitude,
		Longitude: locs[0].Longitude,
		Timestamp: locs[0].Timestamp,
	}}, nil)
	require.Len(t, feed.Entity, 1)
	trip := feed.Entity[0].Vehicle.Trip
	require.NotNil(t, trip, "a seeded route-only vehicle must still carry a TripDescriptor")
	assert.Equal(t, "R1", trip.GetRouteId())
	assert.Equal(t, "20260906", trip.GetStartDate())
}

func TestStore_SaveLocation_MissingOptionalFieldsStoredAsNull(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	_, err := store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)

	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	loc := &model.LocationReport{
		VehicleID: "bus-null",
		Latitude:  1,
		Longitude: 2,
		Timestamp: 100,
	}

	err = store.SaveLocation(ctx, loc)
	require.NoError(t, err)

	// Verify that the nullable fields are actually null in the database, not just zero
	onActiveTrips(t, store)
	locs, err := store.GetRecentLocations(ctx, time.Now().Add(-5*time.Minute))
	require.NoError(t, err)
	require.Len(t, locs, 1)

	assert.Nil(t, locs[0].Bearing)
	assert.Nil(t, locs[0].Speed)
	assert.Nil(t, locs[0].Accuracy)
}

func TestStore_SaveLocation_ExplicitZeroOptionalFieldsPreserved(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	_, err := store.pool.Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)

	_, err = store.pool.Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	zero := 0.0
	loc := &model.LocationReport{
		VehicleID: "bus-zero",
		Latitude:  1,
		Longitude: 2,
		Bearing:   &zero,
		Speed:     &zero,
		Accuracy:  &zero,
		Timestamp: 100,
	}

	err = store.SaveLocation(ctx, loc)
	require.NoError(t, err)

	onActiveTrips(t, store)
	locs, err := store.GetRecentLocations(ctx, time.Now().Add(-5*time.Minute))
	require.NoError(t, err)
	require.Len(t, locs, 1)

	// Verify that the explicit zero values are preserved and not treated as null
	require.NotNil(t, locs[0].Bearing)
	assert.Equal(t, 0.0, *locs[0].Bearing)

	require.NotNil(t, locs[0].Speed)
	assert.Equal(t, 0.0, *locs[0].Speed)

	require.NotNil(t, locs[0].Accuracy)
	assert.Equal(t, 0.0, *locs[0].Accuracy)
}

// TestLikeSubstringPattern pins the escaping the free-text list filters rely
// on: LIKE metacharacters must survive as literals, or a search for "bus_1"
// silently matches "bus-1" and a search for "%" matches everything. The
// mixed case guards the replacement order — the backslash rule has to run
// before the escapes it would otherwise double.
func TestLikeSubstringPattern(t *testing.T) {
	tests := []struct {
		name string
		q    string
		want string
	}{
		{"plain text", "bus", `%bus%`},
		{"underscore is literal", "bus_1", `%bus\_1%`},
		{"percent is literal", "50%", `%50\%%`},
		{"backslash is escaped", `a\b`, `%a\\b%`},
		{"mixed metacharacters", `a\_b`, `%a\\\_b%`},
		{"empty", "", `%%`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, likeSubstringPattern(tt.q))
		})
	}
}
