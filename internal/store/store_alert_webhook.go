package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// ListOpenAlertHistory returns the alerts currently open in alert_history.
func (s *Store) ListOpenAlertHistory(ctx context.Context) ([]alerting.OpenAlertRecord, error) {
	rows, err := s.queries.ListOpenAlertHistory(ctx)
	if err != nil {
		return nil, fmt.Errorf("list open alert history: %w", err)
	}
	out := make([]alerting.OpenAlertRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, alerting.OpenAlertRecord{
			ID:           r.ID,
			Kind:         r.Kind,
			VehicleID:    r.VehicleID,
			VehicleLabel: r.VehicleLabel,
			TripID:       r.TripID,
			GtfsTripID:   r.GtfsTripID,
			RouteID:      r.RouteID,
			RaisedAt:     r.RaisedAt.Time,
			HasOutbox:    r.HasOutbox,
		})
	}
	return out, nil
}

// ListUnsentClearedAlertHistory returns alerts cleared in alert_history whose
// cleared webhook post was never queued in the outbox.
func (s *Store) ListUnsentClearedAlertHistory(ctx context.Context) ([]alerting.ClearedAlertRecord, error) {
	rows, err := s.queries.ListUnsentClearedAlertHistory(ctx)
	if err != nil {
		return nil, fmt.Errorf("list unsent cleared alerts: %w", err)
	}
	records := make([]alerting.ClearedAlertRecord, len(rows))
	for i, r := range rows {
		records[i] = alerting.ClearedAlertRecord{
			ID:                   r.ID,
			Kind:                 r.Kind,
			VehicleID:            r.VehicleID,
			VehicleLabel:         r.VehicleLabel,
			TripID:               r.TripID,
			GtfsTripID:           r.GtfsTripID,
			RouteID:              r.RouteID,
			RaisedAt:             r.RaisedAt.Time,
			ClearedAt:            r.ClearedAt.Time,
			RaisedEventCreatedAt: r.RaisedEventCreatedAt.Time,
		}
	}
	return records, nil
}

