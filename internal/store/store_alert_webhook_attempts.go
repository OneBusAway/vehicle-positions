package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// alertWebhookPruneLockKey is the transaction-scoped PostgreSQL advisory lock
// shared by PruneDeliveredAlertWebhooks and PruneAlertWebhookAttempts so they
// never run concurrently in opposite lock orders (parent->child vs child->parent).
const alertWebhookPruneLockKey int64 = 1621

// ErrWebhookAttemptNotFound is returned when no attempt row exists for attempt_key.
var ErrWebhookAttemptNotFound = errors.New("webhook attempt not found")

// ErrWebhookAttemptConflict is returned when an attempt write conflicts with
// existing persisted state (different outbox row, established outcome, or
// previously recorded retry decision).
var ErrWebhookAttemptConflict = errors.New("webhook attempt conflict")

// ErrWebhookOutboxNotFound is returned when the referenced outbox row does not exist.
var ErrWebhookOutboxNotFound = errors.New("webhook outbox entry not found")

func mapWebhookAttempt(r db.AlertWebhookAttempt) alerting.WebhookAttempt {
	a := alerting.WebhookAttempt{
		ID:                r.ID,
		AttemptKey:        r.AttemptKey,
		OutboxID:          r.OutboxID,
		StartedAt:         r.StartedAt.Time,
		Outcome:           r.Outcome,
		FailureReason:     r.FailureReason.String,
		RetryAfterClamped: r.RetryAfterClamped,
		RetryDecision:     r.RetryDecision.String,
	}
	if r.CompletedAt.Valid {
		t := r.CompletedAt.Time
		a.CompletedAt = &t
	}
	if r.DurationMs.Valid {
		v := r.DurationMs.Int64
		a.DurationMs = &v
	}
	if r.HttpStatus.Valid {
		v := int(r.HttpStatus.Int32)
		a.HTTPStatus = &v
	}
	if r.RetryAfterMs.Valid {
		v := r.RetryAfterMs.Int64
		a.RetryAfterMs = &v
	}
	if r.NextAttemptAt.Valid {
		t := r.NextAttemptAt.Time
		a.NextAttemptAt = &t
	}
	return a
}

func pgTextPtr(s string) pgtype.Text {
	if s == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: s, Valid: true}
}

func pgInt4Ptr(v *int) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: int32(*v), Valid: true}
}

func pgInt8Ptr(v *int64) pgtype.Int8 {
	if v == nil {
		return pgtype.Int8{}
	}
	return pgtype.Int8{Int64: *v, Valid: true}
}

func pgTimePtr(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}

func timesEqualMicro(a, b time.Time) bool {
	return a.UTC().Truncate(time.Microsecond).Equal(b.UTC().Truncate(time.Microsecond))
}

func optTimesEqualMicro(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return timesEqualMicro(*a, *b)
}

func optIntsEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func optInt64sEqual(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func completionMatchesExisting(c alerting.WebhookAttemptCompletion, existing alerting.WebhookAttempt) bool {
	if existing.CompletedAt == nil || existing.DurationMs == nil {
		return false
	}
	if !timesEqualMicro(c.CompletedAt, *existing.CompletedAt) ||
		c.DurationMs != *existing.DurationMs ||
		!optIntsEqual(c.HTTPStatus, existing.HTTPStatus) ||
		c.Outcome != existing.Outcome ||
		c.FailureReason != existing.FailureReason ||
		!optInt64sEqual(c.RetryAfterMs, existing.RetryAfterMs) ||
		c.RetryAfterClamped != existing.RetryAfterClamped {
		return false
	}
	// Replaying a completion without a retry decision must preserve any retry
	// decision that was annotated afterward.
	if c.RetryDecision == "" && c.NextAttemptAt == nil {
		return true
	}
	return c.RetryDecision == existing.RetryDecision &&
		optTimesEqualMicro(c.NextAttemptAt, existing.NextAttemptAt)
}

// StartAlertWebhookAttempt persists a new in-progress attempt row for outboxID.
// Repeating the same attemptKey for the same outboxID returns the existing row
// unchanged; reusing it for another outboxID returns ErrWebhookAttemptConflict.
func (s *Store) StartAlertWebhookAttempt(ctx context.Context, attemptKey string, outboxID int64, startedAt time.Time) (alerting.WebhookAttempt, error) {
	row, err := s.queries.StartAlertWebhookAttempt(ctx, db.StartAlertWebhookAttemptParams{
		AttemptKey: attemptKey,
		OutboxID:   outboxID,
		StartedAt:  pgtype.Timestamptz{Time: startedAt, Valid: true},
	})
	if err == nil {
		return mapWebhookAttempt(row), nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return alerting.WebhookAttempt{}, fmt.Errorf("%w: %w", ErrWebhookOutboxNotFound, err)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return alerting.WebhookAttempt{}, fmt.Errorf("start alert webhook attempt: %w", err)
	}
	existing, err := s.queries.GetAlertWebhookAttemptByKey(ctx, attemptKey)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return alerting.WebhookAttempt{}, ErrWebhookAttemptNotFound
		}
		return alerting.WebhookAttempt{}, fmt.Errorf("get existing alert webhook attempt: %w", err)
	}
	if existing.OutboxID != outboxID {
		return alerting.WebhookAttempt{}, fmt.Errorf("%w: attempt key belongs to outbox %d, not %d", ErrWebhookAttemptConflict, existing.OutboxID, outboxID)
	}
	return mapWebhookAttempt(existing), nil
}

