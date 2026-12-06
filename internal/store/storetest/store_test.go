package storetest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A session waiting for the lock must not hold up CREATE INDEX CONCURRENTLY,
// or the binary holding the lock can't migrate a fresh database.
func TestWaitForLock_LetsAConcurrentIndexBuildFinish(t *testing.T) {
	url := TestDatabaseURL(t)
	ctx := context.Background()
	// Not databaseLockKey, which this binary holds.
	const key = databaseLockKey + 1

	holder := connect(t, url)
	_, err := holder.Exec(ctx, "SELECT pg_advisory_lock($1)", key)
	require.NoError(t, err)

	waiter := connect(t, url)
	waitCtx, stopWaiting := context.WithCancel(ctx)
	t.Cleanup(stopWaiting)
	waited := make(chan error, 1)
	go func() { waited <- waitForLock(waitCtx, waiter, key) }()
	waiterPID := waiter.PgConn().PID()
	require.Eventually(t, func() bool {
		var query string
		err := holder.QueryRow(ctx, "SELECT query FROM pg_stat_activity WHERE pid = $1", waiterPID).Scan(&query)
		return err == nil && strings.Contains(query, "advisory_lock")
	}, 5*time.Second, 10*time.Millisecond, "the waiter never asked for the lock")

	table := fmt.Sprintf("wait_for_lock_test_%d", time.Now().UnixNano())
	_, err = holder.Exec(ctx, "CREATE TABLE "+table+" (id int)")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := holder.Exec(context.Background(), "DROP TABLE "+table)
		assert.NoError(t, err)
	})
	builder := connect(t, url)
	buildCtx, cancelBuild := context.WithTimeout(ctx, 10*time.Second)
	defer cancelBuild()
	_, err = builder.Exec(buildCtx, "CREATE INDEX CONCURRENTLY ON "+table+" (id)")
	require.NoError(t, err, "the index build waited for the session waiting for the lock")

	_, err = holder.Exec(ctx, "SELECT pg_advisory_unlock($1)", key)
	require.NoError(t, err)
	select {
	case err := <-waited:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter didn't take the lock once it was free")
	}
}

// connect is a connection of its own to url, closed when the test ends.
func connect(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), url)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}
