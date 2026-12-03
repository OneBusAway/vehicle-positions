package apitest

import (
	"context"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// NewAwayStore is a store whose database is not there: nothing listens on port
// 1. A pool connects only when it is first asked for something.
func NewAwayStore(t *testing.T) *store.Store {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable&connect_timeout=2")
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return store.NewStoreOn(pool)
}
