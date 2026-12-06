package retention

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The retention tests date their rows in 2000, before any row another test
// writes, so a cutoff there deletes only theirs and the counts are exact.

// TestAuditLogPruner_AgainstTheDatabase runs the job on the real store: a row
// older than the retention period goes on the next pass, a younger one stays.
func TestAuditLogPruner_AgainstTheDatabase(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	cutoff := time.Date(2000, 1, 2, 0, 0, 0, 0, time.UTC)
	storetest.InsertOldAuditRow(t, store, "aud-older", cutoff.Add(-24*time.Hour))
	storetest.InsertOldAuditRow(t, store, "aud-younger", cutoff.Add(24*time.Hour))

	pruner, err := newAuditLogPruner(store, time.Since(cutoff), 5*time.Millisecond)
	require.NoError(t, err)
	t.Cleanup(pruner.Stop)

	// Eventually polls from another goroutine, where a failed require could
	// not stop the test, so the poll only counts.
	require.Eventually(t, func() bool {
		var left int
		err := store.Pool().QueryRow(context.Background(),
			`SELECT count(*) FROM audit_log WHERE object_id LIKE 'aud-%' AND at < '2001-01-01'`).Scan(&left)
		return err == nil && left == 1
	}, 5*time.Second, 10*time.Millisecond, "the row older than the retention period must be deleted")
	pruner.Stop()
	assert.Equal(t, []string{"aud-younger"}, storetest.OldAuditRows(t, store))
}
