package storetest

import (
	"context"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/require"
)

// ClearTripTestData empties trips and every table holding a foreign key to
// the rows SetupTripTestData creates, in dependency order, so tests start
// from (and leave behind) a known-empty state regardless of what other
// tests in the suite do with vehicles/users.
func ClearTripTestData(t *testing.T, store *store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, table := range []string{"location_points", "trips", "user_vehicles", "vehicles", "users"} {
		_, err := store.Pool().Exec(ctx, "DELETE FROM "+table)
		require.NoError(t, err)
	}
}

// SetupTripTestData creates a user, a vehicle, and assigns them for trip tests.
// Returns the user ID.
func SetupTripTestData(t *testing.T, store *store.Store) int64 {
	t.Helper()
	ctx := context.Background()

	// Clean up in correct order (respect FK constraints), both before (in
	// case a prior test panicked before its t.Cleanup ran) and after.
	ClearTripTestData(t, store)
	t.Cleanup(func() { ClearTripTestData(t, store) })

	// Create a test user.
	var userID int64
	err := store.Pool().QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash, role)
		 VALUES ('Trip Driver', 'tripdriver@test.com', '$2a$10$dummyhash000000000000000000000000000000000000000000', 'driver')
		 RETURNING id`,
	).Scan(&userID)
	require.NoError(t, err)

	// Create a test vehicle.
	_, err = store.Pool().Exec(ctx, "INSERT INTO vehicles (id, label) VALUES ('bus-trip-1', 'Bus 1')")
	require.NoError(t, err)

	// Assign user to vehicle.
	_, err = store.Pool().Exec(ctx, "INSERT INTO user_vehicles (user_id, vehicle_id) VALUES ($1, 'bus-trip-1')", userID)
	require.NoError(t, err)

	return userID
}

// SetupTripUser creates a driver user, a vehicle (if it doesn't already
// exist), and an assignment between them, returning the user ID. Unlike
// SetupTripTestData it does not clear existing rows first — callers that
// need multiple drivers/vehicles in one test call this once per driver
// after clearing state themselves.
func SetupTripUser(t *testing.T, store *store.Store, name, email, vehicleID, vehicleLabel string) int64 {
	t.Helper()
	ctx := context.Background()

	var userID int64
	err := store.Pool().QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash, role)
		 VALUES ($1, $2, '$2a$10$dummyhash000000000000000000000000000000000000000000', 'driver')
		 RETURNING id`,
		name, email,
	).Scan(&userID)
	require.NoError(t, err)

	_, err = store.Pool().Exec(ctx,
		"INSERT INTO vehicles (id, label) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING",
		vehicleID, vehicleLabel)
	require.NoError(t, err)

	_, err = store.Pool().Exec(ctx, "INSERT INTO user_vehicles (user_id, vehicle_id) VALUES ($1, $2)", userID, vehicleID)
	require.NoError(t, err)

	return userID
}

// MustEndTrip ends a trip and fails the test if it cannot.
func MustEndTrip(t *testing.T, store *store.Store, ctx context.Context, tripID, userID int64) {
	t.Helper()
	_, err := store.EndTrip(ctx, tripID, userID, nil)
	require.NoError(t, err)
}
