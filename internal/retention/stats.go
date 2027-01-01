package retention

// PrunerStats holds execution runs and deleted row counts for Prometheus metrics.
type PrunerStats struct {
	RunsSuccess uint64
	RunsError   uint64
	PrunedRows  uint64
}

// RetentionStats holds pruning metrics for each background pruner.
type RetentionStats struct {
	Location            PrunerStats
	AuditLog            PrunerStats
	RefreshToken        PrunerStats
	AlertWebhook        PrunerStats
	AlertWebhookAttempt PrunerStats
}

// Registry tracks the background pruners for metric exposition.
type Registry struct {
	location            *LocationPruner
	audit               *AuditLogPruner
	tokens              *TokenPruner
	alertWebhook        *AlertWebhookPruner
	alertWebhookAttempt *AlertWebhookAttemptPruner
}

// NewRegistry creates a registry tracking each pruner. Any nil pruner reports zero stats.
func NewRegistry(loc *LocationPruner, audit *AuditLogPruner, tokens *TokenPruner, webhook *AlertWebhookPruner, webhookAttempt *AlertWebhookAttemptPruner) *Registry {
	return &Registry{
		location:            loc,
		audit:               audit,
		tokens:              tokens,
		alertWebhook:        webhook,
		alertWebhookAttempt: webhookAttempt,
	}
}

// RetentionStats returns a snapshot of metrics across all registered pruners.
func (r *Registry) RetentionStats() RetentionStats {
	if r == nil {
		return RetentionStats{}
	}
	return RetentionStats{
		Location:            r.location.Stats(),
		AuditLog:            r.audit.Stats(),
		RefreshToken:        r.tokens.Stats(),
		AlertWebhook:        r.alertWebhook.Stats(),
		AlertWebhookAttempt: r.alertWebhookAttempt.Stats(),
	}
}
