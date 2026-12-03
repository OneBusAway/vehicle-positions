package store_test

import (
	"context"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDatabaseAway_FromPostgres: the errors a real server gives, through the
// pool, when it ends a connection, gives up on a query, or refuses one.
func TestDatabaseAway_FromPostgres(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	_, err := store.Pool().Exec(ctx, "SELECT pg_terminate_backend(pg_backend_pid())")
	require.Error(t, err)
	assert.True(t, httpx.DatabaseAway(err), "a connection the server ended: %v", err)

	conn := dedicatedConn(t)
	_, err = conn.Exec(ctx, "SET statement_timeout = '10ms'")
	require.NoError(t, err)
	_, err = conn.Exec(ctx, "SELECT pg_sleep(5)")
	require.Error(t, err)
	assert.True(t, httpx.DatabaseAway(err), "a query that took too long: %v", err)

	_, err = store.Pool().Exec(ctx, "SELECT 1/0")
	require.Error(t, err)
	assert.False(t, httpx.DatabaseAway(err), "a query it refuses: %v", err)
}
