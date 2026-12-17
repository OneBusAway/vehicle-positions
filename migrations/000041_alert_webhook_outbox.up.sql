CREATE TABLE alert_webhook_outbox (
    id               BIGSERIAL   PRIMARY KEY,
    event_id         TEXT        NOT NULL UNIQUE,
    alert_history_id BIGINT      REFERENCES alert_history(id) ON DELETE SET NULL,
    event_type       TEXT        NOT NULL,
    payload          JSONB       NOT NULL,
    status           TEXT        NOT NULL DEFAULT 'pending',
    attempts         INT         NOT NULL DEFAULT 0,
    next_attempt_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_error       TEXT        NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    delivered_at     TIMESTAMPTZ
);

CREATE INDEX idx_alert_webhook_outbox_pending
    ON alert_webhook_outbox (status, next_attempt_at)
    WHERE status = 'pending';

CREATE INDEX idx_alert_webhook_outbox_alert_history
    ON alert_webhook_outbox (alert_history_id)
    WHERE alert_history_id IS NOT NULL;

CREATE INDEX idx_alert_webhook_outbox_raised
    ON alert_webhook_outbox (((payload->>'trip_id')::bigint))
    WHERE event_type = 'raised' AND status != 'failed';
