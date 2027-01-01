ALTER TABLE alert_webhook_outbox
    DROP COLUMN IF EXISTS attempts_pruned_at;

DROP TABLE IF EXISTS alert_webhook_attempts;
