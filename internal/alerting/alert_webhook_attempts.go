package alerting

import "time"

// Webhook attempt outcome values matching migration 000047.
const (
	WebhookAttemptInProgress = "in_progress"
	WebhookAttemptSucceeded  = "succeeded"
	WebhookAttemptFailed     = "failed"
)

// Fixed sanitized failure reasons matching migration 000047.
const (
	WebhookFailureEncode          = "encode"
	WebhookFailureURL             = "url"
	WebhookFailureTimeout         = "timeout"
	WebhookFailureConnect         = "connect"
	WebhookFailureTLS             = "tls"
	WebhookFailureInvalidResponse = "invalid_response"
	WebhookFailureRedirect        = "redirect"
	WebhookFailureRateLimited     = "rate_limited"
	WebhookFailureHTTP4xx         = "http_4xx"
	WebhookFailureHTTP5xx         = "http_5xx"
	WebhookFailureCanceled        = "canceled"
	WebhookFailureOther           = "other"
)

// Webhook attempt retry decision values matching migration 000047.
const (
	WebhookRetryDecisionNone           = "none"
	WebhookRetryDecisionInlineRetry    = "inline_retry"
	WebhookRetryDecisionScheduled      = "retry_scheduled"
	WebhookRetryDecisionScheduleFailed = "retry_schedule_failed"
	WebhookRetryDecisionExhausted      = "exhausted"
	WebhookRetryDecisionTerminal       = "terminal"
	WebhookRetryDecisionCanceled       = "canceled"
)

// Pagination bounds for ListAlertWebhookAttempts.
const (
	DefaultWebhookAttemptLimit = 20
	MaxWebhookAttemptLimit     = 100
)

// WebhookAttempt is a single persisted HTTP delivery attempt for an outbox row.
type WebhookAttempt struct {
	ID                int64
	AttemptKey        string
	OutboxID          int64
	StartedAt         time.Time
	CompletedAt       *time.Time
	DurationMs        *int64
	HTTPStatus        *int
	Outcome           string
	FailureReason     string
	RetryAfterMs      *int64
	RetryAfterClamped bool
	RetryDecision     string
	NextAttemptAt     *time.Time
}

// WebhookAttemptCompletion records the observed result of an in-progress attempt.
// RetryDecision and NextAttemptAt may be left empty when the retry decision is
// not yet known (for example, before the authoritative outbox update commits).
type WebhookAttemptCompletion struct {
	AttemptKey        string
	CompletedAt       time.Time
	DurationMs        int64
	HTTPStatus        *int
	Outcome           string
	FailureReason     string
	RetryAfterMs      *int64
	RetryAfterClamped bool
	RetryDecision     string
	NextAttemptAt     *time.Time
}

// WebhookAttemptRetryDecision records the retry outcome after an attempt has
// completed. NextAttemptAt must be set if and only if RetryDecision is
// WebhookRetryDecisionScheduled.
type WebhookAttemptRetryDecision struct {
	AttemptKey    string
	RetryDecision string
	NextAttemptAt *time.Time
}

// WebhookAttemptPage holds a bounded, deterministically ordered page of
// retained attempts for one outbox row alongside its pruning metadata.
// AttemptsPrunedAt is returned even when Attempts is empty.
type WebhookAttemptPage struct {
	OutboxID         int64
	AttemptsPrunedAt *time.Time
	Attempts         []WebhookAttempt
	HasMore          bool
}
