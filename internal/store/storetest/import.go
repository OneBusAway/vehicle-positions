package storetest

import (
	"context"
	"crypto/rand"
	"fmt"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
)

// The import tests use vehicles named imp-* and accounts imp-*@example.org,
// and remove them before and after each test.
func NewImportTestStore(t *testing.T) *store.Store {
	t.Helper()
	store := New(t)
	cleanup := func() {
		ctx := context.Background()
		_, err := store.Pool().Exec(ctx, `DELETE FROM user_vehicles WHERE vehicle_id LIKE 'imp-%'
			OR user_id IN (SELECT id FROM users WHERE lower(email) LIKE 'imp-%@example.org')`)
		require.NoError(t, err)
		_, err = store.Pool().Exec(ctx, `DELETE FROM users WHERE lower(email) LIKE 'imp-%@example.org'`)
		require.NoError(t, err)
		_, err = store.Pool().Exec(ctx, `DELETE FROM vehicles WHERE id LIKE 'imp-%'`)
		require.NoError(t, err)
		_, err = store.Pool().Exec(ctx, `DELETE FROM import_confirmations`)
		require.NoError(t, err)
	}
	cleanup()
	t.Cleanup(cleanup)
	return store
}

// AddImportVehicle adds the vehicle id, active or not.
func AddImportVehicle(t *testing.T, store *store.Store, id, label string, active bool) {
	t.Helper()
	ctx := context.Background()
	created, err := store.CreateVehicle(ctx, id, label, "")
	require.NoError(t, err)
	require.True(t, created)
	require.NoError(t, store.SetVehicleActive(ctx, id, active))
}

// AddImportUser adds an account and returns its id.
func AddImportUser(t *testing.T, store *store.Store, name, email, role string) int64 {
	t.Helper()
	u, err := store.CreateUser(context.Background(), name, email, "original-pass", role)
	require.NoError(t, err)
	return u.ID
}

// ImportedUser is a users row as stored, password hash included.
type ImportedUser struct {
	Name, Email, Role, Hash string
	Active                  bool
	SessionsValidAfter      pgtype.Timestamptz
}

// ReadImportedUser reads the account id as the database has it.
func ReadImportedUser(t *testing.T, store *store.Store, id int64) ImportedUser {
	t.Helper()
	var u ImportedUser
	err := store.Pool().QueryRow(context.Background(),
		`SELECT name, email, role, password_hash, active, sessions_valid_after FROM users WHERE id = $1`, id,
	).Scan(&u.Name, &u.Email, &u.Role, &u.Hash, &u.Active, &u.SessionsValidAfter)
	require.NoError(t, err)
	return u
}

// AssignedVehicles is the ids of the vehicles assigned to userID.
func AssignedVehicles(t *testing.T, store *store.Store, userID int64) []string {
	t.Helper()
	assignments, err := store.ListAssignmentsByUser(context.Background(), userID)
	require.NoError(t, err)
	ids := make([]string, 0, len(assignments))
	for _, a := range assignments {
		ids = append(ids, a.VehicleID)
	}
	return ids
}

// CountImportRows counts the vehicles, accounts and assignments the import
// tests made.
func CountImportRows(t *testing.T, store *store.Store) (vehicles, users, assignments int) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, store.Pool().QueryRow(ctx, `SELECT count(*) FROM vehicles WHERE id LIKE 'imp-%'`).Scan(&vehicles))
	require.NoError(t, store.Pool().QueryRow(ctx, `SELECT count(*) FROM users WHERE lower(email) LIKE 'imp-%@example.org'`).Scan(&users))
	require.NoError(t, store.Pool().QueryRow(ctx, `SELECT count(*) FROM user_vehicles WHERE vehicle_id LIKE 'imp-%'`).Scan(&assignments))
	return vehicles, users, assignments
}

// FailWrites installs a trigger on table that runs body for the rows when
// matches, standing in for a write that fails partway through an import.
func FailWrites(t *testing.T, store *store.Store, timing, table, when, body string) {
	t.Helper()
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, `CREATE OR REPLACE FUNCTION imp_test_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN `+body+` END $$`)
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, fmt.Sprintf(`CREATE TRIGGER imp_test_fail %s ON %s FOR EACH ROW WHEN (%s) EXECUTE FUNCTION imp_test_fail()`, timing, table, when))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := store.Pool().Exec(context.Background(), `DROP TRIGGER IF EXISTS imp_test_fail ON `+table)
		require.NoError(t, err)
		_, err = store.Pool().Exec(context.Background(), `DROP FUNCTION IF EXISTS imp_test_fail()`)
		require.NoError(t, err)
	})
}

// Statuses is the status of each of outcomes, in their order.
func Statuses(outcomes []store.ImportOutcome) []store.ImportStatus {
	s := make([]store.ImportStatus, len(outcomes))
	for i, o := range outcomes {
		s[i] = o.Status
	}
	return s
}

// NoPassword is the password source of an import that must add no account:
// it panics if asked for one.
func NoPassword() string { panic("no new account was expected") }

// NewTestPreview is a confirmed preview no import has used yet.
func NewTestPreview(t *testing.T) store.ImportPreview {
	t.Helper()
	sig := make([]byte, 32)
	rand.Read(sig)
	return store.ImportPreview{Signature: sig, Expires: time.Now().Add(store.ImportPreviewLifetime)}
}