// EnqueueAlertWebhook saves an outgoing webhook event to the outbox.
// Duplicate event IDs are ignored.
func (s *Store) EnqueueAlertWebhook(ctx context.Context, entry alerting.WebhookOutboxEntry) (int64, error) {
	var alertHistID pgtype.Int8
	if entry.AlertHistoryID != nil {
		alertHistID = pgtype.Int8{Int64: *entry.AlertHistoryID, Valid: true}
	}
	id, err := s.queries.EnqueueAlertWebhook(ctx, db.EnqueueAlertWebhookParams{
		EventID:        entry.EventID,
		AlertHistoryID: alertHistID,
		EventType:      entry.EventType,
		Payload:        entry.Payload,
		NextAttemptAt:  pgtype.Timestamptz{Time: entry.NextAttemptAt, Valid: true},
		CreatedAt:      pgtype.Timestamptz{Time: entry.CreatedAt, Valid: true},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("enqueue alert webhook: %w", err)
	}
	return id, nil
}

func (s *Store) ListScheduledAlertWebhookRetries(ctx context.Context, limit int) ([]alerting.WebhookRetrySchedule, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, next_attempt_at
		FROM alert_webhook_outbox
		WHERE status = 'pending' AND attempts > 0 AND next_attempt_at > now()
		ORDER BY next_attempt_at
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list scheduled alert webhook retries: %w", err)
	}
	defer rows.Close()

	var out []alerting.WebhookRetrySchedule
	for rows.Next() {
		var retry alerting.WebhookRetrySchedule
		if err := rows.Scan(&retry.ID, &retry.NextAttemptAt); err != nil {
			return nil, fmt.Errorf("scan scheduled alert webhook retry: %w", err)
		}
		out = append(out, retry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read scheduled alert webhook retries: %w", err)
	}
	return out, nil
}

// HasPendingAlertWebhook reports whether the outbox still holds a pending row
// for the same alert that was created at or before createdBefore, so an in-memory
// fallback post can wait behind it (#1297).
func (s *Store) HasPendingAlertWebhook(ctx context.Context, kind string, tripID int64, gtfsTripID string, createdBefore time.Time) (bool, error) {
	var pending bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM alert_webhook_outbox
			WHERE status = 'pending'
			  AND payload->>'kind' = $1
			  AND (payload->>'trip_id')::bigint = $2
			  AND payload->>'gtfs_trip_id' = $3
			  AND created_at <= $4
		)`, kind, tripID, gtfsTripID, createdBefore).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("has pending alert webhook: %w", err)
	}
	return pending, nil
}

// ClaimPendingAlertWebhooks claims up to limit pending outbox items ready to send.
func (s *Store) ClaimPendingAlertWebhooks(ctx context.Context, now time.Time, limit int) ([]alerting.WebhookOutboxEntry, error) {
	claimedUntil := now.Add(5 * time.Minute)
	rows, err := s.queries.ClaimPendingAlertWebhooks(ctx, db.ClaimPendingAlertWebhooksParams{
		ClaimedUntil: pgtype.Timestamptz{Time: claimedUntil, Valid: true},
		Now:          pgtype.Timestamptz{Time: now, Valid: true},
		LimitCount:   int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("claim pending alert webhooks: %w", err)
	}
	out := make([]alerting.WebhookOutboxEntry, 0, len(rows))
	for _, r := range rows {
		var histID *int64
		if r.AlertHistoryID.Valid {
			v := r.AlertHistoryID.Int64
			histID = &v
		}
		var delAt *time.Time
		if r.DeliveredAt.Valid {
			t := r.DeliveredAt.Time
			delAt = &t
		}
		out = append(out, alerting.WebhookOutboxEntry{
			ID:             r.ID,
			EventID:        r.EventID,
			AlertHistoryID: histID,
			EventType:      r.EventType,
			Payload:        r.Payload,
			Status:         r.Status,
			Attempts:       int(r.Attempts),
			NextAttemptAt:  r.NextAttemptAt.Time,
			LastError:      r.LastError,
			CreatedAt:      r.CreatedAt.Time,
			DeliveredAt:    delAt,
		})
	}
	slices.SortFunc(out, func(a, b alerting.WebhookOutboxEntry) int {
		return cmp.Compare(a.ID, b.ID)
	})
	return out, nil
}

// MarkAlertWebhookDelivered records successful delivery.
func (s *Store) MarkAlertWebhookDelivered(ctx context.Context, id int64, at time.Time, attempts int) error {
	err := s.queries.MarkAlertWebhookDelivered(ctx, db.MarkAlertWebhookDeliveredParams{
		ID:          id,
		DeliveredAt: pgtype.Timestamptz{Time: at, Valid: true},
		Attempts:    int32(attempts),
	})
	if err != nil {
		return fmt.Errorf("mark alert webhook delivered: %w", err)
	}
	return nil
}

// FailAlertWebhookAttempt logs a failed delivery attempt and schedules retry or marks failed.
func (s *Store) FailAlertWebhookAttempt(ctx context.Context, id int64, nextAttempt time.Time, attempts int, maxAttempts int, lastErr string) error {
	err := s.queries.FailAlertWebhookAttempt(ctx, db.FailAlertWebhookAttemptParams{
		ID:            id,
		Attempts:      int32(attempts),
		NextAttemptAt: pgtype.Timestamptz{Time: nextAttempt, Valid: true},
		MaxAttempts:   int32(maxAttempts),
		LastError:     lastErr,
	})
	if err != nil {
		return fmt.Errorf("fail alert webhook attempt: %w", err)
	}
	return nil
}

// PruneDeliveredAlertWebhooks cleans up delivered/failed outbox rows older than cutoff.
func (s *Store) PruneDeliveredAlertWebhooks(ctx context.Context, cutoff time.Time) (int64, error) {
	var n int64
	err := s.inTx(ctx, func(q *db.Queries) error {
		if err := q.AcquireAlertWebhookPruneLock(ctx, alertWebhookPruneLockKey); err != nil {
			return fmt.Errorf("acquire alert webhook prune lock: %w", err)
		}
		var err error
		n, err = q.PruneDeliveredAlertWebhooks(ctx, pgtype.Timestamptz{Time: cutoff, Valid: true})
		if err != nil {
			return fmt.Errorf("prune delivered alert webhooks: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ReleaseClaimedAlertWebhooks clears claimed_until for pending claimed rows so
// another instance (or a later tick) can claim them immediately without
// altering next_attempt_at.
func (s *Store) ReleaseClaimedAlertWebhooks(ctx context.Context, ids []int64, _ time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	err := s.queries.ReleaseClaimedAlertWebhooks(ctx, ids)
	if err != nil {
		return fmt.Errorf("release claimed alert webhooks: %w", err)
	}
	return nil
}

// CountPendingAlertWebhooks returns the number of pending outbox items.
func (s *Store) CountPendingAlertWebhooks(ctx context.Context) (int, error) {
	n, err := s.queries.CountPendingAlertWebhooks(ctx)
	if err != nil {
		return 0, fmt.Errorf("count pending alert webhooks: %w", err)
	}
	return int(n), nil
}

func (s *Store) CountFailedAlertWebhooks(ctx context.Context) (int, error) {
	count, err := s.queries.CountFailedAlertWebhooks(ctx)
	if err != nil {
		return 0, fmt.Errorf("count failed alert webhooks: %w", err)
	}
	return int(count), nil
}

// CountRetryableAlertWebhooks returns the number of failed outbox items that
// RetryAllFailedAlertWebhooks would send again.
func (s *Store) CountRetryableAlertWebhooks(ctx context.Context) (int, error) {
	count, err := s.queries.CountRetryableAlertWebhooks(ctx)
	if err != nil {
		return 0, fmt.Errorf("count retryable alert webhooks: %w", err)
	}
	return int(count), nil
}

func (s *Store) ListFailedAlertWebhooks(ctx context.Context, limit, offset int) ([]alerting.WebhookOutboxEntry, error) {
	rows, err := s.queries.ListFailedAlertWebhooks(ctx, db.ListFailedAlertWebhooksParams{
		LimitCount:  int32(limit),
		OffsetCount: int32(offset),
	})
	if err != nil {
		return nil, fmt.Errorf("list failed alert webhooks: %w", err)
	}
	entries := make([]alerting.WebhookOutboxEntry, len(rows))
	for i, r := range rows {
		entries[i] = alerting.WebhookOutboxEntry{
			ID:         r.ID,
			EventID:    r.EventID,
			EventType:  r.EventType,
			Payload:    r.Payload,
			Status:     "failed",
			Attempts:   int(r.Attempts),
			LastError:  r.LastError,
			CreatedAt:  r.CreatedAt.Time,
			AlertOver:  r.AlertOver,
			Superseded: r.Superseded,
		}
		if r.AlertHistoryID.Valid {
			entries[i].AlertHistoryID = &r.AlertHistoryID.Int64
		}
	}
	return entries, nil
}

func webhookDeliveryFilterArgs(filter alerting.WebhookDeliveryFilter) (status, kind, gtfsTripID pgtype.Text, tripID pgtype.Int8) {
	if filter.Status != "" {
		status = pgtype.Text{String: filter.Status, Valid: true}
	}
	if filter.Kind != "" {
		kind = pgtype.Text{String: filter.Kind, Valid: true}
	}
	if q := strings.TrimSpace(filter.TripQuery); q != "" {
		gtfsTripID = pgtype.Text{String: q, Valid: true}
		if id, err := strconv.ParseInt(q, 10, 64); err == nil {
			tripID = pgtype.Int8{Int64: id, Valid: true}
		}
	}
	return status, kind, gtfsTripID, tripID
}

// CountRecentAlertWebhooks returns the number of outbox rows matching filter,
// capped at alerting.WebhookDeliveryCountCap.
func (s *Store) CountRecentAlertWebhooks(ctx context.Context, filter alerting.WebhookDeliveryFilter) (int, error) {
	status, kind, gtfsTripID, tripID := webhookDeliveryFilterArgs(filter)
	count, err := s.queries.CountRecentAlertWebhooks(ctx, db.CountRecentAlertWebhooksParams{
		Status:     status,
		Kind:       kind,
		GtfsTripID: gtfsTripID,
		TripID:     tripID,
		CapCount:   int32(alerting.WebhookDeliveryCountCap),
	})
	if err != nil {
		return 0, fmt.Errorf("count recent alert webhooks: %w", err)
	}
	return int(count), nil
}

// ListRecentAlertWebhooks returns recent outbox rows matching filter, newest first.
func (s *Store) ListRecentAlertWebhooks(ctx context.Context, filter alerting.WebhookDeliveryFilter) ([]alerting.WebhookOutboxEntry, error) {
	limit := filter.Limit
	if limit < 1 {
		limit = 10
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	status, kind, gtfsTripID, tripID := webhookDeliveryFilterArgs(filter)
	rows, err := s.queries.ListRecentAlertWebhooks(ctx, db.ListRecentAlertWebhooksParams{
		Status:      status,
		Kind:        kind,
		GtfsTripID:  gtfsTripID,
		TripID:      tripID,
		LimitCount:  int32(limit),
		OffsetCount: int32(offset),
	})
	if err != nil {
		return nil, fmt.Errorf("list recent alert webhooks: %w", err)
	}
	entries := make([]alerting.WebhookOutboxEntry, len(rows))
	for i, r := range rows {
		entries[i] = alerting.WebhookOutboxEntry{
			ID:            r.ID,
			EventID:       r.EventID,
			EventType:     r.EventType,
			Payload:       r.Payload,
			Status:        r.Status,
			Attempts:      int(r.Attempts),
			NextAttemptAt: r.NextAttemptAt.Time,
			LastError:     r.LastError,
			CreatedAt:     r.CreatedAt.Time,
			AlertOver:     r.AlertOver,
			Superseded:    r.Superseded,
		}
		if r.AlertHistoryID.Valid {
			entries[i].AlertHistoryID = &r.AlertHistoryID.Int64
		}
		if r.DeliveredAt.Valid {
			t := r.DeliveredAt.Time
			entries[i].DeliveredAt = &t
		}
	}
	return entries, nil
}

// GetAlertWebhookOutbox returns the outbox summary for id, or
// ErrWebhookOutboxNotFound if no outbox row exists for id. LastError is
// omitted because callers must not render raw error strings.
func (s *Store) GetAlertWebhookOutbox(ctx context.Context, id int64) (alerting.WebhookOutboxEntry, error) {
	r, err := s.queries.GetAlertWebhookOutbox(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return alerting.WebhookOutboxEntry{}, ErrWebhookOutboxNotFound
		}
		return alerting.WebhookOutboxEntry{}, fmt.Errorf("get alert webhook outbox: %w", err)
	}
	entry := alerting.WebhookOutboxEntry{
		ID:            r.ID,
		EventID:       r.EventID,
		EventType:     r.EventType,
		Payload:       r.Payload,
		Status:        r.Status,
		Attempts:      int(r.Attempts),
		NextAttemptAt: r.NextAttemptAt.Time,
		CreatedAt:     r.CreatedAt.Time,
		AlertOver:     r.AlertOver,
		Superseded:    r.Superseded,
	}
	if r.AlertHistoryID.Valid {
		entry.AlertHistoryID = &r.AlertHistoryID.Int64
	}
	if r.DeliveredAt.Valid {
		t := r.DeliveredAt.Time
		entry.DeliveredAt = &t
	}
	return entry, nil
}

func (s *Store) RetryFailedAlertWebhook(ctx context.Context, id int64) (int64, error) {
	var n int64
	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error
		n, err = q.RetryFailedAlertWebhook(ctx, db.RetryFailedAlertWebhookParams{
			NextAttemptAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
			ID:            id,
		})
		if err != nil {
			return fmt.Errorf("retry failed alert webhook: %w", err)
		}
		if n == 0 {
			return nil
		}
		return recordAudit(ctx, q, audit.AuditChange{
			ObjectType: audit.AuditAlertWebhook,
			ObjectID:   strconv.FormatInt(id, 10),
			Action:     audit.AuditRetry,
		})
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (s *Store) RetryAllFailedAlertWebhooks(ctx context.Context) (int64, error) {
	var n int64
	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error
		n, err = q.RetryAllFailedAlertWebhooks(ctx, pgtype.Timestamptz{Time: time.Now(), Valid: true})
		if err != nil {
			return fmt.Errorf("retry all failed alert webhooks: %w", err)
		}
		if n == 0 {
			return nil
		}
		return recordAudit(ctx, q, audit.AuditChange{
			ObjectType: audit.AuditAlertWebhook,
			ObjectID:   "all",
			Action:     audit.AuditRetryAll,
		})
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// RecordAlertWebhookTest records the outcome of a manual test webhook post in
// the audit log.
func (s *Store) RecordAlertWebhookTest(ctx context.Context, status int, plain string) error {
	var statusText string
	if status != 0 {
		statusText = strconv.Itoa(status)
	}
	return s.inTx(ctx, func(q *db.Queries) error {
		if err := recordAudit(ctx, q, audit.AuditChange{
			ObjectType: audit.AuditAlertWebhook,
			ObjectID:   "test",
			Action:     audit.AuditTest,
			After:      audit.WebhookTestAudit{Status: statusText, Error: plain},
		}); err != nil {
			return fmt.Errorf("record alert webhook test: %w", err)
		}
		return nil
	})
}
