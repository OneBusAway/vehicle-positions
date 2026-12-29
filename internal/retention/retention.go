// Package retention has the background jobs that delete old data: location
// points with the cleared alerts, service days and feed health hours kept
// beside them, the audit log, expired refresh tokens and revocations, and
// delivered and failed alert webhook outbox rows.
// Each is off or on by its own setting, and each stops with Stop.
package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// LocationPruner periodically deletes location points older than the configured
// retention period, in bounded batches, until the backlog is drained.
//
// Shutdown follows the same shape as auth.VehicleRateLimiter, with one addition:
// the worker owns a cancellable context, so Stop aborts a delete already running
// on the database rather than only stopping the next one.
type LocationPruner struct {
	pruneRunner
	store     store.LocationPruneStore
	batchSize int32
}

// NewLocationPruner starts the background pruning goroutine.
//
// Retention and interval must be positive and batchSize must be at least one.
// A non-positive retention would put the cutoff at "now" and delete every stored
// location point, so invalid settings are rejected rather than defaulted.
func NewLocationPruner(store store.LocationPruneStore, retention, interval time.Duration, batchSize int32) (*LocationPruner, error) {
	if err := validatePositiveRetentionAndInterval("", retention, interval); err != nil {
		return nil, err
	}
	if batchSize < 1 {
		return nil, fmt.Errorf("prune batch size must be at least 1, got %d", batchSize)
	}

	p := &LocationPruner{
		pruneRunner: newPruneRunner(retention, interval),
		store:       store,
		batchSize:   batchSize,
	}
	p.start(p.pruneAll)
	return p, nil
}

// Stats returns execution runs and deleted row counts for Prometheus metrics.
func (p *LocationPruner) Stats() PrunerStats {
	if p == nil {
		return PrunerStats{}
	}
	return p.stats()
}

// pruneAll deletes the cleared alerts, the kept service days and the feed
// health hours from before the cutoff, then expired location points in batches until a pass removes
// fewer rows than the batch size, the store returns an error, or the pruner
// is stopped.
func (p *LocationPruner) pruneAll(ctx context.Context) {
	start := time.Now()
	cutoff := start.Add(-p.retention)
	alertsDeleted, alertsErr := p.pruneAlerts(ctx, cutoff)
	sdDeleted, sdErr := p.pruneServiceDays(ctx, cutoff)
	hhDeleted, hhErr := p.pruneHealthHours(ctx, cutoff)

	var total int64
	var pruneErr error
	for {
		if ctx.Err() != nil {
			return
		}

		deleted, err := p.store.PruneLocationPoints(ctx, cutoff, p.batchSize)
		if err != nil {
			// A delete aborted by shutdown is expected, not a failure worth
			// alarming on.
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				return
			}
			pruneErr = err
			slog.Error("location retention prune failed",
				"error", err, "cutoff", cutoff, "deleted_so_far", total)
			break
		}

		total += deleted
		if deleted < int64(p.batchSize) {
			break
		}
	}

	p.prunedRows.Add(uint64(total + alertsDeleted + sdDeleted + hhDeleted))
	if pruneErr != nil || alertsErr != nil || sdErr != nil || hhErr != nil {
		p.runsError.Add(1)
	} else {
		p.runsSuccess.Add(1)
	}

	if total > 0 {
		slog.Info("pruned expired location points",
			"deleted", total,
			"cutoff", cutoff,
			"retention", p.retention.String(),
			"duration_ms", float64(time.Since(start).Microseconds())/1000.0,
		)
	}
}

// pruneAlerts deletes the alerts that cleared before cutoff. An alert is worked
// out from its vehicle's reports, so it is kept no longer than they are. A
// day's alerts are a few rows, so one statement deletes them.
func (p *LocationPruner) pruneAlerts(ctx context.Context, cutoff time.Time) (int64, error) {
	deleted, err := p.store.PruneClearedAlerts(ctx, cutoff)
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return 0, nil
		}
		slog.Error("alert history retention prune failed", "error", err, "cutoff", cutoff)
		return 0, err
	}
	if deleted > 0 {
		slog.Info("pruned expired alert history", "deleted", deleted, "cutoff", cutoff, "retention", p.retention.String())
	}
	return deleted, nil
}

// pruneServiceDays deletes the Analytics totals of the service days before
// cutoff's. A day is worked out from its vehicles' reports, so it is kept no
// longer than they are; a day is one row.
func (p *LocationPruner) pruneServiceDays(ctx context.Context, cutoff time.Time) (int64, error) {
	deleted, err := p.store.PruneServiceDays(ctx, cutoff)
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return 0, nil
		}
		slog.Error("service day totals retention prune failed", "error", err, "cutoff", cutoff)
		return 0, err
	}
	if deleted > 0 {
		slog.Info("pruned expired service day totals", "deleted", deleted, "cutoff", cutoff, "retention", p.retention.String())
	}
	return deleted, nil
}

// pruneHealthHours deletes the Feed health hours that started before cutoff.
// An hour counts the reports whose points are kept for the retention period,
// so it is kept no longer than they are; an hour is one row.
func (p *LocationPruner) pruneHealthHours(ctx context.Context, cutoff time.Time) (int64, error) {
	deleted, err := p.store.PruneFeedHealthHours(ctx, cutoff)
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return 0, nil
		}
		slog.Error("feed health hours retention prune failed", "error", err, "cutoff", cutoff)
		return 0, err
	}
	if deleted > 0 {
		slog.Info("pruned expired feed health hours", "deleted", deleted, "cutoff", cutoff, "retention", p.retention.String())
	}
	return deleted, nil
}
