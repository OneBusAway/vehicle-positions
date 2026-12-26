ALTER TABLE alert_webhook_outbox
    ADD COLUMN claimed_until TIMESTAMPTZ;
