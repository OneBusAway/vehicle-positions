package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func insertTestOutboxRow(t *testing.T, store *Store, eventID string) int64 {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"id":           eventID,
		"event":        "raised",
		"kind":         alerting.AlertQuiet,
		"trip_id":      101,
		"gtfs_trip_id": "t-101",
	})
	require.NoError(t, err)
	id, err := store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		EventID:       eventID,
		EventType:     "raised",
		Payload:       payload,
		NextAttemptAt: time.Now().UTC(),
		CreatedAt:     time.Now().UTC(),
	})
	require.NoError(t, err)
	require.NotZero(t, id)
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(context.Background(), "DELETE FROM alert_webhook_outbox WHERE id = $1", id)
	})
	return id
}

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }

func TestStore_StartAlertWebhookAttempt_IdempotentAndConflict(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	outboxA := insertTestOutboxRow(t, store, fmt.Sprintf("att-start-a-%d", time.Now().UnixNano()))
	outboxB := insertTestOutboxRow(t, store, fmt.Sprintf("att-start-b-%d", time.Now().UnixNano()))

	key := fmt.Sprintf("key-start-%d", time.Now().UnixNano())
	started := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)

	first, err := store.StartAlertWebhookAttempt(ctx, key, outboxA, started)
	require.NoError(t, err)
	assert.NotZero(t, first.ID)
	assert.Equal(t, key, first.AttemptKey)
	assert.Equal(t, outboxA, first.OutboxID)
	assert.True(t, first.StartedAt.Equal(started))
	assert.Equal(t, alerting.WebhookAttemptInProgress, first.Outcome)
	assert.Nil(t, first.CompletedAt)
	assert.Nil(t, first.DurationMs)
	assert.Nil(t, first.HTTPStatus)
	assert.Empty(t, first.FailureReason)
	assert.Nil(t, first.RetryAfterMs)
	assert.False(t, first.RetryAfterClamped)
	assert.Empty(t, first.RetryDecision)
	assert.Nil(t, first.NextAttemptAt)

	// Repeating the same start with a later timestamp returns the original row unchanged.
	again, err := store.StartAlertWebhookAttempt(ctx, key, outboxA, started.Add(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, first.ID, again.ID)
	assert.True(t, again.StartedAt.Equal(started))

	// Reusing the same key for another outbox row returns ErrWebhookAttemptConflict.
	_, err = store.StartAlertWebhookAttempt(ctx, key, outboxB, started)
	require.ErrorIs(t, err, ErrWebhookAttemptConflict)

	// Starting for a missing outbox row returns ErrWebhookOutboxNotFound.
	_, err = store.StartAlertWebhookAttempt(ctx, key+"-missing", 999999999, started)
	require.ErrorIs(t, err, ErrWebhookOutboxNotFound)
}

