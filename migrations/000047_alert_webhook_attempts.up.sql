CREATE TABLE alert_webhook_attempts (
    id                  BIGSERIAL   PRIMARY KEY,
    attempt_key         TEXT        NOT NULL UNIQUE,
    outbox_id           BIGINT      NOT NULL REFERENCES alert_webhook_outbox(id) ON DELETE CASCADE,
    started_at          TIMESTAMPTZ NOT NULL,
    completed_at        TIMESTAMPTZ,
    duration_ms         BIGINT,
    http_status         INT,
    outcome             TEXT        NOT NULL DEFAULT 'in_progress',
    failure_reason      TEXT,
    retry_after_ms      BIGINT,
    retry_after_clamped BOOLEAN     NOT NULL DEFAULT FALSE,
    retry_decision      TEXT,
    next_attempt_at     TIMESTAMPTZ,

    CONSTRAINT chk_alert_webhook_attempts_key_nonempty
        CHECK (btrim(attempt_key) <> ''),
    CONSTRAINT chk_alert_webhook_attempts_completion
        CHECK (
            (completed_at IS NULL AND duration_ms IS NULL)
            OR (completed_at IS NOT NULL AND duration_ms IS NOT NULL AND duration_ms >= 0 AND completed_at >= started_at)
        ),
    CONSTRAINT chk_alert_webhook_attempts_http_status
        CHECK (http_status IS NULL OR (http_status >= 100 AND http_status <= 599)),
    CONSTRAINT chk_alert_webhook_attempts_outcome
        CHECK (outcome IN ('in_progress', 'succeeded', 'failed')),
    CONSTRAINT chk_alert_webhook_attempts_failure_reason
        CHECK (failure_reason IS NULL OR failure_reason IN (
            'encode',
            'url',
            'timeout',
            'connect',
            'tls',
            'invalid_response',
            'redirect',
            'rate_limited',
            'http_4xx',
            'http_5xx',
            'canceled',
            'other'
        )),
    CONSTRAINT chk_alert_webhook_attempts_outcome_state
        CHECK (
            (outcome = 'in_progress'
                AND completed_at IS NULL
                AND http_status IS NULL
                AND failure_reason IS NULL
                AND retry_after_ms IS NULL
                AND NOT retry_after_clamped
                AND retry_decision IS NULL
                AND next_attempt_at IS NULL)
            OR (outcome = 'succeeded'
                AND completed_at IS NOT NULL
                AND http_status IS NOT NULL
                AND http_status BETWEEN 200 AND 299
                AND failure_reason IS NULL
                AND retry_after_ms IS NULL
                AND NOT retry_after_clamped
                AND (retry_decision IS NULL OR retry_decision = 'none')
                AND next_attempt_at IS NULL)
            OR (outcome = 'failed'
                AND completed_at IS NOT NULL
                AND (http_status IS NULL OR http_status < 200 OR http_status >= 300)
                AND failure_reason IS NOT NULL)
        ),
    CONSTRAINT chk_alert_webhook_attempts_retry_after
        CHECK (
            (retry_after_ms IS NULL AND NOT retry_after_clamped)
            OR (retry_after_ms IS NOT NULL AND retry_after_ms >= 0)
        ),
    CONSTRAINT chk_alert_webhook_attempts_retry_decision
        CHECK (retry_decision IS NULL OR retry_decision IN (
            'none',
            'inline_retry',
            'retry_scheduled',
            'retry_schedule_failed',
            'exhausted',
            'terminal',
            'canceled'
        )),
    CONSTRAINT chk_alert_webhook_attempts_next_attempt
        CHECK ((COALESCE(retry_decision, '') = 'retry_scheduled') = (next_attempt_at IS NOT NULL))
);

CREATE INDEX idx_alert_webhook_attempts_outbox_started_id
    ON alert_webhook_attempts (outbox_id, started_at DESC, id DESC);

CREATE INDEX idx_alert_webhook_attempts_started_at
    ON alert_webhook_attempts (started_at);

ALTER TABLE alert_webhook_outbox
    ADD COLUMN attempts_pruned_at TIMESTAMPTZ;
