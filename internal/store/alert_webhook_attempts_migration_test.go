package store_test

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/migrations"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const alertWebhookAttemptsMigration = 47

func TestMigration_AlertWebhookAttemptsUpAndDown(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	name := fmt.Sprintf("alert_webhook_attempts_migration_%d", time.Now().UnixNano())
	_, err := store.Pool().Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := store.Pool().Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		assert.NoError(t, err)
	})
	dbURL, err := url.Parse(storetest.TestDatabaseURL(t))
	require.NoError(t, err)
	dbURL.Path = "/" + name

	src, err := iofs.New(migrations.Files, ".")
	require.NoError(t, err)
	m, err := migrate.NewWithSourceInstance("iofs", src, dbURL.String())
	require.NoError(t, err)
	t.Cleanup(func() { m.Close() })

	conn, err := pgx.Connect(ctx, dbURL.String())
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close(context.Background()) })

	require.NoError(t, m.Migrate(alertWebhookAttemptsMigration-1))

	var legacyID, keepID int64
	require.NoError(t, conn.QueryRow(ctx, `
		INSERT INTO alert_webhook_outbox (event_id, event_type, payload, status, attempts, last_error)
		VALUES ('legacy-evt', 'raised', '{"kind":"quiet","trip_id":1,"gtfs_trip_id":"t1"}'::jsonb, 'delivered', 2, '')
		RETURNING id`).Scan(&legacyID))
	require.NoError(t, conn.QueryRow(ctx, `
		INSERT INTO alert_webhook_outbox (event_id, event_type, payload, status, attempts, last_error)
		VALUES ('keep-evt', 'cleared', '{"kind":"quiet","trip_id":2,"gtfs_trip_id":"t2"}'::jsonb, 'pending', 0, '')
		RETURNING id`).Scan(&keepID))

	require.NoError(t, m.Migrate(alertWebhookAttemptsMigration))

	// Existing outbox rows are preserved and attempts_pruned_at defaults to NULL.
	var status string
	var attempts int
	var prunedAt *time.Time
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT status, attempts, attempts_pruned_at FROM alert_webhook_outbox WHERE id = $1`, legacyID,
	).Scan(&status, &attempts, &prunedAt))
	assert.Equal(t, "delivered", status)
	assert.Equal(t, 2, attempts)
	assert.Nil(t, prunedAt)

	// Supporting indexes exist.
	for _, idx := range []struct {
		name     string
		contains string
	}{
		{"idx_alert_webhook_attempts_outbox_started_id", "USING btree (outbox_id, started_at DESC, id DESC)"},
		{"idx_alert_webhook_attempts_started_at", "USING btree (started_at)"},
	} {
		var indexDef string
		err := conn.QueryRow(ctx,
			`SELECT indexdef FROM pg_indexes
			 WHERE schemaname = current_schema() AND tablename = 'alert_webhook_attempts' AND indexname = $1`,
			idx.name,
		).Scan(&indexDef)
		require.NoError(t, err, "missing index %s", idx.name)
		assert.Contains(t, indexDef, idx.contains)
	}

	started := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	completed := started.Add(150 * time.Millisecond)
	nextAt := started.Add(30 * time.Second)

	// Valid rows: incomplete (unknown outcome), succeeded (none and NULL decision),
	// transport failure and HTTP failure before retry decision is known, and
	// HTTP failure with clamped Retry-After and confirmed retry schedule.
	validInserts := []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "in_progress unknown outcome",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at)
				VALUES ('att-in-progress', $1, $2)`,
			args: []any{legacyID, started},
		},
		{
			name: "succeeded with retry_decision none",
			sql: `INSERT INTO alert_webhook_attempts (
					attempt_key, outbox_id, started_at, completed_at, duration_ms,
					http_status, outcome, retry_decision
				) VALUES ('att-ok', $1, $2, $3, 150, 204, 'succeeded', 'none')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "succeeded with null retry_decision",
			sql: `INSERT INTO alert_webhook_attempts (
					attempt_key, outbox_id, started_at, completed_at, duration_ms,
					http_status, outcome
				) VALUES ('att-ok-null-decision', $1, $2, $3, 150, 200, 'succeeded')`,
			args: []any{legacyID, started.Add(500 * time.Millisecond), completed.Add(500 * time.Millisecond)},
		},
		{
			name: "transport failure before retry decision",
			sql: `INSERT INTO alert_webhook_attempts (
					attempt_key, outbox_id, started_at, completed_at, duration_ms,
					outcome, failure_reason
				) VALUES ('att-transport-fail', $1, $2, $3, 150, 'failed', 'timeout')`,
			args: []any{legacyID, started.Add(750 * time.Millisecond), completed.Add(750 * time.Millisecond)},
		},
		{
			name: "http failure before retry decision",
			sql: `INSERT INTO alert_webhook_attempts (
					attempt_key, outbox_id, started_at, completed_at, duration_ms,
					http_status, outcome, failure_reason
				) VALUES ('att-http-fail', $1, $2, $3, 150, 503, 'failed', 'http_5xx')`,
			args: []any{legacyID, started.Add(900 * time.Millisecond), completed.Add(900 * time.Millisecond)},
		},
		{
			name: "http failure with clamped retry_after and scheduled retry",
			sql: `INSERT INTO alert_webhook_attempts (
					attempt_key, outbox_id, started_at, completed_at, duration_ms,
					http_status, outcome, failure_reason, retry_after_ms, retry_after_clamped,
					retry_decision, next_attempt_at
				) VALUES ('att-retry', $1, $2, $3, 150, 429, 'failed', 'rate_limited', 30000, TRUE, 'retry_scheduled', $4)`,
			args: []any{legacyID, started.Add(time.Second), completed.Add(time.Second), nextAt},
		},
	}
	for _, tc := range validInserts {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			_, err := conn.Exec(ctx, tc.sql, tc.args...)
			require.NoError(t, err)
		})
	}

	// Constraints reject invalid states and arbitrary error text.
	invalidInserts := []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "blank attempt_key",
			sql:  `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at) VALUES ('   ', $1, $2)`,
			args: []any{keepID, started},
		},
		{
			name: "duplicate attempt_key",
			sql:  `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at) VALUES ('att-ok', $1, $2)`,
			args: []any{keepID, started},
		},
		{
			name: "missing outbox foreign key",
			sql:  `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at) VALUES ('att-fk', 999999, $1)`,
			args: []any{started},
		},
		{
			name: "completed_at before started_at",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, outcome, failure_reason)
				VALUES ('att-time', $1, $2, $3, 10, 'failed', 'timeout')`,
			args: []any{keepID, completed, started},
		},
		{
			name: "completed_at without duration_ms",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, outcome, failure_reason)
				VALUES ('att-nodur', $1, $2, $3, 'failed', 'timeout')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "negative duration_ms",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, outcome, failure_reason)
				VALUES ('att-negdur', $1, $2, $3, -1, 'failed', 'timeout')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "http_status out of range",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, failure_reason)
				VALUES ('att-status', $1, $2, $3, 10, 600, 'failed', 'http_5xx')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "invalid outcome",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, outcome)
				VALUES ('att-outcome', $1, $2, 'assumed_ok')`,
			args: []any{keepID, started},
		},
		{
			name: "arbitrary failure_reason rejected",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, outcome, failure_reason)
				VALUES ('att-reason', $1, $2, $3, 10, 'failed', 'receiver echoed secret token')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "in_progress cannot have http_status",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, http_status, outcome)
				VALUES ('att-inprog-status', $1, $2, 503, 'in_progress')`,
			args: []any{keepID, started},
		},
		{
			name: "succeeded cannot have non-2xx status",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome)
				VALUES ('att-ok-500', $1, $2, $3, 10, 500, 'succeeded')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "succeeded requires http_status",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, outcome)
				VALUES ('att-ok-null', $1, $2, $3, 10, 'succeeded')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "succeeded cannot have failure_reason",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, failure_reason)
				VALUES ('att-ok-reason', $1, $2, $3, 10, 204, 'succeeded', 'http_5xx')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "succeeded cannot have retry_scheduled or next_attempt_at",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, retry_decision, next_attempt_at)
				VALUES ('att-ok-sched', $1, $2, $3, 10, 204, 'succeeded', 'retry_scheduled', $4)`,
			args: []any{keepID, started, completed, nextAt},
		},
		{
			name: "succeeded cannot have inline_retry",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, retry_decision)
				VALUES ('att-ok-inline', $1, $2, $3, 10, 204, 'succeeded', 'inline_retry')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "succeeded cannot have retry_after_ms",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, retry_after_ms)
				VALUES ('att-ok-ra', $1, $2, $3, 10, 204, 'succeeded', 30000)`,
			args: []any{keepID, started, completed},
		},
		{
			name: "succeeded cannot have retry_after_clamped",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, retry_after_ms, retry_after_clamped)
				VALUES ('att-ok-clamped', $1, $2, $3, 10, 204, 'succeeded', 30000, TRUE)`,
			args: []any{keepID, started, completed},
		},
		{
			name: "succeeded cannot have next_attempt_at with null retry_decision",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, next_attempt_at)
				VALUES ('att-ok-next', $1, $2, $3, 10, 204, 'succeeded', $4)`,
			args: []any{keepID, started, completed, nextAt},
		},
		{
			name: "failed cannot have 200 status",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, failure_reason)
				VALUES ('att-fail-200', $1, $2, $3, 10, 200, 'failed', 'http_4xx')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "failed cannot have 204 status",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, failure_reason)
				VALUES ('att-fail-204', $1, $2, $3, 10, 204, 'failed', 'http_5xx')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "failed cannot have 299 status",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, failure_reason)
				VALUES ('att-fail-299', $1, $2, $3, 10, 299, 'failed', 'http_4xx')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "failed requires failure_reason",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome)
				VALUES ('att-fail-noreason', $1, $2, $3, 10, 503, 'failed')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "retry_after_clamped requires retry_after_ms",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, outcome, failure_reason, retry_after_clamped)
				VALUES ('att-clamped-null', $1, $2, $3, 10, 'failed', 'rate_limited', TRUE)`,
			args: []any{keepID, started, completed},
		},
		{
			name: "retry_scheduled requires next_attempt_at",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, failure_reason, retry_decision)
				VALUES ('att-sched-nonext', $1, $2, $3, 10, 503, 'failed', 'http_5xx', 'retry_scheduled')`,
			args: []any{keepID, started, completed},
		},
		{
			name: "retry_schedule_failed forbids next_attempt_at",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, failure_reason, retry_decision, next_attempt_at)
				VALUES ('att-schedfail-next', $1, $2, $3, 10, 503, 'failed', 'http_5xx', 'retry_schedule_failed', $4)`,
			args: []any{keepID, started, completed, nextAt},
		},
		{
			name: "null retry_decision forbids next_attempt_at",
			sql: `INSERT INTO alert_webhook_attempts (attempt_key, outbox_id, started_at, completed_at, duration_ms, http_status, outcome, failure_reason, next_attempt_at)
				VALUES ('att-null-next', $1, $2, $3, 10, 503, 'failed', 'http_5xx', $4)`,
			args: []any{keepID, started, completed, nextAt},
		},
	}
	for _, tc := range invalidInserts {
		t.Run(tc.name, func(t *testing.T) {
			_, err := conn.Exec(ctx, tc.sql, tc.args...)
			assert.Error(t, err)
		})
	}

	// ON DELETE CASCADE removes child attempts when parent outbox row is deleted.
	_, err = conn.Exec(ctx, `DELETE FROM alert_webhook_outbox WHERE id = $1`, legacyID)
	require.NoError(t, err)

	var legacyAttempts, keepAttempts int
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT COUNT(*) FROM alert_webhook_attempts WHERE outbox_id = $1`, legacyID,
	).Scan(&legacyAttempts))
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT COUNT(*) FROM alert_webhook_attempts WHERE outbox_id = $1`, keepID,
	).Scan(&keepAttempts))
	assert.Equal(t, 0, legacyAttempts)
	assert.Equal(t, 1, keepAttempts)

	// Down migration removes new table and column while preserving surviving outbox rows.
	require.NoError(t, m.Migrate(alertWebhookAttemptsMigration-1))

	var tableExists, colExists bool
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT to_regclass('public.alert_webhook_attempts') IS NOT NULL`,
	).Scan(&tableExists))
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = 'alert_webhook_outbox'
			  AND column_name = 'attempts_pruned_at'
		)`,
	).Scan(&colExists))
	assert.False(t, tableExists)
	assert.False(t, colExists)

	var keepEventID string
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT event_id FROM alert_webhook_outbox WHERE id = $1`, keepID,
	).Scan(&keepEventID))
	assert.Equal(t, "keep-evt", keepEventID)

	// Up migration applies cleanly again after down.
	require.NoError(t, m.Migrate(alertWebhookAttemptsMigration))
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT to_regclass('public.alert_webhook_attempts') IS NOT NULL`,
	).Scan(&tableExists))
	assert.True(t, tableExists)
}
