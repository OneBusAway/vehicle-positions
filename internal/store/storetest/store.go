// Package storetest has what the store's tests and the tests of the server's
// handlers and pages share: a store on the test database, and the rows they
// set up and read through it.
package storetest

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// TestDatabaseURL is DATABASE_URL, the database the tests run on. With none
// set it skips the test, except on CI, where it fails it. It also takes the
// database's lock for this test binary (lockDatabase).
func TestDatabaseURL(t *testing.T) string {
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
	_, err := lockDatabase()
	require.NoError(t, err, "taking the test database's lock")
	return url
}

// databaseLockKey is the advisory lock the database tests of a test binary
// hold. Any number would do; this is the restructure's issue number.
const databaseLockKey = 835

const lockRetryInterval = 100 * time.Millisecond

// lockDatabase gives this test binary the test database to itself. The
// store's tests and the server's are two packages on one database, go test
// runs packages at the same time, and each clears and counts the same tables.
// So a binary's first database test takes a session lock on a connection kept
// until the binary exits, and the other package's database tests wait for it.
var lockDatabase = sync.OnceValues(func() (*pgx.Conn, error) {
	conn, err := pgx.Connect(context.Background(), os.Getenv("DATABASE_URL"))
	if err != nil {
		return nil, err
	}
	if err := waitForLock(context.Background(), conn, databaseLockKey); err != nil {
		return nil, err
	}
	return conn, nil
})

// waitForLock takes the session lock key on conn, trying again while another
// session holds it. It doesn't wait inside pg_advisory_lock: a statement
// waiting there keeps its snapshot, and CREATE INDEX CONCURRENTLY (migration
// 11) waits for every older snapshot to end. On a fresh database the binary
// holding the lock migrates, so its index build would wait for the binaries
// waiting for the lock, and they for it, until go test's timeout.
func waitForLock(ctx context.Context, conn *pgx.Conn, key int64) error {
	for {
		var locked bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&locked); err != nil {
			return err
		}
		if locked {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockRetryInterval):
		}
	}
}

// New is a store on the test database, migrated, and closed when the test
// ends.
func New(t *testing.T) *store.Store {
	t.Helper()
	url := TestDatabaseURL(t)

	// Use require to fail fast if store creation or migration fails
	store, err := store.NewStore(context.Background(), url)
	require.NoError(t, err)

	err = store.Migrate(url)
	require.NoError(t, err)

	// Ensure the connection is closed when the test finishes
	t.Cleanup(func() {
		store.Close()
	})

	return store
}

// OnActiveTrips gives every vehicle in the table an active trip, each under a
// driver of its own (a driver holds one active trip at a time). A vehicle
// reports only while one of its trips is active, and GetRecentLocations seeds
// no other. The trips and drivers are removed when the test ends, so a later
// test can still clear the vehicles.
func OnActiveTrips(t *testing.T, store *store.Store) {
	t.Helper()
	ctx := context.Background()
	rows, err := store.Pool().Query(ctx, "SELECT id FROM vehicles WHERE id NOT IN (SELECT vehicle_id FROM trips WHERE status = 'active')")
	require.NoError(t, err)
	vehicleIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	for _, vehicleID := range vehicleIDs {
		var userID int64
		email := fmt.Sprintf("seed-%s-%d@test.com", vehicleID, time.Now().UnixNano())
		require.NoError(t, store.Pool().QueryRow(ctx,
			"INSERT INTO users (name, email, password_hash) VALUES ('Seed Driver', $1, 'x') RETURNING id", email).Scan(&userID))
		_, err := store.Pool().Exec(ctx, "INSERT INTO trips (user_id, vehicle_id) VALUES ($1, $2)", userID, vehicleID)
		require.NoError(t, err)
		// Its own connection: some callers close their store before cleanups run.
		url := TestDatabaseURL(t)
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
