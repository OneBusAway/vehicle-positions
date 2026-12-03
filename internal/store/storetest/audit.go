package storetest

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/require"
)

// The audit log tests act on vehicles named aud-*, accounts aud-*@example.org,
// API keys named aud-* and revoked tokens aud-*, as admins aud-*@example.org,
// and remove them and most of their audit rows before and after each test.
// Each test reads only the rows written after a mark it takes, or by an admin
// only it uses.
func NewAuditTestStore(t *testing.T) *store.Store {
	t.Helper()
	store := New(t)
	ClearAuditFixture(t, store)
	t.Cleanup(func() { ClearAuditFixture(t, store) })
	return store
}

// ClearAuditFixture removes the fixture's rows, and the audit rows about
// them.
func ClearAuditFixture(t *testing.T, store *store.Store) {
	t.Helper()
	for _, stmt := range []string{
		`DELETE FROM trips WHERE vehicle_id LIKE 'aud-%'`,
		`DELETE FROM location_points WHERE vehicle_id LIKE 'aud-%'`,
		`DELETE FROM user_vehicles WHERE vehicle_id LIKE 'aud-%'`,
		`DELETE FROM users WHERE email LIKE 'aud-%@example.org'`,
		`DELETE FROM vehicles WHERE id LIKE 'aud-%'`,
		`DELETE FROM api_keys WHERE name LIKE 'aud-%'`,
		`DELETE FROM revoked_tokens WHERE jti LIKE 'aud-%'`,
		// The rows these tests' admins made, and the server's rows about
		// these vehicles: the other objects' ids are numbers no later test
		// reuses, but every test uses these names.
		`DELETE FROM audit_log WHERE actor_email LIKE 'aud-%' OR (object_type = 'vehicle' AND object_id LIKE 'aud-%')`,
	} {
		_, err := store.Pool().Exec(context.Background(), stmt)
		require.NoError(t, err)
	}
}

// AuditFixture is what each test acts on: vehicle aud-v, assigned to the
// driver Ana, a vehicle aud-v2 assigned to no one, and the API key aud-key.
// TripID is set by the cases that start a trip.
type AuditFixture struct {
	UserID int64
	KeyID  int64
	TripID int64
}

// User is Ana's account as a sign-in with its password checks it.
func (fx AuditFixture) User() *model.User {
	return &model.User{ID: fx.UserID, PasswordHash: auditFixtureHash, Role: model.RoleDriver, Active: true}
}

const auditFixtureHash = "not-a-real-hash"

