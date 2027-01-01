package retention

import (
	"context"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/config"
)

// auditLogPruneInterval is how often the audit log is swept: hourly, as
// location history is by default. It has no setting of its own: the log
// gains a row for each admin change and each sign-in, failed sign-in and
// sign-out of an admin or a viewer, so an hour either way changes nothing.
const auditLogPruneInterval = time.Hour

// StartAuditLogRetention starts deleting the audit log's rows once they are
// older than AUDIT_LOG_RETENTION_PERIOD, and returns nil when every row is
// kept. Keeping them is the default, as it is for location history: unset or
// 0 keeps everything. A value that is not a duration is warned about and
// ignored, as every duration setting's is, and a negative one logs an ERROR;
// either way nothing is deleted, the safe direction for a record of changes.
// The server still starts, as it does on a bad LOCATION_RETENTION_PERIOD. A
// period shorter than the hourly pass is warned about, as that setting's is:
// rows outlive it by up to one pass.
func StartAuditLogRetention(store audit.AuditLogPruneStore) *AuditLogPruner {
	retention := config.EnvDurationOrDefault("AUDIT_LOG_RETENTION_PERIOD", 0)
	return startSingleTableRetention("audit log", retention, auditLogPruneInterval, func(ret, interval time.Duration) (*AuditLogPruner, error) {
		return newAuditLogPruner(store, ret, interval)
	})
}

// AuditLogPruner periodically deletes the audit log's rows older than the
// retention period.
//
// The lifecycle is LocationPruner's: the worker owns a cancellable context, so
// Stop aborts a delete already running on the database rather than only
// stopping the next one.
type AuditLogPruner struct {
	pruneRunner
	store audit.AuditLogPruneStore
}

// newAuditLogPruner starts the background pruning goroutine.
//
// Retention and interval must be positive. A non-positive retention would put
// the cutoff at "now" or later and delete the whole log, and a non-positive
// interval would panic time.NewTicker, so both are rejected rather than
// defaulted.
func newAuditLogPruner(store audit.AuditLogPruneStore, retention, interval time.Duration) (*AuditLogPruner, error) {
	if err := validatePositiveRetentionAndInterval("audit log", retention, interval); err != nil {
		return nil, err
	}

	p := &AuditLogPruner{
		pruneRunner: newPruneRunner(retention, interval),
		store:       store,
	}
	p.start(p.prune)
	return p, nil
}

// Stats returns execution runs and deleted row counts for Prometheus metrics.
func (p *AuditLogPruner) Stats() PrunerStats {
	if p == nil {
		return PrunerStats{}
	}
	return p.stats()
}

// prune deletes every row older than the retention period in one statement.
// Unlike LocationPruner it does not batch: the log gains a few rows a day,
// plus one for each row a CSV import writes, each time a script signs in as an
// admin, and two every failedSignInWindow for each address guessing at an
// account's password, so even the first pass after retention is turned on is a
// short delete.
func (p *AuditLogPruner) prune(ctx context.Context) {
	p.pruneSingleTable(ctx, "audit log retention prune failed", "pruned expired audit log rows", p.store.PruneAuditLog)
}
