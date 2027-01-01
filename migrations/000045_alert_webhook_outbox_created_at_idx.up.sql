CREATE INDEX idx_alert_webhook_outbox_created_id
    ON alert_webhook_outbox (created_at DESC, id DESC);
