package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/config"
)

// alertWebhookPruneInterval is how often the alert webhook outbox is swept: hourly,
// as location history and the audit log are by default.
const alertWebhookPruneInterval = time.Hour

// AlertWebhookPruneStore is the store behavior needed by the alert webhook outbox
// retention pruner.
type AlertWebhookPruneStore interface {
	PruneDeliveredAlertWebhooks(ctx context.Context, cutoff time.Time) (int64, error)
}

// StartAlertWebhookRetention starts deleting delivered and failed rows in
// alert_webhook_outbox once they are older than ALERT_WEBHOOK_RETENTION_PERIOD,
// or falls back to LOCATION_RETENTION_PERIOD when unset. Keeping them is the default:
// 0 keeps everything. A value that is not a duration is warned about and ignored;
// a negative one logs an ERROR; either way nothing is deleted. The server still starts.
func StartAlertWebhookRetention(store AlertWebhookPruneStore) *AlertWebhookPruner {
	var retention time.Duration
	if raw := os.Getenv("ALERT_WEBHOOK_RETENTION_PERIOD"); raw != "" {
		retention = config.EnvDurationOrDefault("ALERT_WEBHOOK_RETENTION_PERIOD", 0)
	} else {
		retention = config.EnvDurationOrDefault("LOCATION_RETENTION_PERIOD", 0)
	}
	if retention == 0 {
		return nil
	}
	pruner, err := newAlertWebhookPruner(store, retention, alertWebhookPruneInterval)
	if err != nil {
		slog.Error("alert webhook retention disabled: invalid configuration", "error", err)
		return nil
	}
	if alertWebhookPruneInterval > retention {
		slog.Warn("alert webhook prune interval is longer than the retention period, so rows outlive it by up to one interval",
			"interval", alertWebhookPruneInterval.String(), "retention", retention.String())
	}
	slog.Info("alert webhook retention enabled",
		"retention", retention.String(), "interval", alertWebhookPruneInterval.String())
	return pruner
}

// AlertWebhookPruner periodically deletes delivered and failed rows in
// alert_webhook_outbox older than the retention period.
type AlertWebhookPruner struct {
	store     AlertWebhookPruneStore
	retention time.Duration
	interval  time.Duration

	runsSuccess atomic.Uint64
	runsError   atomic.Uint64
	prunedRows  atomic.Uint64

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

func newAlertWebhookPruner(store AlertWebhookPruneStore, retention, interval time.Duration) (*AlertWebhookPruner, error) {
	switch {
	case retention <= 0:
		return nil, fmt.Errorf("alert webhook retention period must be positive, got %s", retention)
	case interval <= 0:
		return nil, fmt.Errorf("alert webhook prune interval must be positive, got %s", interval)
	}

	ctx, cancel := context.WithCancel(context.Background())
	p := &AlertWebhookPruner{
		store:     store,
		retention: retention,
		interval:  interval,
		ctx:       ctx,
		cancel:    cancel,
		done:      make(chan struct{}),
	}

	go p.run()
	return p, nil
}

// Stop cancels any prune already in flight and waits for the goroutine to exit.
// Safe to call more than once.
func (p *AlertWebhookPruner) Stop() {
	p.once.Do(p.cancel)
	<-p.done
}

// Stats returns execution runs and deleted row counts for Prometheus metrics.
func (p *AlertWebhookPruner) Stats() PrunerStats {
	if p == nil {
		return PrunerStats{}
	}
	return PrunerStats{
		RunsSuccess: p.runsSuccess.Load(),
		RunsError:   p.runsError.Load(),
		PrunedRows:  p.prunedRows.Load(),
	}
}

func (p *AlertWebhookPruner) run() {
	defer close(p.done)

	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			p.prune(p.ctx)
		case <-p.ctx.Done():
			return
		}
	}
}

func (p *AlertWebhookPruner) prune(ctx context.Context) {
	start := time.Now()
	cutoff := start.Add(-p.retention)

	deleted, err := p.store.PruneDeliveredAlertWebhooks(ctx, cutoff)
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return
		}
		p.runsError.Add(1)
		slog.Error("alert webhook outbox retention prune failed", "error", err, "cutoff", cutoff)
		return
	}

	p.runsSuccess.Add(1)
	p.prunedRows.Add(uint64(deleted))

	if deleted > 0 {
		slog.Info("pruned expired alert webhook outbox rows",
			"deleted", deleted,
			"cutoff", cutoff,
			"retention", p.retention.String(),
			"duration_ms", float64(time.Since(start).Microseconds())/1000.0,
		)
	}
}