func TestStore_CompleteAlertWebhookAttempt_IdempotentAndConflict(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	outboxID := insertTestOutboxRow(t, store, fmt.Sprintf("att-complete-%d", time.Now().UnixNano()))
	started := time.Date(2026, 7, 1, 10, 5, 0, 0, time.UTC)
	completed := started.Add(125 * time.Millisecond)

	// Missing attempt returns ErrWebhookAttemptNotFound.
	_, err := store.CompleteAlertWebhookAttempt(ctx, alerting.WebhookAttemptCompletion{
		AttemptKey:    fmt.Sprintf("key-missing-%d", time.Now().UnixNano()),
		CompletedAt:   completed,
		DurationMs:    125,
		HTTPStatus:    intPtr(204),
		Outcome:       alerting.WebhookAttemptSucceeded,
		RetryDecision: alerting.WebhookRetryDecisionNone,
	})
	require.ErrorIs(t, err, ErrWebhookAttemptNotFound)

	// Successful completion and idempotent replay (including sub-microsecond difference).
	okKey := fmt.Sprintf("key-ok-%d", time.Now().UnixNano())
	_, err = store.StartAlertWebhookAttempt(ctx, okKey, outboxID, started)
	require.NoError(t, err)

	comp := alerting.WebhookAttemptCompletion{
		AttemptKey:    okKey,
		CompletedAt:   completed.Add(400 * time.Nanosecond),
		DurationMs:    125,
		HTTPStatus:    intPtr(204),
		Outcome:       alerting.WebhookAttemptSucceeded,
		RetryDecision: alerting.WebhookRetryDecisionNone,
	}
	got, err := store.CompleteAlertWebhookAttempt(ctx, comp)
	require.NoError(t, err)
	assert.Equal(t, alerting.WebhookAttemptSucceeded, got.Outcome)
	require.NotNil(t, got.HTTPStatus)
	assert.Equal(t, 204, *got.HTTPStatus)
	assert.Equal(t, alerting.WebhookRetryDecisionNone, got.RetryDecision)

	replay, err := store.CompleteAlertWebhookAttempt(ctx, comp)
	require.NoError(t, err)
	assert.Equal(t, got.ID, replay.ID)
	assert.Equal(t, got.Outcome, replay.Outcome)

	// Conflicting completion must not overwrite the established outcome.
	conflict := comp
	conflict.HTTPStatus = intPtr(503)
	conflict.Outcome = alerting.WebhookAttemptFailed
	conflict.FailureReason = alerting.WebhookFailureHTTP5xx
	conflict.RetryDecision = ""
	_, err = store.CompleteAlertWebhookAttempt(ctx, conflict)
	require.ErrorIs(t, err, ErrWebhookAttemptConflict)

	// Transport failure with no HTTP status and no retry decision yet.
	failKey := fmt.Sprintf("key-timeout-%d", time.Now().UnixNano())
	_, err = store.StartAlertWebhookAttempt(ctx, failKey, outboxID, started.Add(time.Second))
	require.NoError(t, err)
	timeoutAttempt, err := store.CompleteAlertWebhookAttempt(ctx, alerting.WebhookAttemptCompletion{
		AttemptKey:    failKey,
		CompletedAt:   started.Add(6 * time.Second),
		DurationMs:    5000,
		Outcome:       alerting.WebhookAttemptFailed,
		FailureReason: alerting.WebhookFailureTimeout,
	})
	require.NoError(t, err)
	assert.Equal(t, alerting.WebhookAttemptFailed, timeoutAttempt.Outcome)
	assert.Nil(t, timeoutAttempt.HTTPStatus)
	assert.Equal(t, alerting.WebhookFailureTimeout, timeoutAttempt.FailureReason)
	assert.Empty(t, timeoutAttempt.RetryDecision)

	// An incomplete attempt remains in_progress alongside completed attempts.
	inProgKey := fmt.Sprintf("key-inprog-%d", time.Now().UnixNano())
	_, err = store.StartAlertWebhookAttempt(ctx, inProgKey, outboxID, started.Add(7*time.Second))
	require.NoError(t, err)

	page, err := store.ListAlertWebhookAttempts(ctx, outboxID, 10, 0)
	require.NoError(t, err)
	require.Len(t, page.Attempts, 3)
	assert.Equal(t, inProgKey, page.Attempts[0].AttemptKey)
	assert.Equal(t, alerting.WebhookAttemptInProgress, page.Attempts[0].Outcome)
}

