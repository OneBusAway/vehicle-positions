package storetest

import (
	"context"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/require"
)

// ClearAPIKeys removes every API key.
func ClearAPIKeys(t *testing.T, store *store.Store) {
	t.Helper()
	_, err := store.Pool().Exec(context.Background(), "DELETE FROM api_keys")
	require.NoError(t, err)
}
