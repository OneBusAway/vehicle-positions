package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// createTestUserForAssignment inserts a user and returns the generated ID.
func createTestUserForAssignment(t *testing.T, store *Store, email string) int64 {
	t.Helper()
	ctx := context.Background()
	var id int64
	err := store.Pool().QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash, role) VALUES ($1, $2, $3, $4) RETURNING id`,
		"Test User", email,
		"$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		"driver",
	).Scan(&id)
	require.NoError(t, err)
	return id
}

// createTestVehicleForAssignment inserts a vehicle.
func createTestVehicleForAssignment(t *testing.T, store *Store, vehicleID string) {
	t.Helper()
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, `INSERT INTO vehicles (id) VALUES ($1) ON CONFLICT (id) DO NOTHING`, vehicleID)
	require.NoError(t, err)
}

// cleanupAssignmentTestData removes all test data in correct FK order.
func cleanupAssignmentTestData(t *testing.T, store *Store) {
	t.Helper()
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, "DELETE FROM user_vehicles")
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, "DELETE FROM users")
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)
}

func TestStore_CreateAssignment_RoundTrip(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t.Cleanup(func() { cleanupAssignmentTestData(t, store) })
	cleanupAssignmentTestData(t, store)

	userID := createTestUserForAssignment(t, store, "roundtrip@test.com")
	createTestVehicleForAssignment(t, store, "bus-rt-1")

	assignment, err := store.CreateAssignment(ctx, userID, "bus-rt-1")
	require.NoError(t, err)
	assert.Equal(t, userID, assignment.UserID)
	assert.Equal(t, "bus-rt-1", assignment.VehicleID)
	assert.WithinDuration(t, time.Now(), assignment.CreatedAt, 5*time.Second)

	// Verify via list by user
	byUser, err := store.ListAssignmentsByUser(ctx, userID)
	require.NoError(t, err)
	require.Len(t, byUser, 1)
	assert.Equal(t, userID, byUser[0].UserID)
	assert.Equal(t, "bus-rt-1", byUser[0].VehicleID)
	assert.Equal(t, assignment.CreatedAt.Unix(), byUser[0].CreatedAt.Unix())

	// Verify via list by vehicle
	byVehicle, err := store.ListAssignmentsByVehicle(ctx, "bus-rt-1")
	require.NoError(t, err)
	require.Len(t, byVehicle, 1)
	assert.Equal(t, userID, byVehicle[0].UserID)
}

func TestStore_CreateAssignment_Duplicate(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t.Cleanup(func() { cleanupAssignmentTestData(t, store) })
	cleanupAssignmentTestData(t, store)

	userID := createTestUserForAssignment(t, store, "dup@test.com")
	createTestVehicleForAssignment(t, store, "bus-dup")

	_, err := store.CreateAssignment(ctx, userID, "bus-dup")
	require.NoError(t, err)

	_, err = store.CreateAssignment(ctx, userID, "bus-dup")
	assert.ErrorIs(t, err, ErrAssignmentExists)

	// Verify only one row exists (no partial insert)
	var count int
	err = store.Pool().QueryRow(ctx,
		"SELECT COUNT(*) FROM user_vehicles WHERE user_id = $1 AND vehicle_id = $2",
		userID, "bus-dup",
	).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

func TestStore_DeleteAssignment_Success(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t.Cleanup(func() { cleanupAssignmentTestData(t, store) })
	cleanupAssignmentTestData(t, store)

	userID := createTestUserForAssignment(t, store, "del@test.com")
	createTestVehicleForAssignment(t, store, "bus-del")

	_, err := store.CreateAssignment(ctx, userID, "bus-del")
	require.NoError(t, err)

	err = store.DeleteAssignment(ctx, userID, "bus-del")
	require.NoError(t, err)

	// Verify it's gone
	byUser, err := store.ListAssignmentsByUser(ctx, userID)
	require.NoError(t, err)
	assert.Empty(t, byUser)
}

// TestStore_DeleteAssignment_ActiveTrip covers which running trips stop an
// unassign: only the driver's own, on that vehicle.
func TestStore_DeleteAssignment_ActiveTrip(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	tests := []struct {
		name        string
		otherDriver bool   // the trip is another driver's, not the unassigned driver's
		vehicleID   string // the vehicle the trip runs on
		ended       bool
		wantErr     error
	}{
		{name: "driver's running trip on the vehicle", vehicleID: "bus-unassign", wantErr: ErrAssignmentInUse},
		{name: "driver's ended trip on the vehicle", vehicleID: "bus-unassign", ended: true},
		{name: "driver's running trip on another vehicle", vehicleID: "bus-elsewhere"},
		{name: "another driver's running trip on the vehicle", otherDriver: true, vehicleID: "bus-unassign"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clearTripTestData(t, store)
			t.Cleanup(func() { clearTripTestData(t, store) })
			driver := setupTripUser(t, store, "Unassign Driver", "unassign-driver@test.com", "bus-unassign", "Bus U")
			createTestVehicleForAssignment(t, store, "bus-elsewhere")
			_, err := store.CreateAssignment(ctx, driver, "bus-elsewhere")
			require.NoError(t, err)
			other := setupTripUser(t, store, "Other Driver", "unassign-other@test.com", "bus-unassign", "Bus U")

			tripDriver := driver
			if tc.otherDriver {
				tripDriver = other
			}
			trip, err := store.StartTrip(ctx, tripDriver, tc.vehicleID, "R1", "T1")
			require.NoError(t, err)
			if tc.ended {
				mustEndTrip(t, store, ctx, trip.ID, tripDriver)
			}

			err = store.DeleteAssignment(ctx, driver, "bus-unassign")
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
				assert.True(t, assignmentExists(t, store, driver, "bus-unassign"), "a refused unassign must keep the assignment")
				return
			}
			require.NoError(t, err)
			assert.False(t, assignmentExists(t, store, driver, "bus-unassign"))
		})
	}
}

func TestStore_DeleteAssignment_NotFound(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	err := store.DeleteAssignment(ctx, 99999, "nonexistent")
	assert.ErrorIs(t, err, ErrAssignmentNotFound)
}

func TestStore_CreateAssignment_UserFKViolation(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t.Cleanup(func() { cleanupAssignmentTestData(t, store) })
	cleanupAssignmentTestData(t, store)

	createTestVehicleForAssignment(t, store, "bus-fk-user")

	_, err := store.CreateAssignment(ctx, 99999, "bus-fk-user")
	assert.ErrorIs(t, err, ErrUserNotFoundFK)

	// Rollback verification: no stale rows
	var count int
	err = store.Pool().QueryRow(ctx,
		"SELECT COUNT(*) FROM user_vehicles WHERE user_id = $1", int64(99999),
	).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "no stale rows should exist after FK violation")
}

func TestStore_CreateAssignment_VehicleFKViolation(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t.Cleanup(func() { cleanupAssignmentTestData(t, store) })
	cleanupAssignmentTestData(t, store)

	userID := createTestUserForAssignment(t, store, "fk-vehicle@test.com")

	_, err := store.CreateAssignment(ctx, userID, "nonexistent-vehicle")
	assert.ErrorIs(t, err, ErrVehicleNotFoundFK)

	// Rollback verification: no stale rows
	var count int
	err = store.Pool().QueryRow(ctx,
		"SELECT COUNT(*) FROM user_vehicles WHERE vehicle_id = $1", "nonexistent-vehicle",
	).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "no stale rows should exist after FK violation")
}

func TestStore_ListAssignmentsByUser_Empty(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	assignments, err := store.ListAssignmentsByUser(ctx, 99999)
	require.NoError(t, err)
	assert.NotNil(t, assignments, "must return non-nil slice")
	assert.Empty(t, assignments)
}

func TestStore_ListAssignmentsByVehicle_Empty(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	assignments, err := store.ListAssignmentsByVehicle(ctx, "nonexistent")
	require.NoError(t, err)
	assert.NotNil(t, assignments, "must return non-nil slice")
	assert.Empty(t, assignments)
}

func TestStore_ListAssignmentsByUser_MultipleVehicles(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t.Cleanup(func() { cleanupAssignmentTestData(t, store) })
	cleanupAssignmentTestData(t, store)

	userID := createTestUserForAssignment(t, store, "multi@test.com")
	createTestVehicleForAssignment(t, store, "bus-m1")
	createTestVehicleForAssignment(t, store, "bus-m2")
	createTestVehicleForAssignment(t, store, "bus-m3")

	// Insert with explicit created_at offsets to guarantee ordering without time.Sleep
	now := time.Now()
	_, err := store.Pool().Exec(ctx,
		"INSERT INTO user_vehicles (user_id, vehicle_id, created_at) VALUES ($1, $2, $3)",
		userID, "bus-m1", now.Add(-2*time.Second))
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx,
		"INSERT INTO user_vehicles (user_id, vehicle_id, created_at) VALUES ($1, $2, $3)",
		userID, "bus-m2", now.Add(-1*time.Second))
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx,
		"INSERT INTO user_vehicles (user_id, vehicle_id, created_at) VALUES ($1, $2, $3)",
		userID, "bus-m3", now)
	require.NoError(t, err)

	assignments, err := store.ListAssignmentsByUser(ctx, userID)
	require.NoError(t, err)
	require.Len(t, assignments, 3)

	// Ordered by created_at DESC — most recent first
	assert.Equal(t, "bus-m3", assignments[0].VehicleID)
	assert.Equal(t, "bus-m2", assignments[1].VehicleID)
	assert.Equal(t, "bus-m1", assignments[2].VehicleID)
}

func TestStore_ListAssignmentsByVehicle_MultipleUsers(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t.Cleanup(func() { cleanupAssignmentTestData(t, store) })
	cleanupAssignmentTestData(t, store)

	user1 := createTestUserForAssignment(t, store, "user1@test.com")
	user2 := createTestUserForAssignment(t, store, "user2@test.com")
	user3 := createTestUserForAssignment(t, store, "user3@test.com")
	createTestVehicleForAssignment(t, store, "bus-shared")

	// Insert with explicit created_at offsets to guarantee ordering without time.Sleep
	now := time.Now()
	_, err := store.Pool().Exec(ctx,
		"INSERT INTO user_vehicles (user_id, vehicle_id, created_at) VALUES ($1, $2, $3)",
		user1, "bus-shared", now.Add(-2*time.Second))
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx,
		"INSERT INTO user_vehicles (user_id, vehicle_id, created_at) VALUES ($1, $2, $3)",
		user2, "bus-shared", now.Add(-1*time.Second))
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx,
		"INSERT INTO user_vehicles (user_id, vehicle_id, created_at) VALUES ($1, $2, $3)",
		user3, "bus-shared", now)
	require.NoError(t, err)

	assignments, err := store.ListAssignmentsByVehicle(ctx, "bus-shared")
	require.NoError(t, err)
	require.Len(t, assignments, 3)

	// Ordered by created_at DESC — most recent first
	assert.Equal(t, user3, assignments[0].UserID)
	assert.Equal(t, user2, assignments[1].UserID)
	assert.Equal(t, user1, assignments[2].UserID)
}

func TestStore_CascadeDeleteUser(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t.Cleanup(func() { cleanupAssignmentTestData(t, store) })
	cleanupAssignmentTestData(t, store)

	userID := createTestUserForAssignment(t, store, "cascade-user@test.com")
	createTestVehicleForAssignment(t, store, "bus-cascade-u")

	_, err := store.CreateAssignment(ctx, userID, "bus-cascade-u")
	require.NoError(t, err)

	// Delete the user — CASCADE should remove assignment
	_, err = store.Pool().Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	require.NoError(t, err)

	// Verify assignment is gone
	var count int
	err = store.Pool().QueryRow(ctx,
		"SELECT COUNT(*) FROM user_vehicles WHERE user_id = $1", userID,
	).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "ON DELETE CASCADE should remove assignment when user is deleted")
}

func TestStore_CascadeDeleteVehicle(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t.Cleanup(func() { cleanupAssignmentTestData(t, store) })
	cleanupAssignmentTestData(t, store)

	userID := createTestUserForAssignment(t, store, "cascade-vehicle@test.com")
	createTestVehicleForAssignment(t, store, "bus-cascade-v")

	_, err := store.CreateAssignment(ctx, userID, "bus-cascade-v")
	require.NoError(t, err)

	// Delete the vehicle — CASCADE should remove assignment
	_, err = store.Pool().Exec(ctx, "DELETE FROM vehicles WHERE id = $1", "bus-cascade-v")
	require.NoError(t, err)

	// Verify assignment is gone
	var count int
	err = store.Pool().QueryRow(ctx,
		"SELECT COUNT(*) FROM user_vehicles WHERE vehicle_id = $1", "bus-cascade-v",
	).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "ON DELETE CASCADE should remove assignment when vehicle is deleted")
}

func TestPgErrorHelpers(t *testing.T) {
	tests := []struct {
		name               string
		code               string
		constraintName     string
		wantUnique         bool
		wantFK             bool
		wantConstraintName string
	}{
		{
			name:               "unique violation",
			code:               "23505",
			constraintName:     "user_vehicles_pkey",
			wantUnique:         true,
			wantFK:             false,
			wantConstraintName: "user_vehicles_pkey",
		},
		{
			name:               "FK violation user_id",
			code:               "23503",
			constraintName:     "user_vehicles_user_id_fkey",
			wantUnique:         false,
			wantFK:             true,
			wantConstraintName: "user_vehicles_user_id_fkey",
		},
		{
			name:               "FK violation vehicle_id",
			code:               "23503",
			constraintName:     "user_vehicles_vehicle_id_fkey",
			wantUnique:         false,
			wantFK:             true,
			wantConstraintName: "user_vehicles_vehicle_id_fkey",
		},
		{
			name:               "FK violation unrecognized constraint",
			code:               "23503",
			constraintName:     "user_vehicles_unknown_fkey",
			wantUnique:         false,
			wantFK:             true,
			wantConstraintName: "user_vehicles_unknown_fkey",
		},
		{
			name:               "other error code",
			code:               "42P01",
			constraintName:     "",
			wantUnique:         false,
			wantFK:             false,
			wantConstraintName: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pgErr := &pgconn.PgError{Code: tc.code, ConstraintName: tc.constraintName}
			assert.Equal(t, tc.wantUnique, isUniqueViolation(pgErr))
			assert.Equal(t, tc.wantFK, isFKViolation(pgErr))
			assert.Equal(t, tc.wantConstraintName, pgConstraintName(pgErr))
		})
	}
}

func TestPgConstraintName_NonPgError(t *testing.T) {
	err := errors.New("not a pg error")
	assert.Equal(t, "", pgConstraintName(err))
	assert.False(t, isUniqueViolation(err))
	assert.False(t, isFKViolation(err))
}

func TestClassifyAssignmentError(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		wantIs      error
		wantNoneOf  []error
		wantContain string
		wantWraps   bool
	}{
		{
			name:   "known unique constraint maps to ErrAssignmentExists",
			err:    &pgconn.PgError{Code: "23505", ConstraintName: "user_vehicles_pkey"},
			wantIs: ErrAssignmentExists,
		},
		{
			name:        "unknown unique constraint returns wrapped 500",
			err:         &pgconn.PgError{Code: "23505", ConstraintName: "user_vehicles_email_key"},
			wantNoneOf:  []error{ErrAssignmentExists, ErrUserNotFoundFK, ErrVehicleNotFoundFK},
			wantContain: "unrecognized unique constraint",
			wantWraps:   true,
		},
		{
			name:   "user FK violation maps to ErrUserNotFoundFK",
			err:    &pgconn.PgError{Code: "23503", ConstraintName: "user_vehicles_user_id_fkey"},
			wantIs: ErrUserNotFoundFK,
		},
		{
			name:   "vehicle FK violation maps to ErrVehicleNotFoundFK",
			err:    &pgconn.PgError{Code: "23503", ConstraintName: "user_vehicles_vehicle_id_fkey"},
			wantIs: ErrVehicleNotFoundFK,
		},
		{
			name:        "unknown FK constraint returns wrapped 500",
			err:         &pgconn.PgError{Code: "23503", ConstraintName: "user_vehicles_unknown_fkey"},
			wantNoneOf:  []error{ErrAssignmentExists, ErrUserNotFoundFK, ErrVehicleNotFoundFK},
			wantContain: "unrecognized FK constraint",
			wantWraps:   true,
		},
		{
			name:        "non-constraint error is wrapped generically",
			err:         errors.New("connection reset"),
			wantNoneOf:  []error{ErrAssignmentExists, ErrUserNotFoundFK, ErrVehicleNotFoundFK},
			wantContain: "create assignment",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := classifyAssignmentError(tc.err)
			require.Error(t, result)

			if tc.wantIs != nil {
				assert.ErrorIs(t, result, tc.wantIs)
			}
			for _, sentinel := range tc.wantNoneOf {
				assert.False(t, errors.Is(result, sentinel), "result must not match sentinel %v", sentinel)
			}
			if tc.wantContain != "" {
				assert.Contains(t, result.Error(), tc.wantContain)
			}
			if tc.wantWraps {
				var pgErr *pgconn.PgError
				assert.True(t, errors.As(result, &pgErr), "expected original pgError to be preserved in the wrapped error chain")
			}
		})
	}
}

func TestStore_CreateAssignment_InactiveVehicle(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	t.Cleanup(func() { cleanupAssignmentTestData(t, store) })
	cleanupAssignmentTestData(t, store)

	userID := createTestUserForAssignment(t, store, "inactive-vehicle@test.com")
	createTestVehicleForAssignment(t, store, "bus-retired")
	require.NoError(t, store.DeactivateVehicle(ctx, "bus-retired"))

	_, err := store.CreateAssignment(ctx, userID, "bus-retired")
	assert.ErrorIs(t, err, ErrVehicleInactive)

	var count int
	require.NoError(t, store.Pool().QueryRow(ctx,
		"SELECT COUNT(*) FROM user_vehicles WHERE vehicle_id = $1", "bus-retired").Scan(&count))
	assert.Zero(t, count)
}