func TestStore_CompleteReplayAfterRetryDecisionPreservesAnnotation(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	outboxID := insertTestOutboxRow(t, store, fmt.Sprintf("att-replay-%d", time.Now().UnixNano()))
	key := fmt.Sprintf("key-replay-%d", time.Now().UnixNano())
	started := time.Date(2026, 7, 1, 10, 10, 0, 0, time.UTC)
	completed := started.Add(200 * time.Millisecond)
	nextAt := started.Add(30 * time.Second)

	_, err := store.StartAlertWebhookAttempt(ctx, key, outboxID, started)
	require.NoError(t, err)

	comp := alerting.WebhookAttemptCompletion{
		AttemptKey:        key,
		CompletedAt:       completed,
		DurationMs:        200,
		HTTPStatus:        intPtr(429),
		Outcome:           alerting.WebhookAttemptFailed,
		FailureReason:     alerting.WebhookFailureRateLimited,
		RetryAfterMs:      int64Ptr(30000),
		RetryAfterClamped: true,
	}
	_, err = store.CompleteAlertWebhookAttempt(ctx, comp)
	require.NoError(t, err)

	annotated, err := store.RecordAlertWebhookAttemptRetryDecision(ctx, alerting.WebhookAttemptRetryDecision{
		AttemptKey:    key,
		RetryDecision: alerting.WebhookRetryDecisionScheduled,
		NextAttemptAt: &nextAt,
	})
	require.NoError(t, err)
	assert.Equal(t, alerting.WebhookRetryDecisionScheduled, annotated.RetryDecision)
	require.NotNil(t, annotated.NextAttemptAt)
	assert.True(t, annotated.NextAttemptAt.Equal(nextAt))

	// Replaying the original completion without retry decision preserves the annotation.
	replayed, err := store.CompleteAlertWebhookAttempt(ctx, comp)
	require.NoError(t, err)
	assert.Equal(t, alerting.WebhookRetryDecisionScheduled, replayed.RetryDecision)
	require.NotNil(t, replayed.NextAttemptAt)
	assert.True(t, replayed.NextAttemptAt.Equal(nextAt))

	// Replaying with a conflicting retry decision fails.
	conflict := comp
	conflict.RetryDecision = alerting.WebhookRetryDecisionExhausted
	_, err = store.CompleteAlertWebhookAttempt(ctx, conflict)
	require.ErrorIs(t, err, ErrWebhookAttemptConflict)
}

func TestStore_RecordAlertWebhookAttemptRetryDecision(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	outboxID := insertTestOutboxRow(t, store, fmt.Sprintf("att-decision-%d", time.Now().UnixNano()))
	key := fmt.Sprintf("key-decision-%d", time.Now().UnixNano())
	started := time.Date(2026, 7, 1, 10, 15, 0, 0, time.UTC)
	nextAt := started.Add(time.Minute)

	// Missing attempt.
	_, err := store.RecordAlertWebhookAttemptRetryDecision(ctx, alerting.WebhookAttemptRetryDecision{
		AttemptKey:    key,
		RetryDecision: alerting.WebhookRetryDecisionInlineRetry,
	})
	require.ErrorIs(t, err, ErrWebhookAttemptNotFound)

	// Cannot annotate an in-progress attempt.
	_, err = store.StartAlertWebhookAttempt(ctx, key, outboxID, started)
	require.NoError(t, err)
	_, err = store.RecordAlertWebhookAttemptRetryDecision(ctx, alerting.WebhookAttemptRetryDecision{
		AttemptKey:    key,
		RetryDecision: alerting.WebhookRetryDecisionInlineRetry,
	})
	require.ErrorIs(t, err, ErrWebhookAttemptConflict)

	// Complete as failed without decision, then annotate.
	_, err = store.CompleteAlertWebhookAttempt(ctx, alerting.WebhookAttemptCompletion{
		AttemptKey:    key,
		CompletedAt:   started.Add(50 * time.Millisecond),
		DurationMs:    50,
		HTTPStatus:    intPtr(503),
		Outcome:       alerting.WebhookAttemptFailed,
		FailureReason: alerting.WebhookFailureHTTP5xx,
	})
	require.NoError(t, err)

	// Schema rejects retry_scheduled without next_attempt_at.
	_, err = store.RecordAlertWebhookAttemptRetryDecision(ctx, alerting.WebhookAttemptRetryDecision{
		AttemptKey:    key,
		RetryDecision: alerting.WebhookRetryDecisionScheduled,
	})
	require.Error(t, err)

	// Confirm scheduled retry and verify idempotent replay.
	d := alerting.WebhookAttemptRetryDecision{
		AttemptKey:    key,
		RetryDecision: alerting.WebhookRetryDecisionScheduled,
		NextAttemptAt: &nextAt,
	}
	got, err := store.RecordAlertWebhookAttemptRetryDecision(ctx, d)
	require.NoError(t, err)
	assert.Equal(t, alerting.WebhookRetryDecisionScheduled, got.RetryDecision)

	again, err := store.RecordAlertWebhookAttemptRetryDecision(ctx, d)
	require.NoError(t, err)
	assert.Equal(t, got.ID, again.ID)

	// Conflicting decision is rejected.
	_, err = store.RecordAlertWebhookAttemptRetryDecision(ctx, alerting.WebhookAttemptRetryDecision{
		AttemptKey:    key,
		RetryDecision: alerting.WebhookRetryDecisionScheduleFailed,
	})
	require.ErrorIs(t, err, ErrWebhookAttemptConflict)
}

