package store_test

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/migrations"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

const lastSeenMigration = 26

// TestMigration_LastSeenUpAndDown: up, stamping last_seen_at leaves
// updated_at alone while an edit still moves it; down, the column is gone and
// the trigger stamps every update again; and it goes up a second time.
func TestMigration_LastSeenUpAndDown(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	name := fmt.Sprintf("last_seen_migration_%d", time.Now().UnixNano())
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

	require.NoError(t, m.Migrate(lastSeenMigration))
	var id int64
	require.NoError(t, conn.QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash, role, updated_at) VALUES ('x', 'x@x.org', 'hash', 'driver', '2020-01-01') RETURNING id`).Scan(&id))
	updatedAt := func() time.Time {
		t.Helper()
		var at time.Time
		require.NoError(t, conn.QueryRow(ctx, `SELECT updated_at FROM users WHERE id = $1`, id).Scan(&at))
		return at
	}
	old := updatedAt()

	_, err = conn.Exec(ctx, `UPDATE users SET last_seen_at = NOW() WHERE id = $1`, id)
	require.NoError(t, err)
	assert.True(t, updatedAt().Equal(old), "stamping last_seen_at leaves updated_at alone")
	_, err = conn.Exec(ctx, `UPDATE users SET name = 'y' WHERE id = $1`, id)
	require.NoError(t, err)
	assert.True(t, updatedAt().After(old), "an edit still moves updated_at")

	require.NoError(t, m.Migrate(lastSeenMigration-1))
	var columns int
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT count(*) FROM information_schema.columns WHERE table_name = 'users' AND column_name = 'last_seen_at'`).Scan(&columns))
	assert.Zero(t, columns, "down drops the column")
	_, err = conn.Exec(ctx, `UPDATE users SET updated_at = '2020-01-01' WHERE id = $1`, id)
	require.NoError(t, err)
	assert.True(t, updatedAt().After(old), "down puts back the trigger that stamps every update")

	require.NoError(t, m.Migrate(lastSeenMigration))
}

// TestStore_UpdateUserLastSeen is the round trip behind the Users page's
// "Last seen": a new user has none, the stamp sets it to now, and it does not
// move updated_at, which an edit to the account still does.
func TestStore_UpdateUserLastSeen(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	const email = "last-seen@example.com"
	storetest.CleanupTestUsers(t, store, email)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, email) })

	created, err := store.CreateUser(ctx, "Last Seen", email, "securepass", "driver")
	require.NoError(t, err)
	find := func() UserResponse {
		t.Helper()
		users, err := store.ListUsersPage(ctx, UserFilter{Q: email, Limit: 10})
		require.NoError(t, err)
		require.Len(t, users, 1)
		return users[0]
	}

	before := find()
	assert.Nil(t, before.LastSeenAt, "a user who has never signed in has no last seen time")

	require.NoError(t, store.UpdateUserLastSeen(ctx, created.ID))
	after := find()
	require.NotNil(t, after.LastSeenAt)
	assert.WithinDuration(t, time.Now(), *after.LastSeenAt, time.Minute)
	assert.True(t, before.UpdatedAt.Equal(after.UpdatedAt), "signing in is not an edit to the account")

	_, err = store.UpdateUser(ctx, created.ID, "Renamed", email, "driver")
	require.NoError(t, err)
	edited := find()
	assert.True(t, edited.UpdatedAt.After(after.UpdatedAt), "an edit still moves updated_at")
	assert.True(t, edited.LastSeenAt.Equal(*after.LastSeenAt), "an edit is not a sign-in")
}