// CompleteAlertWebhookAttempt transitions an in-progress attempt to succeeded
// or failed. Identical replays return the existing row without overwriting a
// retry decision recorded afterward; conflicting replays return
// ErrWebhookAttemptConflict.
func (s *Store) CompleteAlertWebhookAttempt(ctx context.Context, c alerting.WebhookAttemptCompletion) (alerting.WebhookAttempt, error) {
	row, err := s.queries.CompleteAlertWebhookAttempt(ctx, db.CompleteAlertWebhookAttemptParams{
		AttemptKey:        c.AttemptKey,
		CompletedAt:       pgtype.Timestamptz{Time: c.CompletedAt, Valid: true},
		DurationMs:        pgtype.Int8{Int64: c.DurationMs, Valid: true},
		HttpStatus:        pgInt4Ptr(c.HTTPStatus),
		Outcome:           c.Outcome,
		FailureReason:     pgTextPtr(c.FailureReason),
		RetryAfterMs:      pgInt8Ptr(c.RetryAfterMs),
		RetryAfterClamped: c.RetryAfterClamped,
		RetryDecision:     pgTextPtr(c.RetryDecision),
		NextAttemptAt:     pgTimePtr(c.NextAttemptAt),
	})
	if err == nil {
		return mapWebhookAttempt(row), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return alerting.WebhookAttempt{}, fmt.Errorf("complete alert webhook attempt: %w", err)
	}
	existingRow, err := s.queries.GetAlertWebhookAttemptByKey(ctx, c.AttemptKey)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return alerting.WebhookAttempt{}, ErrWebhookAttemptNotFound
		}
		return alerting.WebhookAttempt{}, fmt.Errorf("get alert webhook attempt after complete: %w", err)
	}
	existing := mapWebhookAttempt(existingRow)
	if !completionMatchesExisting(c, existing) {
		return alerting.WebhookAttempt{}, fmt.Errorf("%w: completion data conflicts with persisted attempt", ErrWebhookAttemptConflict)
	}
	return existing, nil
}

// RecordAlertWebhookAttemptRetryDecision annotates a completed attempt whose
// retry decision is not yet set. RetryDecision must be non-empty (and not
// whitespace-only). Repeating the same annotation is idempotent; annotating an
// in-progress attempt or passing a different decision returns
// ErrWebhookAttemptConflict.
func (s *Store) RecordAlertWebhookAttemptRetryDecision(ctx context.Context, d alerting.WebhookAttemptRetryDecision) (alerting.WebhookAttempt, error) {
	if strings.TrimSpace(d.RetryDecision) == "" {
		return alerting.WebhookAttempt{}, errors.New("record alert webhook attempt retry decision: retry decision is required")
	}
	row, err := s.queries.RecordAlertWebhookAttemptRetryDecision(ctx, db.RecordAlertWebhookAttemptRetryDecisionParams{
		AttemptKey:    d.AttemptKey,
		RetryDecision: pgTextPtr(d.RetryDecision),
		NextAttemptAt: pgTimePtr(d.NextAttemptAt),
	})
	if err == nil {
		return mapWebhookAttempt(row), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return alerting.WebhookAttempt{}, fmt.Errorf("record alert webhook attempt retry decision: %w", err)
	}
	existingRow, err := s.queries.GetAlertWebhookAttemptByKey(ctx, d.AttemptKey)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return alerting.WebhookAttempt{}, ErrWebhookAttemptNotFound
		}
		return alerting.WebhookAttempt{}, fmt.Errorf("get alert webhook attempt after retry decision: %w", err)
	}
	existing := mapWebhookAttempt(existingRow)
	if existing.Outcome == alerting.WebhookAttemptInProgress {
		return alerting.WebhookAttempt{}, fmt.Errorf("%w: cannot record retry decision on in-progress attempt", ErrWebhookAttemptConflict)
	}
	if existing.RetryDecision != d.RetryDecision || !optTimesEqualMicro(existing.NextAttemptAt, d.NextAttemptAt) {
		return alerting.WebhookAttempt{}, fmt.Errorf("%w: retry decision conflicts with persisted attempt", ErrWebhookAttemptConflict)
	}
	return existing, nil
}