func TestStore_ListAlertWebhookAttempts_PaginationAndEqualTimestamps(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	outboxID := insertTestOutboxRow(t, store, fmt.Sprintf("att-page-%d", time.Now().UnixNano()))
	emptyOutboxID := insertTestOutboxRow(t, store, fmt.Sprintf("att-empty-%d", time.Now().UnixNano()))

	prunedAt := time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC)
	_, err := store.Pool().Exec(ctx,
		`UPDATE alert_webhook_outbox SET attempts_pruned_at = $1 WHERE id = $2`,
		prunedAt, emptyOutboxID)
	require.NoError(t, err)

	// Pruning metadata is returned even when zero attempts remain.
	emptyPage, err := store.ListAlertWebhookAttempts(ctx, emptyOutboxID, 0, -5)
	require.NoError(t, err)
	assert.Equal(t, emptyOutboxID, emptyPage.OutboxID)
	require.NotNil(t, emptyPage.AttemptsPrunedAt)
	assert.True(t, emptyPage.AttemptsPrunedAt.Equal(prunedAt))
	assert.Empty(t, emptyPage.Attempts)
	assert.False(t, emptyPage.HasMore)

	// Missing outbox row returns ErrWebhookOutboxNotFound.
	_, err = store.ListAlertWebhookAttempts(ctx, 999999999, 10, 0)
	require.ErrorIs(t, err, ErrWebhookOutboxNotFound)

	// Insert three attempts, two sharing the exact same started_at.
	sameTime := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	a1, err := store.StartAlertWebhookAttempt(ctx, fmt.Sprintf("k1-%d", time.Now().UnixNano()), outboxID, sameTime.Add(-time.Second))
	require.NoError(t, err)
	a2, err := store.StartAlertWebhookAttempt(ctx, fmt.Sprintf("k2-%d", time.Now().UnixNano()), outboxID, sameTime)
	require.NoError(t, err)
	a3, err := store.StartAlertWebhookAttempt(ctx, fmt.Sprintf("k3-%d", time.Now().UnixNano()), outboxID, sameTime)
	require.NoError(t, err)

	// Ordered DESC by (started_at, id): a3, a2, a1.
	page1, err := store.ListAlertWebhookAttempts(ctx, outboxID, 2, 0)
	require.NoError(t, err)
	require.Len(t, page1.Attempts, 2)
	assert.True(t, page1.HasMore)
	assert.Equal(t, []int64{a3.ID, a2.ID}, []int64{page1.Attempts[0].ID, page1.Attempts[1].ID})

	page2, err := store.ListAlertWebhookAttempts(ctx, outboxID, 2, 2)
	require.NoError(t, err)
	require.Len(t, page2.Attempts, 1)
	assert.False(t, page2.HasMore)
	assert.Equal(t, a1.ID, page2.Attempts[0].ID)

	// Oversized limit is safely clamped and still returns all rows.
	allPage, err := store.ListAlertWebhookAttempts(ctx, outboxID, alerting.MaxWebhookAttemptLimit+50, 0)
	require.NoError(t, err)
	require.Len(t, allPage.Attempts, 3)
	assert.False(t, allPage.HasMore)
}

