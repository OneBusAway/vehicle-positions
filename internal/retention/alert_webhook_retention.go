package retention

import (
	"context"
	"os"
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
	return startSingleTableRetention("alert webhook", retention, alertWebhookPruneInterval, func(ret, interval time.Duration) (*AlertWebhookPruner, error) {
		return newAlertWebhookPruner(store, ret, interval)
	})
}

// AlertWebhookPruner periodically deletes delivered and failed rows in
// alert_webhook_outbox older than the retention period.
type AlertWebhookPruner struct {
	pruneRunner
	store AlertWebhookPruneStore
}

func newAlertWebhookPruner(store AlertWebhookPruneStore, retention, interval time.Duration) (*AlertWebhookPruner, error) {
	if err := validatePositiveRetentionAndInterval("alert webhook", retention, interval); err != nil {
		return nil, err
	}

	p := &AlertWebhookPruner{
		pruneRunner: newPruneRunner(retention, interval),
		store:       store,
	}
	p.start(p.prune)
	return p, nil
}

// Stats returns execution runs and deleted row counts for Prometheus metrics.
func (p *AlertWebhookPruner) Stats() PrunerStats {
	if p == nil {
		return PrunerStats{}
	}
	return p.stats()
}

func (p *AlertWebhookPruner) prune(ctx context.Context) {
	p.pruneSingleTable(ctx, "alert webhook outbox retention prune failed", "pruned expired alert webhook outbox rows", p.store.PruneDeliveredAlertWebhooks)
}
