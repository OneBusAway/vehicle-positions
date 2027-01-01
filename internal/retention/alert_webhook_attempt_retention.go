package retention

import (
	"context"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/config"
)

// alertWebhookAttemptPruneInterval is how often alert_webhook_attempts is
// swept: hourly, matching the other retention pruners.
const alertWebhookAttemptPruneInterval = time.Hour

// AlertWebhookAttemptPruneStore is the store behavior needed by the alert
// webhook attempt-history retention pruner.
type AlertWebhookAttemptPruneStore interface {
	PruneAlertWebhookAttempts(ctx context.Context, cutoff time.Time) (int64, error)
}

// StartAlertWebhookAttemptRetention starts deleting rows in
// alert_webhook_attempts whose started_at is older than
// ALERT_WEBHOOK_ATTEMPT_RETENTION_PERIOD. Unlike ALERT_WEBHOOK_RETENTION_PERIOD,
// it is strictly independent and never inherits LOCATION_RETENTION_PERIOD or
// ALERT_WEBHOOK_RETENTION_PERIOD. Unset or 0 disables pruning; unparseable or
// negative values log and disable pruning while allowing the server to start.
func StartAlertWebhookAttemptRetention(store AlertWebhookAttemptPruneStore) *AlertWebhookAttemptPruner {
	retention := config.EnvDurationOrDefault("ALERT_WEBHOOK_ATTEMPT_RETENTION_PERIOD", 0)
	return startSingleTableRetention("alert webhook attempt", retention, alertWebhookAttemptPruneInterval, func(ret, interval time.Duration) (*AlertWebhookAttemptPruner, error) {
		return newAlertWebhookAttemptPruner(store, ret, interval)
	})
}

// AlertWebhookAttemptPruner periodically deletes expired rows in
// alert_webhook_attempts and stamps attempts_pruned_at on affected outbox rows.
type AlertWebhookAttemptPruner struct {
	pruneRunner
	store AlertWebhookAttemptPruneStore
}

func newAlertWebhookAttemptPruner(store AlertWebhookAttemptPruneStore, retention, interval time.Duration) (*AlertWebhookAttemptPruner, error) {
	if err := validatePositiveRetentionAndInterval("alert webhook attempt", retention, interval); err != nil {
		return nil, err
	}

	p := &AlertWebhookAttemptPruner{
		pruneRunner: newPruneRunner(retention, interval),
		store:       store,
	}
	p.start(p.prune)
	return p, nil
}

// Stats returns execution runs and deleted row counts for Prometheus metrics.
func (p *AlertWebhookAttemptPruner) Stats() PrunerStats {
	if p == nil {
		return PrunerStats{}
	}
	return p.stats()
}

func (p *AlertWebhookAttemptPruner) prune(ctx context.Context) {
	p.pruneSingleTable(ctx, "alert webhook attempt retention prune failed", "pruned expired alert webhook attempt rows", p.store.PruneAlertWebhookAttempts)
}
