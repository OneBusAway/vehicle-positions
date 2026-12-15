package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

func TestStore_PoolOptions_HeldStoreAcquireTimeout(t *testing.T) {
	url := storetest.TestDatabaseURL(t)
	ctx := context.Background()

	opts := PoolOptions{
		MaxConns:       1,
		AcquireTimeout: 50 * time.Millisecond,
	}
	s, err := NewStore(ctx, url, opts)
	require.NoError(t, err)
	defer s.Close()

	// Acquire and hold the single available connection
	heldConn, err := s.Pool().Acquire(ctx)
	require.NoError(t, err)
	defer heldConn.Release()

	// Attempt to acquire another connection with an unbounded request context
	start := time.Now()
	_, err = s.Pool().Acquire(context.Background())
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, elapsed, 500*time.Millisecond, "acquire should timeout fast, not wait on request context")
}

func TestStore_PoolOptions_StatementTimeout(t *testing.T) {
	url := storetest.TestDatabaseURL(t)
	ctx := context.Background()

	opts := PoolOptions{
		StatementTimeout: 200 * time.Millisecond,
	}
	s, err := NewStore(ctx, url, opts)
	require.NoError(t, err)
	defer s.Close()

	var timeoutStr string
	err = s.Pool().QueryRow(ctx, "SHOW statement_timeout").Scan(&timeoutStr)
	require.NoError(t, err)
	assert.Equal(t, "200ms", timeoutStr)

	// Running a query longer than statement_timeout should be canceled by postgres
	_, err = s.Pool().Exec(ctx, "SELECT pg_sleep(1)")
	require.Error(t, err)
}
