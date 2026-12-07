package storetest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// ClearNotices removes every rider notice, as no store method can.
func ClearNotices(t *testing.T, store *store.Store) {
	t.Helper()
	_, err := store.Pool().Exec(context.Background(), "TRUNCATE rider_notice_targets, rider_notices")
	require.NoError(t, err)
}

// CountNoticeRows is how many notices and targets are stored.
func CountNoticeRows(t *testing.T, store *store.Store) (notices, targets int) {
	t.Helper()
	require.NoError(t, store.Pool().QueryRow(context.Background(),
		`SELECT (SELECT count(*) FROM rider_notices), (SELECT count(*) FROM rider_notice_targets)`).Scan(&notices, &targets))
	return notices, targets
}