// NewAuditFixture clears the last fixture and writes a new one straight to
// the tables, so making it records nothing.
func NewAuditFixture(t *testing.T, store *store.Store) AuditFixture {
	t.Helper()
	ClearAuditFixture(t, store)
	ctx := context.Background()
	var fx AuditFixture
	_, err := store.Pool().Exec(ctx, `INSERT INTO vehicles (id, label, agency_tag) VALUES ('aud-v', 'Old', 'north'), ('aud-v2', 'Spare', '')`)
	require.NoError(t, err)
	require.NoError(t, store.Pool().QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash, role) VALUES ('Ana', 'aud-ana@example.org', $1, 'driver') RETURNING id`, auditFixtureHash,
	).Scan(&fx.UserID))
	_, err = store.Pool().Exec(ctx, `INSERT INTO user_vehicles (user_id, vehicle_id) VALUES ($1, 'aud-v')`, fx.UserID)
	require.NoError(t, err)
	require.NoError(t, store.Pool().QueryRow(ctx,
		`INSERT INTO api_keys (name, key_hash) VALUES ('aud-key', md5(random()::text)) RETURNING id`,
	).Scan(&fx.KeyID))
	return fx
}

// TestAuditActor is the admin the tests make changes as. No account has its
// id, so its rows keep the email its session gives.
var TestAuditActor = audit.AuditActor{UserID: 1_000_000_041, Email: "aud-admin@example.org", IP: "198.51.100.7"}

// AsTestAdmin is a context whose changes are made as TestAuditActor.
func AsTestAdmin() context.Context {
	return context.WithValue(context.Background(), audit.AuditActorKey, TestAuditActor)
}

// LastAuditID is the newest audit row's id, 0 for none: the mark a test
// reads the rows after.
func LastAuditID(t *testing.T, store *store.Store) int64 {
	t.Helper()
	var id int64
	require.NoError(t, store.Pool().QueryRow(context.Background(), `SELECT COALESCE(max(id), 0) FROM audit_log`).Scan(&id))
	return id
}

// StoredAuditRow is an audit row as stored, its fields as JSON text and ""
// for NULL, so a test can compare them with assert.JSONEq.
type StoredAuditRow struct {
	ActorID    *int64
	ActorEmail string
	ActorIP    string
	ObjectType string
	ObjectID   string
	Action     string
	Before     string
	After      string
}

// AuditRowsAfter reads the audit rows written after mark, oldest first.
func AuditRowsAfter(t *testing.T, store *store.Store, mark int64) []StoredAuditRow {
	t.Helper()
	rows, err := store.Pool().Query(context.Background(),
		`SELECT actor_id, actor_email, actor_ip, object_type, object_id, action,
		        COALESCE(before::text, ''), COALESCE(after::text, '')
		 FROM audit_log WHERE id > $1 ORDER BY id`, mark)
	require.NoError(t, err)
	defer rows.Close()
	out := make([]StoredAuditRow, 0)
	for rows.Next() {
		var r StoredAuditRow
		require.NoError(t, rows.Scan(&r.ActorID, &r.ActorEmail, &r.ActorIP, &r.ObjectType, &r.ObjectID, &r.Action, &r.Before, &r.After))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

// AuditFixtureState is everything a change to the fixture could touch, and
// how many audit rows there are, as one string: equal before and after a
// failed change when it left nothing behind.
func AuditFixtureState(t *testing.T, store *store.Store) string {
	t.Helper()
	var state string
	require.NoError(t, store.Pool().QueryRow(context.Background(), `SELECT json_build_object(
		'vehicles', (SELECT json_agg(v ORDER BY v.id) FROM (SELECT id, label, agency_tag, active FROM vehicles WHERE id LIKE 'aud-%') v),
		'users', (SELECT json_agg(u ORDER BY u.email) FROM (SELECT email, name, role, active, password_hash, sessions_valid_after FROM users WHERE email LIKE 'aud-%@example.org') u),
		'assignments', (SELECT json_agg(a ORDER BY a.user_id, a.vehicle_id) FROM (SELECT user_id, vehicle_id FROM user_vehicles WHERE vehicle_id LIKE 'aud-%') a),
		'trips', (SELECT json_agg(x ORDER BY x.id) FROM (SELECT id, status, end_time FROM trips WHERE vehicle_id LIKE 'aud-%') x),
		'api_keys', (SELECT json_agg(k ORDER BY k.id) FROM (SELECT id, name, active FROM api_keys WHERE name LIKE 'aud-%') k),
		'refresh_tokens', (SELECT json_agg(r ORDER BY r.token_hash) FROM (SELECT token_hash, user_id FROM refresh_tokens WHERE token_hash LIKE 'aud-%') r),
		'revoked_tokens', (SELECT json_agg(v ORDER BY v.jti) FROM (SELECT jti, user_id FROM revoked_tokens WHERE jti LIKE 'aud-%') v),
		'audit_rows', (SELECT count(*) FROM audit_log)
	)::text`).Scan(&state))
	return state
}

// IDText is n as the audit log writes an id.
func IDText(n int64) string { return strconv.FormatInt(n, 10) }

// InsertOldAuditRow writes a vehicle's audit row dated at, as no store
// method can: the log dates each row itself.
func InsertOldAuditRow(t *testing.T, store *store.Store, vehicleID string, at time.Time) {
	t.Helper()
	_, err := store.Pool().Exec(context.Background(),
		`INSERT INTO audit_log (at, actor_email, actor_ip, object_type, object_id, action, after)
		 VALUES ($1, '', '', 'vehicle', $2, 'create', '{}')`, at, vehicleID)
	require.NoError(t, err)
}

// OldAuditRows lists the vehicles whose rows from 2000 are still there,
// oldest first.
func OldAuditRows(t *testing.T, store *store.Store) []string {
	t.Helper()
	rows, err := store.Pool().Query(context.Background(),
		`SELECT object_id FROM audit_log WHERE object_id LIKE 'aud-%' AND at < '2001-01-01' ORDER BY at`)
	require.NoError(t, err)
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	return ids
}