func (s *Store) inReadOnlyRepeatableReadTx(ctx context.Context, fn func(q *db.Queries) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return fmt.Errorf("begin read-only repeatable read tx: %w", err)
	}
	defer rollbackTx(tx)
	if err := fn(s.queries.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit read-only repeatable read tx: %w", err)
	}
	return nil
}

// ListAlertWebhookAttempts returns a bounded, deterministically ordered page of
// retained attempt history for outboxID along with attempts_pruned_at metadata.
// Both queries run inside a single read-only REPEATABLE READ transaction so the
// reader always observes a consistent pre-prune or post-prune snapshot.
//
// NOTE for retention writers: child attempt deletion and updating
// alert_webhook_outbox.attempts_pruned_at must happen atomically in one
// transaction. Reader snapshot isolation cannot repair a writer that commits
// those changes separately.
//
// Returns ErrWebhookOutboxNotFound if outboxID does not exist.
func (s *Store) ListAlertWebhookAttempts(ctx context.Context, outboxID int64, limit, offset int) (alerting.WebhookAttemptPage, error) {
	if limit < 1 {
		limit = alerting.DefaultWebhookAttemptLimit
	} else if limit > alerting.MaxWebhookAttemptLimit {
		limit = alerting.MaxWebhookAttemptLimit
	}
	if offset < 0 {
		offset = 0
	}
	var page alerting.WebhookAttemptPage
	err := s.inReadOnlyRepeatableReadTx(ctx, func(q *db.Queries) error {
		meta, err := q.GetAlertWebhookOutboxAttemptMeta(ctx, outboxID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWebhookOutboxNotFound
			}
			return fmt.Errorf("get alert webhook outbox attempt meta: %w", err)
		}
		page = alerting.WebhookAttemptPage{
			OutboxID: meta.ID,
			Attempts: []alerting.WebhookAttempt{},
		}
		if meta.AttemptsPrunedAt.Valid {
			t := meta.AttemptsPrunedAt.Time
			page.AttemptsPrunedAt = &t
		}
		if offset > math.MaxInt32 {
			return nil
		}
		rows, err := q.ListAlertWebhookAttempts(ctx, db.ListAlertWebhookAttemptsParams{
			OutboxID:    outboxID,
			LimitCount:  int32(limit + 1),
			OffsetCount: int32(offset),
		})
		if err != nil {
			return fmt.Errorf("list alert webhook attempts: %w", err)
		}
		page.HasMore = len(rows) > limit
		if page.HasMore {
			rows = rows[:limit]
		}
		page.Attempts = make([]alerting.WebhookAttempt, len(rows))
		for i, r := range rows {
			page.Attempts[i] = mapWebhookAttempt(r)
		}
		return nil
	})
	if err != nil {
		return alerting.WebhookAttemptPage{}, err
	}
	return page, nil
}

// PruneAlertWebhookAttempts deletes attempt rows with started_at strictly
// before cutoff and stamps cutoff as attempts_pruned_at on affected surviving
// outbox rows atomically in a single transaction. Existing markers are never
// cleared or moved backward, and old incomplete (in_progress) attempts are
// deleted without inventing a completion outcome. Returns the number of attempt
// rows deleted.
func (s *Store) PruneAlertWebhookAttempts(ctx context.Context, cutoff time.Time) (int64, error) {
	var deleted int64
	err := s.inTx(ctx, func(q *db.Queries) error {
		if err := q.AcquireAlertWebhookPruneLock(ctx, alertWebhookPruneLockKey); err != nil {
			return fmt.Errorf("acquire alert webhook prune lock: %w", err)
		}
		outboxIDs, err := q.PruneAlertWebhookAttempts(ctx, pgtype.Timestamptz{Time: cutoff, Valid: true})
		if err != nil {
			return fmt.Errorf("delete expired alert webhook attempts: %w", err)
		}
		deleted = int64(len(outboxIDs))
		if len(outboxIDs) == 0 {
			return nil
		}
		seen := make(map[int64]struct{}, len(outboxIDs))
		uniqueIDs := make([]int64, 0, len(outboxIDs))
		for _, id := range outboxIDs {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			uniqueIDs = append(uniqueIDs, id)
		}
		if err := q.MarkAlertWebhookOutboxAttemptsPruned(ctx, db.MarkAlertWebhookOutboxAttemptsPrunedParams{
			PrunedAt: pgtype.Timestamptz{Time: cutoff, Valid: true},
			Ids:      uniqueIDs,
		}); err != nil {
			return fmt.Errorf("mark alert webhook outbox attempts pruned: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}