func TestStore_AlertWebhookAttempts_PreservedAcrossManualRetry(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	outboxID := insertTestOutboxRow(t, store, fmt.Sprintf("att-retry-%d", time.Now().UnixNano()))
	base := time.Date(2026, 7, 1, 14, 0, 0, 0, time.UTC)

	k1 := fmt.Sprintf("run1-a1-%d", time.Now().UnixNano())
	k2 := fmt.Sprintf("run1-a2-%d", time.Now().UnixNano())
	_, err := store.StartAlertWebhookAttempt(ctx, k1, outboxID, base)
	require.NoError(t, err)
	_, err = store.CompleteAlertWebhookAttempt(ctx, alerting.WebhookAttemptCompletion{
		AttemptKey:    k1,
		CompletedAt:   base.Add(50 * time.Millisecond),
		DurationMs:    50,
		HTTPStatus:    intPtr(503),
		Outcome:       alerting.WebhookAttemptFailed,
		FailureReason: alerting.WebhookFailureHTTP5xx,
		RetryDecision: alerting.WebhookRetryDecisionInlineRetry,
	})
	require.NoError(t, err)

	_, err = store.StartAlertWebhookAttempt(ctx, k2, outboxID, base.Add(time.Second))
	require.NoError(t, err)
	_, err = store.CompleteAlertWebhookAttempt(ctx, alerting.WebhookAttemptCompletion{
		AttemptKey:    k2,
		CompletedAt:   base.Add(6 * time.Second),
		DurationMs:    5000,
		Outcome:       alerting.WebhookAttemptFailed,
		FailureReason: alerting.WebhookFailureTimeout,
		RetryDecision: alerting.WebhookRetryDecisionExhausted,
	})
	require.NoError(t, err)

	require.NoError(t, store.FailAlertWebhookAttempt(ctx, outboxID, base.Add(time.Minute), 2, 2, "answered 503"))

	// Manual retry resets outbox.attempts to 0 but preserves attempt history.
	n, err := store.RetryFailedAlertWebhook(ctx, outboxID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	var outboxAttempts int
	require.NoError(t, store.Pool().QueryRow(ctx,
		`SELECT attempts FROM alert_webhook_outbox WHERE id = $1`, outboxID,
	).Scan(&outboxAttempts))
	assert.Equal(t, 0, outboxAttempts)

	// New attempt after manual retry is stored alongside prior run's attempts.
	k3 := fmt.Sprintf("run2-a1-%d", time.Now().UnixNano())
	_, err = store.StartAlertWebhookAttempt(ctx, k3, outboxID, base.Add(2*time.Minute))
	require.NoError(t, err)
	_, err = store.CompleteAlertWebhookAttempt(ctx, alerting.WebhookAttemptCompletion{
		AttemptKey:    k3,
		CompletedAt:   base.Add(2*time.Minute + 80*time.Millisecond),
		DurationMs:    80,
		HTTPStatus:    intPtr(204),
		Outcome:       alerting.WebhookAttemptSucceeded,
		RetryDecision: alerting.WebhookRetryDecisionNone,
	})
	require.NoError(t, err)

	page, err := store.ListAlertWebhookAttempts(ctx, outboxID, 10, 0)
	require.NoError(t, err)
	require.Len(t, page.Attempts, 3)
	assert.Equal(t, []string{k3, k2, k1}, []string{
		page.Attempts[0].AttemptKey,
		page.Attempts[1].AttemptKey,
		page.Attempts[2].AttemptKey,
	})
}

// attemptListPauseTracer pauses once immediately before the generated
// ListAlertWebhookAttempts SELECT runs, after the metadata query inside the
// same ListAlertWebhookAttempts call has already completed.
type attemptListPauseTracer struct {
	once    sync.Once
	paused  chan struct{}
	release chan struct{}
}

func (tr *attemptListPauseTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "FROM alert_webhook_attempts") {
		tr.once.Do(func() {
			close(tr.paused)
			select {
			case <-tr.release:
			case <-ctx.Done():
			}
		})
	}
	return ctx
}

