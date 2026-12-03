package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStore_PruneAuditLog deletes the rows written before the cutoff and
// keeps the rest, one at the cutoff included, with the trigger that refuses
// UPDATE in place: it refuses only UPDATE, so retention can delete.
func TestStore_PruneAuditLog(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx := context.Background()

	var triggers int
	require.NoError(t, store.Pool().QueryRow(ctx,
		`SELECT count(*) FROM pg_trigger WHERE tgrelid = 'audit_log'::regclass AND tgname = 'audit_log_refuse_update'`).Scan(&triggers))
	require.Equal(t, 1, triggers, "the delete must run against the table as migrated, trigger and all")

	cutoff := time.Date(2000, 1, 2, 0, 0, 0, 0, time.UTC)
	storetest.InsertOldAuditRow(t, store, "aud-older", cutoff.Add(-24*time.Hour))
	storetest.InsertOldAuditRow(t, store, "aud-at-cutoff", cutoff)
	storetest.InsertOldAuditRow(t, store, "aud-newer", cutoff.Add(time.Second))

	deleted, err := store.PruneAuditLog(ctx, cutoff)
	require.NoError(t, err)
	assert.Equal(t, int64(1), deleted)
	assert.Equal(t, []string{"aud-at-cutoff", "aud-newer"}, storetest.OldAuditRows(t, store))

	deleted, err = store.PruneAuditLog(ctx, cutoff)
	require.NoError(t, err)
	assert.Zero(t, deleted, "a second pass finds nothing left to delete")
}