func (tr *attemptListPauseTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestStore_ListAlertWebhookAttempts_RepeatableReadSnapshot(t *testing.T) {
	writerStore := storetest.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	outboxID := insertTestOutboxRow(t, writerStore, fmt.Sprintf("att-snap-%d", time.Now().UnixNano()))
	base := time.Date(2026, 7, 1, 16, 0, 0, 0, time.UTC)

	k1 := fmt.Sprintf("snap-a1-%d", time.Now().UnixNano())
	k2 := fmt.Sprintf("snap-a2-%d", time.Now().UnixNano())
	_, err := writerStore.StartAlertWebhookAttempt(ctx, k1, outboxID, base)
	require.NoError(t, err)
	_, err = writerStore.StartAlertWebhookAttempt(ctx, k2, outboxID, base.Add(time.Second))
	require.NoError(t, err)

	tracer := &attemptListPauseTracer{
		paused:  make(chan struct{}),
		release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	releaseReader := func() { releaseOnce.Do(func() { close(tracer.release) }) }
	t.Cleanup(releaseReader)

	cfg, err := pgxpool.ParseConfig(storetest.TestDatabaseURL(t))
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = tracer
	readerPool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(readerPool.Close)
	readerStore := NewStoreOn(readerPool)

	type readResult struct {
		page alerting.WebhookAttemptPage
		err  error
	}
	resCh := make(chan readResult, 1)
	go func() {
		page, err := readerStore.ListAlertWebhookAttempts(ctx, outboxID, 10, 0)
		resCh <- readResult{page: page, err: err}
	}()

	// Wait until the public method has read outbox metadata and paused before
	// querying alert_webhook_attempts.
	select {
	case <-tracer.paused:
	case <-ctx.Done():
		releaseReader()
		t.Fatalf("timed out waiting for reader to pause before attempt query: %v", ctx.Err())
	}

	// On a separate untraced connection/transaction, delete child attempts and
	// stamp attempts_pruned_at atomically while the reader is paused.
	prunedAt := time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC)
	writerTx, err := writerStore.Pool().Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = writerTx.Rollback(context.Background()) })
	_, err = writerTx.Exec(ctx, `DELETE FROM alert_webhook_attempts WHERE outbox_id = $1`, outboxID)
	require.NoError(t, err)
	_, err = writerTx.Exec(ctx, `UPDATE alert_webhook_outbox SET attempts_pruned_at = $1 WHERE id = $2`, prunedAt, outboxID)
	require.NoError(t, err)
	require.NoError(t, writerTx.Commit(ctx))

	releaseReader()

	var res readResult
	select {
	case res = <-resCh:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for reader goroutine: %v", ctx.Err())
	}
	require.NoError(t, res.err)
	// In-flight call must observe the complete pre-prune view: both attempts
	// and no pruning marker.
	assert.Nil(t, res.page.AttemptsPrunedAt)
	require.Len(t, res.page.Attempts, 2)
	assert.Equal(t, []string{k2, k1}, []string{res.page.Attempts[0].AttemptKey, res.page.Attempts[1].AttemptKey})
	assert.False(t, res.page.HasMore)

	// A subsequent call must observe the complete post-prune view.
	after, err := writerStore.ListAlertWebhookAttempts(ctx, outboxID, 10, 0)
	require.NoError(t, err)
	require.NotNil(t, after.AttemptsPrunedAt)
	assert.True(t, after.AttemptsPrunedAt.Equal(prunedAt))
	assert.Empty(t, after.Attempts)
	assert.False(t, after.HasMore)
}

func TestStore_ListAlertWebhookAttempts_OffsetOverflow(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	outboxID := insertTestOutboxRow(t, store, fmt.Sprintf("att-overflow-%d", time.Now().UnixNano()))
	_, err := store.StartAlertWebhookAttempt(ctx, fmt.Sprintf("overflow-k-%d", time.Now().UnixNano()), outboxID, time.Now().UTC())
	require.NoError(t, err)

	// On 64-bit platforms, math.MaxInt32+1 would wrap to a negative int32 offset.
	page, err := store.ListAlertWebhookAttempts(ctx, outboxID, 10, math.MaxInt32+1)
	require.NoError(t, err)
	assert.Equal(t, outboxID, page.OutboxID)
	assert.Empty(t, page.Attempts)
	assert.False(t, page.HasMore)
}

func TestStore_AlertWebhookAttempts_CanceledContext(t *testing.T) {
	store := storetest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := store.StartAlertWebhookAttempt(ctx, "canceled-key", 1, time.Now().UTC())
	require.ErrorIs(t, err, context.Canceled)

	_, err = store.ListAlertWebhookAttempts(ctx, 1, 10, 0)
	require.ErrorIs(t, err, context.Canceled)
}
