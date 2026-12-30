package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

func TestStore_AlertWebhookOutbox_RoundTrip(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	trip := storetest.StartAlertTrip(t, store)

	alertID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime.Add(4*time.Minute)))
	require.NoError(t, err)

	openAlerts, err := store.ListOpenAlertHistory(ctx)
	require.NoError(t, err)
	require.Len(t, openAlerts, 1)
	assert.Equal(t, alertID, openAlerts[0].ID)
	assert.Equal(t, alerting.AlertQuiet, openAlerts[0].Kind)
	assert.False(t, openAlerts[0].HasOutbox)

	eventID := uuid.NewString()
	entry := alerting.WebhookOutboxEntry{
		EventID:        eventID,
		AlertHistoryID: &alertID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":%q}`, eventID)),
		NextAttemptAt:  historyTime,
		CreatedAt:      historyTime,
	}

	outboxID, err := store.EnqueueAlertWebhook(ctx, entry)
	require.NoError(t, err)
	assert.Positive(t, outboxID)

	openAlertsAfter, err := store.ListOpenAlertHistory(ctx)
	require.NoError(t, err)
	require.Len(t, openAlertsAfter, 1)
	assert.True(t, openAlertsAfter[0].HasOutbox)

	// Deduplication on event_id conflict:
	dupID, err := store.EnqueueAlertWebhook(ctx, entry)
	require.NoError(t, err)
	assert.Zero(t, dupID, "duplicate event_id insert ignored")

	// Claim pending
	claimed, err := store.ClaimPendingAlertWebhooks(ctx, historyTime.Add(time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	assert.Equal(t, eventID, claimed[0].EventID)
	assert.Equal(t, "pending", claimed[0].Status)
	assert.Equal(t, 0, claimed[0].Attempts)

	// Fail attempt and backoff
	retryAt := time.Now().Add(5 * time.Minute)
	err = store.FailAlertWebhookAttempt(ctx, outboxID, retryAt, 1, 3, "connection refused")
	require.NoError(t, err)

	scheduled, err := store.ListScheduledAlertWebhookRetries(ctx, 10)
	require.NoError(t, err)
	require.Len(t, scheduled, 1)
	assert.Equal(t, outboxID, scheduled[0].ID)
	assert.WithinDuration(t, retryAt, scheduled[0].NextAttemptAt, time.Second)

	// Should not be claimable before retryAt
	claimed, err = store.ClaimPendingAlertWebhooks(ctx, time.Now().Add(2*time.Minute), 10)
	require.NoError(t, err)
	assert.Empty(t, claimed)

	// Claimable at retryAt
	claimed, err = store.ClaimPendingAlertWebhooks(ctx, retryAt, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	assert.Equal(t, 1, claimed[0].Attempts)
	assert.Equal(t, "connection refused", claimed[0].LastError)

	// Mark delivered
	deliveredAt := retryAt.Add(time.Second)
	err = store.MarkAlertWebhookDelivered(ctx, outboxID, deliveredAt, 1)
	require.NoError(t, err)

	// Open alert's outbox row is preserved by pruning
	deleted, err := store.PruneDeliveredAlertWebhooks(ctx, historyTime.Add(3*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, int64(0), deleted, "open alert outbox row must not be pruned")

	// Once the alert clears, pruning deletes it
	require.NoError(t, store.ClearAlert(ctx, alertID, historyTime.Add(2*time.Minute)))
	deleted, err = store.PruneDeliveredAlertWebhooks(ctx, historyTime.Add(3*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, int64(1), deleted)
}

func TestStore_AlertWebhookOutbox_RestartReconciliation_MatchesNanosecondsAndVehicleLabel(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	// RaisedAt with nanoseconds (.123456789)
	raisedAt := historyTime.Add(123456789 * time.Nanosecond)
	alertID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, raisedAt, trip, raisedAt.Add(4*time.Minute)))
	require.NoError(t, err)

	// Production does NOT set AlertHistoryID (it is nil)
	// Payload since is truncated to microsecond as Go does:
	payload := fmt.Sprintf(`{"event":"raised","id":"evt-nano","kind":"quiet","trip_id":%d,"gtfs_trip_id":"%s","since":"%s","vehicle_label":"Bus 1"}`,
		trip.ID, trip.GtfsTripID, raisedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano))

	entry := alerting.WebhookOutboxEntry{
		EventID:       "evt-nano",
		EventType:     "raised",
		Payload:       []byte(payload),
		NextAttemptAt: historyTime,
		CreatedAt:     historyTime,
	}

	outboxID, err := store.EnqueueAlertWebhook(ctx, entry)
	require.NoError(t, err)
	assert.Positive(t, outboxID)

	openAlerts, err := store.ListOpenAlertHistory(ctx)
	require.NoError(t, err)
	require.Len(t, openAlerts, 1)
	assert.Equal(t, alertID, openAlerts[0].ID)
	assert.True(t, openAlerts[0].HasOutbox, "must match outbox record via alert_history_id and restore vehicle label")
	assert.Equal(t, "Bus 1", openAlerts[0].VehicleLabel, "must restore vehicle label from vehicle table or outbox")
}

func TestStore_AlertWebhookOutbox_RecurringAlertWithSameSinceDoesNotMatchOldOutbox(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	// 1. Alert 1 is raised and has a delivered outbox entry.
	alert1ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
	require.NoError(t, err)

	entry1 := alerting.WebhookOutboxEntry{
		EventID:        "evt-rec-1",
		AlertHistoryID: &alert1ID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-rec-1","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q,"since":%q}`, trip.ID, trip.GtfsTripID, historyTime.Format(time.RFC3339Nano))),
		NextAttemptAt:  historyTime,
		CreatedAt:      historyTime,
	}
	outbox1ID, err := store.EnqueueAlertWebhook(ctx, entry1)
	require.NoError(t, err)
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, outbox1ID, historyTime, 1))

	// 2. Alert 1 clears in alert_history.
	require.NoError(t, store.ClearAlert(ctx, alert1ID, historyTime.Add(2*time.Minute)))

	// 3. Alert 2 occurs with the SAME 'since' timestamp, getting a new alert_history row.
	alert2ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
	require.NoError(t, err)
	require.NotEqual(t, alert1ID, alert2ID)

	// 4. Server restarts BEFORE Alert 2's raised webhook is enqueued.
	// ListOpenAlertHistory must NOT match Alert 1's outbox entry: has_outbox must be false.
	openAlerts, err := store.ListOpenAlertHistory(ctx)
	require.NoError(t, err)
	require.Len(t, openAlerts, 1)
	assert.Equal(t, alert2ID, openAlerts[0].ID)
	assert.False(t, openAlerts[0].HasOutbox, "new open alert must not match older outbox entry that had the same since")
}

func TestStore_AlertWebhookOutbox_ListOpenExcludesClearedOutboxRow(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	// 1. Alert 1 is raised in alert_history and both raised and cleared outbox entries exist,
	// while cleared_at is still NULL (e.g. a transient ClearAlert failure before restart).
	alert1ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
	require.NoError(t, err)

	raised1 := alerting.WebhookOutboxEntry{
		EventID:        "evt-open-excl-raised-1",
		AlertHistoryID: &alert1ID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-open-excl-raised-1","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q,"since":%q}`, trip.ID, trip.GtfsTripID, historyTime.Format(time.RFC3339Nano))),
		NextAttemptAt:  historyTime,
		CreatedAt:      historyTime,
	}
	_, err = store.EnqueueAlertWebhook(ctx, raised1)
	require.NoError(t, err)

	cleared1 := alerting.WebhookOutboxEntry{
		EventID:        "evt-open-excl-cleared-1",
		AlertHistoryID: &alert1ID,
		EventType:      "cleared",
		Payload:        []byte(fmt.Sprintf(`{"event":"cleared","id":"evt-open-excl-cleared-1","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q,"since":%q}`, trip.ID, trip.GtfsTripID, historyTime.Format(time.RFC3339Nano))),
		NextAttemptAt:  historyTime.Add(time.Minute),
		CreatedAt:      historyTime.Add(time.Minute),
	}
	_, err = store.EnqueueAlertWebhook(ctx, cleared1)
	require.NoError(t, err)

	// ListOpenAlertHistory must exclude Alert 1 so startup reconciliation will not emit another cleared post.
	openAlerts, err := store.ListOpenAlertHistory(ctx)
	require.NoError(t, err)
	assert.Empty(t, openAlerts, "open row with an already-queued cleared outbox entry must be excluded")

	// 2. Once Alert 1 is closed and a legacy nil-history cleared row from it exists,
	// a new recurring Alert 2 (before its raised outbox row is enqueued) must still appear open.
	require.NoError(t, store.ClearAlert(ctx, alert1ID, historyTime.Add(2*time.Minute)))
	legacyCleared := alerting.WebhookOutboxEntry{
		EventID:       "evt-open-excl-cleared-legacy",
		EventType:     "cleared",
		Payload:       []byte(fmt.Sprintf(`{"event":"cleared","id":"evt-open-excl-cleared-legacy","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt: historyTime.Add(2 * time.Minute),
		CreatedAt:     historyTime.Add(2 * time.Minute),
	}
	_, err = store.EnqueueAlertWebhook(ctx, legacyCleared)
	require.NoError(t, err)

	alert2ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
	require.NoError(t, err)
	require.NotEqual(t, alert1ID, alert2ID)

	openAlerts2, err := store.ListOpenAlertHistory(ctx)
	require.NoError(t, err)
	require.Len(t, openAlerts2, 1)
	assert.Equal(t, alert2ID, openAlerts2[0].ID)
	assert.False(t, openAlerts2[0].HasOutbox)

	// 3. Once Alert 2 has a raised outbox entry followed by a legacy nil-history cleared entry
	// (c.id > awo.id), ListOpenAlertHistory must exclude Alert 2.
	raised2 := alerting.WebhookOutboxEntry{
		EventID:        "evt-open-excl-raised-2",
		AlertHistoryID: &alert2ID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-open-excl-raised-2","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q,"since":%q}`, trip.ID, trip.GtfsTripID, historyTime.Format(time.RFC3339Nano))),
		NextAttemptAt:  historyTime.Add(3 * time.Minute),
		CreatedAt:      historyTime.Add(3 * time.Minute),
	}
	_, err = store.EnqueueAlertWebhook(ctx, raised2)
	require.NoError(t, err)

	legacyAfterRaised2, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:        "evt-open-excl-cleared-legacy-after",
		AlertHistoryID: &alert2ID,
		EventType:      "cleared",
		Payload:        []byte(fmt.Sprintf(`{"event":"cleared","id":"evt-open-excl-cleared-legacy-after","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt:  historyTime.Add(4 * time.Minute),
		CreatedAt:      historyTime.Add(4 * time.Minute),
	})
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, "UPDATE alert_webhook_outbox SET alert_history_id = NULL WHERE id = $1", legacyAfterRaised2)
	require.NoError(t, err)

	openAlerts3, err := store.ListOpenAlertHistory(ctx)
	require.NoError(t, err)
	assert.Empty(t, openAlerts3, "legacy nil-history cleared entry after the latest raised must exclude the open row")
}

func TestStore_AlertWebhookOutbox_ListOpenIncludesReusedRowWithNewerRaised(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	// 1. Episode 1 is raised, its ClearAlert fails (cleared_at stays NULL), and cleared is queued.
	alertID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
	require.NoError(t, err)

	_, err = store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:        "evt-reuse-raised-1",
		AlertHistoryID: &alertID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-reuse-raised-1","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q,"since":%q}`, trip.ID, trip.GtfsTripID, historyTime.Format(time.RFC3339Nano))),
		NextAttemptAt:  historyTime,
		CreatedAt:      historyTime,
	})
	require.NoError(t, err)

	_, err = store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:        "evt-reuse-cleared-1",
		AlertHistoryID: &alertID,
		EventType:      "cleared",
		Payload:        []byte(fmt.Sprintf(`{"event":"cleared","id":"evt-reuse-cleared-1","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q,"since":%q}`, trip.ID, trip.GtfsTripID, historyTime.Format(time.RFC3339Nano))),
		NextAttemptAt:  historyTime.Add(time.Minute),
		CreatedAt:      historyTime.Add(time.Minute),
	})
	require.NoError(t, err)

	// 2. Alert recurs before restart: RaiseAlert reuses the open row and enqueues a newer raised.
	reusedID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
	require.NoError(t, err)
	require.Equal(t, alertID, reusedID)

	_, err = store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:        "evt-reuse-raised-2",
		AlertHistoryID: &alertID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-reuse-raised-2","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q,"since":%q}`, trip.ID, trip.GtfsTripID, historyTime.Format(time.RFC3339Nano))),
		NextAttemptAt:  historyTime.Add(2 * time.Minute),
		CreatedAt:      historyTime.Add(2 * time.Minute),
	})
	require.NoError(t, err)

	openAlerts, err := store.ListOpenAlertHistory(ctx)
	require.NoError(t, err)
	require.Len(t, openAlerts, 1)
	assert.Equal(t, alertID, openAlerts[0].ID)
	assert.True(t, openAlerts[0].HasOutbox, "open row reused by a newer raised must be returned so startup does not re-emit raised")
}

func TestStore_AlertWebhookOutbox_ReleaseClaimedOnStopAndNoClearedBeforeRaised(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	raisedEntry := alerting.WebhookOutboxEntry{
		EventID:       "evt-raised",
		EventType:     "raised",
		Payload:       []byte(fmt.Sprintf(`{"event":"raised","id":"evt-raised","kind":"quiet","trip_id":%d,"gtfs_trip_id":"%s"}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt: historyTime,
		CreatedAt:     historyTime,
	}
	clearedEntry := alerting.WebhookOutboxEntry{
		EventID:       "evt-cleared",
		EventType:     "cleared",
		Payload:       []byte(fmt.Sprintf(`{"event":"cleared","id":"evt-cleared","kind":"quiet","trip_id":%d,"gtfs_trip_id":"%s"}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt: historyTime,
		CreatedAt:     historyTime.Add(time.Minute),
	}

	raisedID, err := store.EnqueueAlertWebhook(ctx, raisedEntry)
	require.NoError(t, err)
	clearedID, err := store.EnqueueAlertWebhook(ctx, clearedEntry)
	require.NoError(t, err)

	// Claim with limit 1 claims raised (lower id)
	claimed, err := store.ClaimPendingAlertWebhooks(ctx, historyTime, 1)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	assert.Equal(t, raisedID, claimed[0].ID)

	// While raised is in flight (claimed_until in future), cleared must NOT be claimed
	claimedNext, err := store.ClaimPendingAlertWebhooks(ctx, historyTime, 1)
	require.NoError(t, err)
	assert.Empty(t, claimedNext, "cleared must not be claimed while raised is in flight")

	// On stop: release claimed raised row
	err = store.ReleaseClaimedAlertWebhooks(ctx, []int64{raisedID}, historyTime)
	require.NoError(t, err)

	// Now raised is claimable again: only the oldest pending event (raised) is claimed
	reclaimed, err := store.ClaimPendingAlertWebhooks(ctx, historyTime, 2)
	require.NoError(t, err)
	require.Len(t, reclaimed, 1)
	assert.Equal(t, raisedID, reclaimed[0].ID)

	// Once raised is marked delivered, cleared becomes claimable
	err = store.MarkAlertWebhookDelivered(ctx, raisedID, historyTime, 1)
	require.NoError(t, err)

	reclaimedCleared, err := store.ClaimPendingAlertWebhooks(ctx, historyTime, 2)
	require.NoError(t, err)
	require.Len(t, reclaimedCleared, 1)
	assert.Equal(t, clearedID, reclaimedCleared[0].ID)

	err = store.MarkAlertWebhookDelivered(ctx, clearedID, historyTime, 1)
	require.NoError(t, err)

	count, err := store.CountPendingAlertWebhooks(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, count)
}

func TestStore_AlertWebhookOutbox_FailedRaiseExcludedFromStartupReconciliation(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	raisedAt := historyTime
	alertID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, raisedAt, trip, raisedAt.Add(4*time.Minute)))
	require.NoError(t, err)

	entry := alerting.WebhookOutboxEntry{
		EventID:       "evt-failed-raise",
		EventType:     "raised",
		Payload:       []byte(fmt.Sprintf(`{"event":"raised","id":"evt-failed-raise","kind":"quiet","trip_id":%d,"gtfs_trip_id":"%s","since":"%s"}`, trip.ID, trip.GtfsTripID, raisedAt.UTC().Format(time.RFC3339Nano))),
		NextAttemptAt: historyTime,
		CreatedAt:     historyTime,
	}

	outboxID, err := store.EnqueueAlertWebhook(ctx, entry)
	require.NoError(t, err)

	// Fail all 4 attempts so status becomes 'failed'
	err = store.FailAlertWebhookAttempt(ctx, outboxID, historyTime, 4, 4, "all retries exhausted")
	require.NoError(t, err)

	// ListOpenAlertHistory must NOT count failed raised row as sent (has_outbox must be false)
	openAlerts, err := store.ListOpenAlertHistory(ctx)
	require.NoError(t, err)
	require.Len(t, openAlerts, 1)
	assert.Equal(t, alertID, openAlerts[0].ID)
	assert.False(t, openAlerts[0].HasOutbox, "failed raised outbox row must not be counted as sent")
}

func TestStore_AlertWebhookOutbox_RecurringAlertHeldWhileEarlierEventsPending(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	raised1 := alerting.WebhookOutboxEntry{
		EventID:       "evt-r1",
		EventType:     "raised",
		Payload:       []byte(fmt.Sprintf(`{"event":"raised","id":"evt-r1","kind":"quiet","trip_id":%d,"gtfs_trip_id":"%s"}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt: historyTime,
		CreatedAt:     historyTime,
	}
	cleared2 := alerting.WebhookOutboxEntry{
		EventID:       "evt-c2",
		EventType:     "cleared",
		Payload:       []byte(fmt.Sprintf(`{"event":"cleared","id":"evt-c2","kind":"quiet","trip_id":%d,"gtfs_trip_id":"%s"}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt: historyTime,
		CreatedAt:     historyTime.Add(time.Minute),
	}
	raised3 := alerting.WebhookOutboxEntry{
		EventID:       "evt-r3",
		EventType:     "raised",
		Payload:       []byte(fmt.Sprintf(`{"event":"raised","id":"evt-r3","kind":"quiet","trip_id":%d,"gtfs_trip_id":"%s"}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt: historyTime,
		CreatedAt:     historyTime.Add(2 * time.Minute),
	}

	r1ID, err := store.EnqueueAlertWebhook(ctx, raised1)
	require.NoError(t, err)

	// 1. raised 1 is claimed (simulating in-flight send or failed mark-delivered)
	claimed, err := store.ClaimPendingAlertWebhooks(ctx, historyTime, 1)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	assert.Equal(t, r1ID, claimed[0].ID)

	// 2. Alert clears: cleared 2 is enqueued
	c2ID, err := store.EnqueueAlertWebhook(ctx, cleared2)
	require.NoError(t, err)

	// 3. Alert returns: raised 3 is enqueued
	r3ID, err := store.EnqueueAlertWebhook(ctx, raised3)
	require.NoError(t, err)

	// While raised 1 is claimed (claimed_until in future), neither cleared 2 nor raised 3 can be claimed
	claimedWhileInFlight, err := store.ClaimPendingAlertWebhooks(ctx, historyTime, 10)
	require.NoError(t, err)
	assert.Empty(t, claimedWhileInFlight, "neither cleared 2 nor raised 3 can be claimed while raised 1 is claimed")

	// 4. Claim runs out on raised 1: only the oldest pending event (r1) is claimed
	reclaimed1, err := store.ClaimPendingAlertWebhooks(ctx, historyTime.Add(6*time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, reclaimed1, 1)
	assert.Equal(t, r1ID, reclaimed1[0].ID)
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, r1ID, historyTime.Add(6*time.Minute), 1))

	// Once r1 is delivered, cleared 2 is claimed
	reclaimed2, err := store.ClaimPendingAlertWebhooks(ctx, historyTime.Add(6*time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, reclaimed2, 1)
	assert.Equal(t, c2ID, reclaimed2[0].ID)
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, c2ID, historyTime.Add(6*time.Minute), 1))

	// Once cleared 2 is delivered, raised 3 is claimed
	reclaimed3, err := store.ClaimPendingAlertWebhooks(ctx, historyTime.Add(6*time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, reclaimed3, 1)
	assert.Equal(t, r3ID, reclaimed3[0].ID)
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, r3ID, historyTime.Add(6*time.Minute), 1))
}

func TestStore_AlertWebhookOutbox_PruneSkipsDeliveredRaisedForOpenAlert(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	trip := storetest.StartAlertTrip(t, store)

	cutoff := time.Now().UTC()
	eventTime := cutoff.Add(-2 * time.Hour)

	// 1. Raise alert 1 (remains open)
	alert1ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, eventTime, trip, eventTime.Add(4*time.Minute)))
	require.NoError(t, err)

	// 2. Raise alert 2 and clear it
	alert2ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertNotMoving, eventTime, trip, eventTime.Add(4*time.Minute)))
	require.NoError(t, err)
	require.NoError(t, store.ClearAlert(ctx, alert2ID, eventTime.Add(time.Minute)))

	// Enqueue delivered 'raised' outbox entry for open alert 1
	e1 := alerting.WebhookOutboxEntry{
		EventID:        uuid.NewString(),
		AlertHistoryID: &alert1ID,
		EventType:      "raised",
		Payload:        []byte(`{"event":"raised"}`),
		NextAttemptAt:  eventTime,
		CreatedAt:      eventTime,
	}
	outbox1ID, err := store.EnqueueAlertWebhook(ctx, e1)
	require.NoError(t, err)
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, outbox1ID, eventTime, 1))

	// Enqueue delivered 'raised' outbox entry for cleared alert 2
	e2 := alerting.WebhookOutboxEntry{
		EventID:        uuid.NewString(),
		AlertHistoryID: &alert2ID,
		EventType:      "raised",
		Payload:        []byte(`{"event":"raised"}`),
		NextAttemptAt:  eventTime,
		CreatedAt:      eventTime,
	}
	outbox2ID, err := store.EnqueueAlertWebhook(ctx, e2)
	require.NoError(t, err)
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, outbox2ID, eventTime, 1))

	// Prune with cutoff: cleared alert's outbox row should be deleted, open alert's row must be preserved
	deleted, err := store.PruneDeliveredAlertWebhooks(ctx, cutoff)
	require.NoError(t, err)
	assert.Equal(t, int64(1), deleted, "only the cleared alert outbox row should be pruned")

	// Once alert 1 clears, it can be pruned
	require.NoError(t, store.ClearAlert(ctx, alert1ID, time.Now()))
	deletedAfterClear, err := store.PruneDeliveredAlertWebhooks(ctx, cutoff)
	require.NoError(t, err)
	assert.Equal(t, int64(1), deletedAfterClear, "open alert outbox row can be pruned once cleared")
}

// retryAllFailed sends the failed posts again and returns how many went, after
// checking that CountRetryableAlertWebhooks, which decides whether the Alerts
// page offers Retry all, says the same number.
func retryAllFailed(t *testing.T, st *store.Store) (int64, error) {
	t.Helper()
	retryable, err := st.CountRetryableAlertWebhooks(context.Background())
	require.NoError(t, err)
	n, err := st.RetryAllFailedAlertWebhooks(context.Background())
	assert.EqualValues(t, n, retryable, "the posts counted as retryable must be the ones sent again")
	return n, err
}

func TestStore_AlertWebhook_CountAndListFailed(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	now := time.Now()

	countBefore, err := store.CountFailedAlertWebhooks(ctx)
	require.NoError(t, err)

	payload := []byte(`{"event":"raised","kind":"quiet","trip_id":2001,"gtfs_trip_id":"T-FAIL-1"}`)
	id, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:       uuid.NewString(),
		EventType:     "raised",
		Payload:       payload,
		NextAttemptAt: now,
		CreatedAt:     now,
	})
	require.NoError(t, err)

	// Fail the entry (attempts = maxAttempts = 5 marks it 'failed')
	err = store.FailAlertWebhookAttempt(ctx, id, now, 5, 5, "500 Internal Server Error")
	require.NoError(t, err)

	countAfter, err := store.CountFailedAlertWebhooks(ctx)
	require.NoError(t, err)
	assert.Equal(t, countBefore+1, countAfter)

	list, err := store.ListFailedAlertWebhooks(ctx, 10, 0)
	require.NoError(t, err)
	require.NotEmpty(t, list)
	assert.Equal(t, id, list[0].ID)
	assert.Equal(t, "failed", list[0].Status)
	assert.Equal(t, "500 Internal Server Error", list[0].LastError)
}

func TestStore_AlertWebhook_RetryFailed_StatusGuard(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	now := time.Now()

	payload := []byte(`{"event":"raised","kind":"quiet","trip_id":2002,"gtfs_trip_id":"T-FAIL-2"}`)
	id, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:       uuid.NewString(),
		EventType:     "raised",
		Payload:       payload,
		NextAttemptAt: now,
		CreatedAt:     now,
	})
	require.NoError(t, err)

	// Guard: cannot retry pending entry
	n, err := store.RetryFailedAlertWebhook(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)

	// Fail the entry
	err = store.FailAlertWebhookAttempt(ctx, id, now, 5, 5, "dial timeout")
	require.NoError(t, err)

	// Retry succeeds
	n, err = store.RetryFailedAlertWebhook(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	// Already reset to pending, second retry affects 0 rows
	n, err = store.RetryFailedAlertWebhook(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)
}

func TestStore_AlertWebhook_Retry_SupersededStaysFailed(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	now := time.Now()

	raisedPayload := []byte(`{"event":"raised","kind":"quiet","trip_id":2003,"gtfs_trip_id":"T-SUPER-1"}`)
	clearedPayload := []byte(`{"event":"cleared","kind":"quiet","trip_id":2003,"gtfs_trip_id":"T-SUPER-1"}`)

	// 1. Enqueue "raised" and fail it
	raisedID, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:       uuid.NewString(),
		EventType:     "raised",
		Payload:       raisedPayload,
		NextAttemptAt: now,
		CreatedAt:     now,
	})
	require.NoError(t, err)

	err = store.FailAlertWebhookAttempt(ctx, raisedID, now, 5, 5, "chat endpoint down")
	require.NoError(t, err)

	// 2. Enqueue "cleared" and mark it delivered
	clearedID, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:       uuid.NewString(),
		EventType:     "cleared",
		Payload:       clearedPayload,
		NextAttemptAt: now,
		CreatedAt:     now,
	})
	require.NoError(t, err)

	err = store.MarkAlertWebhookDelivered(ctx, clearedID, now, 1)
	require.NoError(t, err)

	// 3. RetryAll: superseded "raised" must NOT be re-queued
	n, err := retryAllFailed(t, store)
	require.NoError(t, err)
	assert.Equal(t, int64(0), n, "superseded raised alert must not be retried")

	// 4. Single retry on raisedID also must not re-queue
	n, err = store.RetryFailedAlertWebhook(ctx, raisedID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), n, "superseded raised alert must not be retried individually")

	// 5. Verify row remains failed in outbox
	list, err := store.ListFailedAlertWebhooks(ctx, 10, 0)
	require.NoError(t, err)
	var found bool
	for _, entry := range list {
		if entry.ID == raisedID {
			found = true
			assert.Equal(t, "failed", entry.Status)
		}
	}
	assert.True(t, found, "superseded raised alert should remain in failed state")
}

func TestStore_AlertWebhookOutbox_RetryAllSendsAnAlertOnce(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	now := time.Now()
	payload := []byte(`{"event":"raised","kind":"quiet","trip_id":2004,"gtfs_trip_id":"T-TWICE-1"}`)

	// The same alert raised and failed twice, as after a server restart.
	var ids []int64
	for range 2 {
		id, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:       uuid.NewString(),
			EventType:     "raised",
			Payload:       payload,
			NextAttemptAt: now,
			CreatedAt:     now,
		})
		require.NoError(t, err)
		require.NoError(t, store.FailAlertWebhookAttempt(ctx, id, now, 5, 5, "chat endpoint down"))
		ids = append(ids, id)
	}

	n, err := retryAllFailed(t, store)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "only the newer post must be re-queued")

	failed, err := store.ListFailedAlertWebhooks(ctx, 10, 0)
	require.NoError(t, err)
	require.Len(t, failed, 1)
	assert.Equal(t, ids[0], failed[0].ID, "the older post must stay failed")
}

func TestStore_AlertWebhook_RetryUsesCreatedAtBeforeID(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	_, err := store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})

	now := time.Now()
	payload := []byte(`{"event":"raised","kind":"quiet","trip_id":2010,"gtfs_trip_id":"T-ORDER-1"}`)

	enqueueAndFail := func(createdAt time.Time) int64 {
		t.Helper()

		id, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:       uuid.NewString(),
			EventType:     "raised",
			Payload:       payload,
			NextAttemptAt: now,
			CreatedAt:     createdAt,
		})
		require.NoError(t, err)
		require.NoError(t, store.FailAlertWebhookAttempt(ctx, id, now, 5, 5, "chat endpoint down"))
		return id
	}

	// Insert the newer event first, giving it a lower ID, then insert the
	// older event with a higher ID. ID order therefore disagrees with time.
	newerID := enqueueAndFail(now.Add(time.Minute))
	olderID := enqueueAndFail(now)
	assert.Less(t, newerID, olderID)

	// A single retry must leave the older event failed because it is
	// superseded by the newer event, despite its higher ID.
	n, err := store.RetryFailedAlertWebhook(ctx, olderID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), n)

	// Retry All should retry only the chronologically newer event.
	n, err = retryAllFailed(t, store)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	failed, err := store.ListFailedAlertWebhooks(ctx, 10, 0)
	require.NoError(t, err)
	require.Len(t, failed, 1)
	assert.Equal(t, olderID, failed[0].ID)
}

func TestStore_AlertWebhook_Retry_RaisedOfAnEndedAlert(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	fail := func(t *testing.T, eventType string, alertID int64, trip model.TripSummary) int64 {
		t.Helper()
		id, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:        uuid.NewString(),
			AlertHistoryID: &alertID,
			EventType:      eventType,
			Payload:        fmt.Appendf(nil, `{"event":%q,"kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, eventType, trip.ID, trip.GtfsTripID),
			NextAttemptAt:  historyTime,
			CreatedAt:      historyTime,
		})
		require.NoError(t, err)
		require.NoError(t, store.FailAlertWebhookAttempt(ctx, id, historyTime, 4, 4, "answered 500"))
		return id
	}
	cases := []struct {
		name          string
		ended         bool
		clearedFailed bool
		wantOne       int64
		wantAll       int64
	}{
		{name: "the alert is still open", wantOne: 1, wantAll: 1},
		{name: "it ended over a restart, so no cleared post follows", ended: true},
		{name: "its cleared post failed too, and goes out alone", ended: true, clearedFailed: true, wantAll: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
			require.NoError(t, err)
			t.Cleanup(func() {
				_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
			})
			trip := storetest.StartAlertTrip(t, store)
			alertID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
			require.NoError(t, err)
			raisedID := fail(t, "raised", alertID, trip)
			if tc.ended {
				require.NoError(t, store.ClearAlert(ctx, alertID, historyTime.Add(time.Minute)))
			}
			if tc.clearedFailed {
				fail(t, "cleared", alertID, trip)
			}

			n, err := store.RetryFailedAlertWebhook(ctx, raisedID)
			require.NoError(t, err)
			assert.Equal(t, tc.wantOne, n)

			require.NoError(t, store.FailAlertWebhookAttempt(ctx, raisedID, historyTime, 4, 4, "answered 500"))
			n, err = retryAllFailed(t, store)
			require.NoError(t, err)
			assert.Equal(t, tc.wantAll, n)
		})
	}
}

func TestStore_AlertWebhookOutbox_ListUnsentClearedAlertHistory(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	// 1. Alert is raised in alert_history and has a raised outbox entry
	alertID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
	require.NoError(t, err)

	entry := alerting.WebhookOutboxEntry{
		EventID:        "evt-crash-test",
		AlertHistoryID: &alertID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-crash-test","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt:  historyTime,
		CreatedAt:      historyTime,
	}
	_, err = store.EnqueueAlertWebhook(ctx, entry)
	require.NoError(t, err)

	// While alert is still open, unsent cleared list is empty
	unsent, err := store.ListUnsentClearedAlertHistory(ctx)
	require.NoError(t, err)
	assert.Empty(t, unsent)

	// 2. Alert is cleared in alert_history (simulating a crash before cleared webhook outbox is queued)
	clearedAt := historyTime.Add(5 * time.Minute)
	require.NoError(t, store.ClearAlert(ctx, alertID, clearedAt))

	// Now it appears in unsent cleared list
	unsentAfterClear, err := store.ListUnsentClearedAlertHistory(ctx)
	require.NoError(t, err)
	require.Len(t, unsentAfterClear, 1)
	assert.Equal(t, alertID, unsentAfterClear[0].ID)

	// 3. Once cleared webhook is enqueued, it is no longer unsent
	clearedEntry := alerting.WebhookOutboxEntry{
		EventID:        "evt-crash-cleared",
		AlertHistoryID: &alertID,
		EventType:      "cleared",
		Payload:        []byte(fmt.Sprintf(`{"event":"cleared","id":"evt-crash-cleared","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt:  clearedAt,
		CreatedAt:      clearedAt,
	}
	_, err = store.EnqueueAlertWebhook(ctx, clearedEntry)
	require.NoError(t, err)

	unsentFinal, err := store.ListUnsentClearedAlertHistory(ctx)
	require.NoError(t, err)
	assert.Empty(t, unsentFinal)
}

// The webhook reads this list at startup and gives up after 5 seconds, which
// loses the clears it was to send. Alerts are kept forever by default, so the
// read has to stay quick with a long history behind it.
func TestStore_AlertWebhookOutbox_ListUnsentClearedWithLongHistory(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.SetupTripTestData(t, store)
	_, err := store.Pool().Exec(ctx, "TRUNCATE alert_webhook_attempts, alert_webhook_outbox, alert_history")
	require.NoError(t, err)
	// Before the trips go: deleting them one by one looks each one up in both.
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "TRUNCATE alert_webhook_attempts, alert_webhook_outbox, alert_history")
	})

	_, err = store.Pool().Exec(ctx, `
		WITH ended AS (
			INSERT INTO trips (user_id, vehicle_id, route_id, gtfs_trip_id, start_time, end_time, status)
			SELECT $1, 'bus-trip-1', 'R1', 'long-' || n, $2::timestamptz + n * interval '1 minute',
			       $2::timestamptz + (n + 30) * interval '1 minute', 'completed'
			FROM generate_series(1, 20000) AS n
			RETURNING id, vehicle_id, route_id, gtfs_trip_id, start_time, end_time
		)
		INSERT INTO alert_history (kind, vehicle_id, trip_id, gtfs_trip_id, route_id, raised_at, cleared_at)
		SELECT 'quiet', vehicle_id, id, gtfs_trip_id, route_id, start_time, end_time FROM ended`, userID, historyTime)
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, `
		INSERT INTO alert_webhook_outbox (event_id, alert_history_id, event_type, payload, status, attempts, created_at, delivered_at)
		SELECT 'long-' || e.event_type || ah.id, ah.id, e.event_type,
		       jsonb_build_object('kind', ah.kind, 'trip_id', ah.trip_id, 'gtfs_trip_id', ah.gtfs_trip_id, 'since', ah.raised_at),
		       'delivered', 1, e.at, e.at
		FROM alert_history ah
		CROSS JOIN LATERAL (VALUES ('raised', ah.raised_at), ('cleared', ah.cleared_at)) AS e(event_type, at)
		WHERE ah.gtfs_trip_id LIKE 'long-%'
		ORDER BY e.at`)
	require.NoError(t, err)

	// The server went away before the last alert's clear was queued.
	var lost int64
	require.NoError(t, store.Pool().QueryRow(ctx, `
		DELETE FROM alert_webhook_outbox
		WHERE event_type = 'cleared'
		  AND alert_history_id = (SELECT id FROM alert_history WHERE gtfs_trip_id = 'long-20000')
		RETURNING alert_history_id`).Scan(&lost))
	_, err = store.Pool().Exec(ctx, "ANALYZE alert_history, alert_webhook_outbox")
	require.NoError(t, err)

	startupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	unsent, err := store.ListUnsentClearedAlertHistory(startupCtx)
	require.NoError(t, err)
	require.Len(t, unsent, 1)
	assert.Equal(t, lost, unsent[0].ID)
}

func TestStore_AlertWebhookOutbox_ListUnsentClearedSkipsWhenNewerRaisedExists(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	// 1. Alert 1 is raised through the outbox.
	alert1ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
	require.NoError(t, err)

	entry1 := alerting.WebhookOutboxEntry{
		EventID:        "evt-skip-1",
		AlertHistoryID: &alert1ID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-skip-1","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt:  historyTime,
		CreatedAt:      historyTime,
	}
	outbox1ID, err := store.EnqueueAlertWebhook(ctx, entry1)
	require.NoError(t, err)
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, outbox1ID, historyTime, 1))

	// Alert 1 is cleared in alert_history (simulating in-memory clear where outbox enqueue failed).
	require.NoError(t, store.ClearAlert(ctx, alert1ID, historyTime.Add(2*time.Minute)))

	// 2. The same alert is raised again as alert 2, delivered, and remains open.
	t2 := historyTime.Add(5 * time.Minute)
	alert2ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, t2, trip, t2))
	require.NoError(t, err)
	require.NotEqual(t, alert1ID, alert2ID)

	entry2 := alerting.WebhookOutboxEntry{
		EventID:        "evt-skip-2",
		AlertHistoryID: &alert2ID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-skip-2","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt:  t2,
		CreatedAt:      t2,
	}
	outbox2ID, err := store.EnqueueAlertWebhook(ctx, entry2)
	require.NoError(t, err)
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, outbox2ID, t2, 1))

	// 3. ListUnsentClearedAlertHistory must skip alert 1 because a newer raised outbox entry exists
	// for the same alert (alert 2 is currently active).
	unsent, err := store.ListUnsentClearedAlertHistory(ctx)
	require.NoError(t, err)
	assert.Empty(t, unsent, "must skip cleared alert when a newer raised exists for the same alert")
}

func TestStore_AlertWebhookOutbox_ListUnsentClearedSkipsWhenNewerRaisedPendingOrFailed(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	// Alert 1 is raised and delivered.
	alert1ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
	require.NoError(t, err)

	entry1 := alerting.WebhookOutboxEntry{
		EventID:        "evt-pending-1",
		AlertHistoryID: &alert1ID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-pending-1","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt:  historyTime,
		CreatedAt:      historyTime,
	}
	outbox1ID, err := store.EnqueueAlertWebhook(ctx, entry1)
	require.NoError(t, err)
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, outbox1ID, historyTime, 1))

	// Alert 1 is cleared, but its cleared webhook wasn't queued.
	require.NoError(t, store.ClearAlert(ctx, alert1ID, historyTime.Add(2*time.Minute)))

	// The same alert is raised again, but this newer raise remains pending.
	t2 := historyTime.Add(5 * time.Minute)
	alert2ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, t2, trip, t2))
	require.NoError(t, err)
	require.NotEqual(t, alert1ID, alert2ID)

	entry2 := alerting.WebhookOutboxEntry{
		EventID:        "evt-pending-2",
		AlertHistoryID: &alert2ID,
		EventType:      "raised",
		Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-pending-2","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
		NextAttemptAt:  t2,
		CreatedAt:      t2,
	}
	outbox2ID, err := store.EnqueueAlertWebhook(ctx, entry2)
	require.NoError(t, err)

	// Do not replay an old clear over a newer raise, even while that raise is pending.
	unsent, err := store.ListUnsentClearedAlertHistory(ctx)
	require.NoError(t, err)
	assert.Empty(t, unsent)
	// A failed newer raise must also prevent replaying the old clear.
	require.NoError(t, store.FailAlertWebhookAttempt(
		ctx, outbox2ID, t2.Add(time.Minute), 1, 1, "permanent failure",
	))
	unsent, err = store.ListUnsentClearedAlertHistory(ctx)
	require.NoError(t, err)
	assert.Empty(t, unsent, "do not replay an old clear over a newer failed raise")
}

func TestStore_AlertWebhookOutbox_ListUnsentClearedIgnoresPriorCleared(t *testing.T) {
	t.Run("legacy cleared from prior episode does not suppress newer episode", func(t *testing.T) {
		store := storetest.New(t)
		ctx := context.Background()
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
		t.Cleanup(func() {
			_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
		})
		trip := storetest.StartAlertTrip(t, store)

		// 1. Prior episode closes and leaves a nil-history cleared outbox row.
		alert1ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
		require.NoError(t, err)
		require.NoError(t, store.ClearAlert(ctx, alert1ID, historyTime.Add(time.Minute)))
		_, err = store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:       "evt-prior-legacy-cleared",
			EventType:     "cleared",
			Payload:       []byte(fmt.Sprintf(`{"event":"cleared","id":"evt-prior-legacy-cleared","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
			NextAttemptAt: historyTime.Add(time.Minute),
			CreatedAt:     historyTime.Add(time.Minute),
		})
		require.NoError(t, err)

		// 2. Episode 2 raises and delivers raised, then ClearAlert closes it before cleared is queued.
		t2 := historyTime.Add(5 * time.Minute)
		alert2ID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, t2, trip, t2))
		require.NoError(t, err)
		require.NotEqual(t, alert1ID, alert2ID)

		_, err = store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:        "evt-ep2-raised",
			AlertHistoryID: &alert2ID,
			EventType:      "raised",
			Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-ep2-raised","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q,"since":%q}`, trip.ID, trip.GtfsTripID, t2.Format(time.RFC3339Nano))),
			NextAttemptAt:  t2,
			CreatedAt:      t2,
		})
		require.NoError(t, err)
		require.NoError(t, store.ClearAlert(ctx, alert2ID, t2.Add(time.Minute)))

		unsent, err := store.ListUnsentClearedAlertHistory(ctx)
		require.NoError(t, err)
		require.Len(t, unsent, 1)
		assert.Equal(t, alert2ID, unsent[0].ID, "older nil-history cleared row must not suppress crash recovery for episode 2")
	})

	t.Run("earlier cleared for reused history ID does not suppress newer episode", func(t *testing.T) {
		store := storetest.New(t)
		ctx := context.Background()
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
		t.Cleanup(func() {
			_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
		})
		trip := storetest.StartAlertTrip(t, store)

		// 1. Alert raises, ClearAlert fails (cleared_at stays NULL), and cleared #1 is queued.
		alertID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, historyTime, trip, historyTime))
		require.NoError(t, err)
		_, err = store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:        "evt-reused-unsent-r1",
			AlertHistoryID: &alertID,
			EventType:      "raised",
			Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-reused-unsent-r1","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
			NextAttemptAt:  historyTime,
			CreatedAt:      historyTime,
		})
		require.NoError(t, err)
		_, err = store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:        "evt-reused-unsent-c1",
			AlertHistoryID: &alertID,
			EventType:      "cleared",
			Payload:        []byte(fmt.Sprintf(`{"event":"cleared","id":"evt-reused-unsent-c1","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
			NextAttemptAt:  historyTime.Add(time.Minute),
			CreatedAt:      historyTime.Add(time.Minute),
		})
		require.NoError(t, err)

		// 2. Recurrence reuses alertID with raised #2, then ClearAlert closes it before cleared #2 is queued.
		t2 := historyTime.Add(5 * time.Minute)
		reusedID, err := store.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, t2, trip, t2))
		require.NoError(t, err)
		require.Equal(t, alertID, reusedID)
		_, err = store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:        "evt-reused-unsent-r2",
			AlertHistoryID: &alertID,
			EventType:      "raised",
			Payload:        []byte(fmt.Sprintf(`{"event":"raised","id":"evt-reused-unsent-r2","kind":"quiet","trip_id":%d,"gtfs_trip_id":%q}`, trip.ID, trip.GtfsTripID)),
			NextAttemptAt:  t2,
			CreatedAt:      t2,
		})
		require.NoError(t, err)
		require.NoError(t, store.ClearAlert(ctx, alertID, t2.Add(time.Minute)))

		unsent, err := store.ListUnsentClearedAlertHistory(ctx)
		require.NoError(t, err)
		require.Len(t, unsent, 1)
		assert.Equal(t, alertID, unsent[0].ID, "cleared #1 preceding raised #2 on a reused history ID must not suppress cleared #2")
	})
}

func TestStore_AlertWebhookOutbox_HasPendingAlertWebhook(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})

	trip := storetest.StartAlertTrip(t, store)
	createdAt := historyTime

	outboxID, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:   "evt-has-pending",
		EventType: "raised",
		Payload: []byte(fmt.Sprintf(
			`{"kind":%q,"trip_id":%d,"gtfs_trip_id":%q}`,
			string(alerting.AlertQuiet), trip.ID, trip.GtfsTripID,
		)),
		NextAttemptAt: createdAt,
		CreatedAt:     createdAt,
	})
	require.NoError(t, err)
	require.Positive(t, outboxID)

	equalPending, err := store.HasPendingAlertWebhook(
		ctx,
		string(alerting.AlertQuiet),
		trip.ID,
		trip.GtfsTripID,
		createdAt,
	)
	require.NoError(t, err)
	assert.True(t, equalPending, "row with the same timestamp must be treated as a predecessor")

	pending, err := store.HasPendingAlertWebhook(
		ctx,
		string(alerting.AlertQuiet),
		trip.ID,
		trip.GtfsTripID,
		createdAt.Add(time.Second),
	)
	require.NoError(t, err)
	assert.True(t, pending, "matching pending outbox row should be found")

	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, outboxID, createdAt.Add(time.Second), 1))

	pending, err = store.HasPendingAlertWebhook(
		ctx,
		string(alerting.AlertQuiet),
		trip.ID,
		trip.GtfsTripID,
		createdAt.Add(time.Second),
	)
	require.NoError(t, err)
	assert.False(t, pending, "delivered row should not count as pending")
}

// The Alerts page hides Retry where AlertOver is true, so it has to be true for
// the raised posts RetryFailedAlertWebhook refuses as ended, and no others.
func TestStore_AlertWebhook_ListFailed_AlertOver(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})
	trip := storetest.StartAlertTrip(t, store)

	raise := func(kind string) int64 {
		t.Helper()
		id, err := store.RaiseAlert(ctx, alertingtest.Alert(kind, historyTime, trip, historyTime))
		require.NoError(t, err)
		return id
	}
	end := func(alertID int64) {
		t.Helper()
		require.NoError(t, store.ClearAlert(ctx, alertID, historyTime.Add(time.Minute)))
	}
	failedPost := func(eventType string, alertID int64) int64 {
		t.Helper()
		id, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:        uuid.NewString(),
			AlertHistoryID: &alertID,
			EventType:      eventType,
			Payload:        fmt.Appendf(nil, `{"event":%q}`, eventType),
			NextAttemptAt:  historyTime,
			CreatedAt:      historyTime,
		})
		require.NoError(t, err)
		require.NoError(t, store.FailAlertWebhookAttempt(ctx, id, historyTime, 4, 4, "answered 500"))
		return id
	}

	ended := raise(alerting.AlertQuiet)
	endedRaised := failedPost("raised", ended)
	end(ended)
	endedCleared := failedPost("cleared", ended)

	openRaised := failedPost("raised", raise(alerting.AlertNotMoving))

	// The first quiet alert has ended, so this one gets a new history row.
	// Deleting it sets the post's alert_history_id to NULL, as pruning does.
	pruned := raise(alerting.AlertQuiet)
	prunedRaised := failedPost("raised", pruned)
	end(pruned)
	_, err = store.Pool().Exec(ctx, "DELETE FROM alert_history WHERE id = $1", pruned)
	require.NoError(t, err)

	failed, err := store.ListFailedAlertWebhooks(ctx, 10, 0)
	require.NoError(t, err)

	alertOver := make(map[int64]bool, len(failed))
	for _, entry := range failed {
		alertOver[entry.ID] = entry.AlertOver
		if entry.ID == prunedRaised {
			assert.Nil(t, entry.AlertHistoryID, "the history row must be gone")
		}
	}
	assert.Equal(t, map[int64]bool{
		endedRaised:  true,
		openRaised:   false,
		endedCleared: false,
		prunedRaised: false,
	}, alertOver)
}

func TestStore_AlertWebhookOutbox_RetryUsesCreatedAtThenID(t *testing.T) {
	for _, retryAll := range []bool{false, true} {
		name := "single retry"
		if retryAll {
			name = "retry all"
		}

		t.Run(name, func(t *testing.T) {
			store := storetest.New(t)
			ctx := context.Background()

			_, err := store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
			require.NoError(t, err)
			t.Cleanup(func() {
				_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
			})

			trip := storetest.StartAlertTrip(t, store)

			enqueueFailed := func(eventID string, createdAt time.Time) int64 {
				t.Helper()

				payload := []byte(fmt.Sprintf(
					`{"event":"raised","id":%q,"kind":%q,"trip_id":%d,"gtfs_trip_id":%q}`,
					eventID,
					string(alerting.AlertQuiet),
					trip.ID,
					trip.GtfsTripID,
				))

				id, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
					EventID:       eventID,
					EventType:     "raised",
					Payload:       payload,
					NextAttemptAt: createdAt,
					CreatedAt:     createdAt,
				})
				require.NoError(t, err)
				require.Positive(t, id)

				require.NoError(t, store.FailAlertWebhookAttempt(
					ctx, id, createdAt, 1, 1, "test failure",
				))
				return id
			}

			// Insert the newer event first, so it has the lower database ID.
			newerID := enqueueFailed("evt-newer-lower-id", historyTime.Add(time.Minute))
			olderID := enqueueFailed("evt-older-higher-id", historyTime)
			require.Greater(t, olderID, newerID)

			if retryAll {
				retried, err := retryAllFailed(t, store)
				require.NoError(t, err)
				assert.Equal(t, int64(1), retried)

				failed, err := store.ListFailedAlertWebhooks(ctx, 10, 0)
				require.NoError(t, err)
				require.Len(t, failed, 1)
				assert.Equal(t, olderID, failed[0].ID)
				return
			}

			retried, err := store.RetryFailedAlertWebhook(ctx, newerID)
			require.NoError(t, err)
			assert.Equal(t, int64(1), retried, "the newer event should be retryable")

			retried, err = store.RetryFailedAlertWebhook(ctx, olderID)
			require.NoError(t, err)
			assert.Zero(t, retried, "the older event should remain superseded")
		})
	}
}

func TestStore_AlertWebhook_ListFailed_Superseded(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})

	trip := storetest.StartAlertTrip(t, store)
	enqueueFailed := func(kind, eventType string, createdAt time.Time) int64 {
		t.Helper()
		eventID := uuid.NewString()
		payload := []byte(fmt.Sprintf(
			`{"event":%q,"id":%q,"kind":%q,"trip_id":%d,"gtfs_trip_id":%q}`,
			eventType, eventID, kind, trip.ID, trip.GtfsTripID,
		))
		id, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:       eventID,
			EventType:     eventType,
			Payload:       payload,
			NextAttemptAt: createdAt,
			CreatedAt:     createdAt,
		})
		require.NoError(t, err)
		require.NoError(t, store.FailAlertWebhookAttempt(ctx, id, createdAt, 4, 4, "answered 500"))
		return id
	}

	// Insert the newer post first so it has the smaller DB id, verifying
	// superseded follows (created_at, id) order just like RetryFailedAlertWebhook.
	secondRaised := enqueueFailed(alerting.AlertQuiet, "raised", historyTime.Add(2*time.Minute))
	cleared := enqueueFailed(alerting.AlertQuiet, "cleared", historyTime.Add(time.Minute))
	otherKind := enqueueFailed(alerting.AlertNotMoving, "raised", historyTime)

	failed, err := store.ListFailedAlertWebhooks(ctx, 10, 0)
	require.NoError(t, err)

	superseded := make(map[int64]bool, len(failed))
	for _, entry := range failed {
		superseded[entry.ID] = entry.Superseded
	}
	assert.Equal(t, map[int64]bool{
		secondRaised: false,
		cleared:      true,
		otherKind:    false,
	}, superseded)
}

func TestStore_AlertWebhook_RecordTest_WritesAuditRow(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	_, err := st.Pool().Exec(ctx, "DELETE FROM audit_log WHERE object_type = $1 AND object_id = $2", audit.AuditAlertWebhook, "test")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = st.Pool().Exec(ctx, "DELETE FROM audit_log WHERE object_type = $1 AND object_id = $2", audit.AuditAlertWebhook, "test")
	})

	require.NoError(t, st.RecordAlertWebhookTest(ctx, 204, ""))
	require.NoError(t, st.RecordAlertWebhookTest(ctx, 500, "Answered 500 Internal Server Error"))

	entries, err := st.ListAuditEntries(ctx, audit.AuditFilter{
		ObjectType: audit.AuditAlertWebhook,
		ObjectID:   "test",
		Limit:      10,
	})
	require.NoError(t, err)
	require.Len(t, entries, 2)

	assert.Equal(t, audit.AuditAlertWebhook, entries[0].ObjectType)
	assert.Equal(t, "test", entries[0].ObjectID)
	assert.Equal(t, audit.AuditTest, entries[0].Action)
	assert.JSONEq(t, `{"status":"500","error":"Answered 500 Internal Server Error"}`, string(entries[0].After))

	assert.Equal(t, audit.AuditAlertWebhook, entries[1].ObjectType)
	assert.Equal(t, "test", entries[1].ObjectID)
	assert.Equal(t, audit.AuditTest, entries[1].Action)
	assert.JSONEq(t, `{"status":"204"}`, string(entries[1].After))
}

func TestStore_AlertWebhookOutbox_ClaimLeaseSeparateFromRetrySchedule(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})

	base := time.Now().UTC().Truncate(time.Microsecond)
	readLease := func(id int64) (nextAttemptAt time.Time, claimedUntil *time.Time) {
		t.Helper()
		err := store.Pool().QueryRow(ctx,
			"SELECT next_attempt_at, claimed_until FROM alert_webhook_outbox WHERE id = $1",
			id,
		).Scan(&nextAttemptAt, &claimedUntil)
		require.NoError(t, err)
		return nextAttemptAt, claimedUntil
	}

	id, err := store.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:       uuid.NewString(),
		EventType:     "raised",
		Payload:       []byte(`{"event":"raised","kind":"quiet","trip_id":3001,"gtfs_trip_id":"T-LEASE-1"}`),
		NextAttemptAt: base,
		CreatedAt:     base,
	})
	require.NoError(t, err)

	// 1. Claiming sets claimed_until without moving next_attempt_at.
	claimed, err := store.ClaimPendingAlertWebhooks(ctx, base, 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	assert.Equal(t, id, claimed[0].ID)

	nextAt, claimedUntil := readLease(id)
	assert.True(t, nextAt.Equal(base), "claiming must not move next_attempt_at")
	require.NotNil(t, claimedUntil)
	assert.True(t, claimedUntil.Equal(base.Add(5*time.Minute)), "claimed_until must hold the 5m lease")

	// 2. Leased row is not claimable before expiry, and is claimable at/after expiry.
	notYet, err := store.ClaimPendingAlertWebhooks(ctx, base.Add(4*time.Minute), 10)
	require.NoError(t, err)
	assert.Empty(t, notYet, "leased row must not be claimable before claimed_until")

	reclaimed, err := store.ClaimPendingAlertWebhooks(ctx, base.Add(5*time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, reclaimed, 1)
	assert.Equal(t, id, reclaimed[0].ID)

	// 3. A lease-only row with attempts > 0 must NOT appear in ListScheduledAlertWebhookRetries.
	_, err = store.Pool().Exec(ctx, "UPDATE alert_webhook_outbox SET attempts = 1 WHERE id = $1", id)
	require.NoError(t, err)

	scheduled, err := store.ListScheduledAlertWebhookRetries(ctx, 10)
	require.NoError(t, err)
	assert.Empty(t, scheduled, "claim lease with attempts > 0 must not be listed as a scheduled retry")

	// 4. Releasing a claim clears claimed_until and makes the row claimable without listing it as scheduled.
	require.NoError(t, store.ReleaseClaimedAlertWebhooks(ctx, []int64{id}, base.Add(6*time.Minute)))
	nextAt, claimedUntil = readLease(id)
	assert.Nil(t, claimedUntil, "releasing a claim must clear claimed_until")
	assert.True(t, nextAt.Equal(base), "releasing a claim must leave next_attempt_at unchanged")

	scheduled, err = store.ListScheduledAlertWebhookRetries(ctx, 10)
	require.NoError(t, err)
	assert.Empty(t, scheduled)

	reclaimed, err = store.ClaimPendingAlertWebhooks(ctx, base.Add(time.Second), 10)
	require.NoError(t, err)
	require.Len(t, reclaimed, 1)
	assert.Equal(t, id, reclaimed[0].ID)

	// 5. Failing an attempt with a future Retry-After schedule clears claimed_until and still lists as scheduled.
	retryAt := time.Now().UTC().Add(10 * time.Minute).Truncate(time.Microsecond)
	require.NoError(t, store.FailAlertWebhookAttempt(ctx, id, retryAt, 2, 5, "answered 429"))

	nextAt, claimedUntil = readLease(id)
	assert.Nil(t, claimedUntil, "FailAlertWebhookAttempt must clear claimed_until")
	assert.True(t, nextAt.Equal(retryAt), "FailAlertWebhookAttempt must store the real retry schedule in next_attempt_at")

	scheduled, err = store.ListScheduledAlertWebhookRetries(ctx, 10)
	require.NoError(t, err)
	require.Len(t, scheduled, 1)
	assert.Equal(t, id, scheduled[0].ID)
	assert.True(t, scheduled[0].NextAttemptAt.Equal(retryAt))
}

func TestStore_AlertWebhook_ListAndCountRecent(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	_, err := st.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = st.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})

	base := time.Now().UTC().Truncate(time.Microsecond)
	trip := storetest.StartAlertTrip(t, st)
	alertID, err := st.RaiseAlert(ctx, alertingtest.Alert(alerting.AlertQuiet, base, trip, base.Add(4*time.Minute)))
	require.NoError(t, err)

	enqueue := func(alertHistID *int64, eventType, kind string, tripID int64, gtfsTripID string, createdAt time.Time) int64 {
		t.Helper()
		payload := fmt.Sprintf(`{"event":%q,"kind":%q,"trip_id":%d,"gtfs_trip_id":%q,"vehicle_id":"bus-1"}`,
			eventType, kind, tripID, gtfsTripID)
		id, err := st.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:        uuid.NewString(),
			AlertHistoryID: alertHistID,
			EventType:      eventType,
			Payload:        []byte(payload),
			NextAttemptAt:  createdAt.Add(time.Minute),
			CreatedAt:      createdAt,
		})
		require.NoError(t, err)
		return id
	}

	// 1. Oldest: failed raised row whose alert clears -> alert_over=true, superseded=true (later row same key).
	idFailedEnded := enqueue(&alertID, "raised", alerting.AlertQuiet, 3001, "T-REC-1", base)
	require.NoError(t, st.FailAlertWebhookAttempt(ctx, idFailedEnded, base.Add(time.Minute), 5, 5, "500 down"))
	require.NoError(t, st.ClearAlert(ctx, alertID, base.Add(2*time.Minute)))

	// 2. Row that failed once and then delivered -> keeps attempts & last_error.
	idDeliveredAfterFail := enqueue(nil, "cleared", alerting.AlertQuiet, 3001, "T-REC-1", base.Add(time.Minute))
	require.NoError(t, st.FailAlertWebhookAttempt(ctx, idDeliveredAfterFail, base.Add(2*time.Minute), 2, 5, "timeout once"))
	deliveredAt := base.Add(3 * time.Minute)
	require.NoError(t, st.MarkAlertWebhookDelivered(ctx, idDeliveredAfterFail, deliveredAt, 3))

	// 3. Pending row with future next_attempt_at.
	idPending := enqueue(nil, "raised", alerting.AlertOffRoute, 3002, "T-REC-2", base.Add(2*time.Minute))

	// 4. Newest: failed row (active, not alert_over, not superseded).
	idFailedActive := enqueue(nil, "raised", alerting.AlertNotMoving, 3003, "T-REC-3", base.Add(3*time.Minute))
	require.NoError(t, st.FailAlertWebhookAttempt(ctx, idFailedActive, base.Add(4*time.Minute), 5, 5, "502 bad gateway"))

	// Unfiltered: newest-first order across all statuses.
	total, err := st.CountRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{})
	require.NoError(t, err)
	assert.Equal(t, 4, total)

	all, err := st.ListRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{Limit: 10, Offset: 0})
	require.NoError(t, err)
	require.Len(t, all, 4)
	assert.Equal(t, []int64{idFailedActive, idPending, idDeliveredAfterFail, idFailedEnded},
		[]int64{all[0].ID, all[1].ID, all[2].ID, all[3].ID})

	// Check status, delivered_at, attempts & last_error on delivered-after-fail row.
	assert.Equal(t, "delivered", all[2].Status)
	assert.Equal(t, 3, all[2].Attempts)
	assert.Equal(t, "timeout once", all[2].LastError)
	require.NotNil(t, all[2].DeliveredAt)
	assert.True(t, all[2].DeliveredAt.Equal(deliveredAt))

	// Check AlertOver & Superseded match ListFailedAlertWebhooks semantics.
	assert.False(t, all[0].AlertOver)
	assert.False(t, all[0].Superseded)
	assert.True(t, all[3].AlertOver)
	assert.True(t, all[3].Superseded)

	failedOnly, err := st.ListFailedAlertWebhooks(ctx, 10, 0)
	require.NoError(t, err)
	require.Len(t, failedOnly, 2)
	assert.Equal(t, failedOnly[0].AlertOver, all[0].AlertOver)
	assert.Equal(t, failedOnly[0].Superseded, all[0].Superseded)
	assert.Equal(t, failedOnly[1].AlertOver, all[3].AlertOver)
	assert.Equal(t, failedOnly[1].Superseded, all[3].Superseded)

	// Status filter.
	failedCount, err := st.CountRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{Status: "failed"})
	require.NoError(t, err)
	assert.Equal(t, 2, failedCount)
	pendingList, err := st.ListRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{Status: "pending", Limit: 10})
	require.NoError(t, err)
	require.Len(t, pendingList, 1)
	assert.Equal(t, idPending, pendingList[0].ID)

	// Kind filter.
	offRouteList, err := st.ListRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{Kind: alerting.AlertOffRoute, Limit: 10})
	require.NoError(t, err)
	require.Len(t, offRouteList, 1)
	assert.Equal(t, idPending, offRouteList[0].ID)

	// Trip search by numeric trip_id and by gtfs_trip_id.
	byNum, err := st.ListRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{TripQuery: " 3001 ", Limit: 10})
	require.NoError(t, err)
	require.Len(t, byNum, 2)
	assert.Equal(t, []int64{idDeliveredAfterFail, idFailedEnded}, []int64{byNum[0].ID, byNum[1].ID})

	byGtfs, err := st.ListRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{TripQuery: "T-REC-2", Limit: 10})
	require.NoError(t, err)
	require.Len(t, byGtfs, 1)
	assert.Equal(t, idPending, byGtfs[0].ID)

	// Combined filters.
	combinedFilter := alerting.WebhookDeliveryFilter{Status: "delivered", Kind: alerting.AlertQuiet, TripQuery: "T-REC-1", Limit: 10}
	combinedCount, err := st.CountRecentAlertWebhooks(ctx, combinedFilter)
	require.NoError(t, err)
	assert.Equal(t, 1, combinedCount)
	combined, err := st.ListRecentAlertWebhooks(ctx, combinedFilter)
	require.NoError(t, err)
	require.Len(t, combined, 1)
	assert.Equal(t, idDeliveredAfterFail, combined[0].ID)

	// Non-matching query.
	noneCount, err := st.CountRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{TripQuery: "NO-SUCH-TRIP"})
	require.NoError(t, err)
	assert.Equal(t, 0, noneCount)
	none, err := st.ListRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{TripQuery: "NO-SUCH-TRIP", Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, none)

	// Pagination: count returns filtered total, not page size.
	page1, err := st.ListRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{Limit: 2, Offset: 0})
	require.NoError(t, err)
	require.Len(t, page1, 2)
	assert.Equal(t, []int64{idFailedActive, idPending}, []int64{page1[0].ID, page1[1].ID})

	page2, err := st.ListRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{Limit: 2, Offset: 2})
	require.NoError(t, err)
	require.Len(t, page2, 2)
	assert.Equal(t, []int64{idDeliveredAfterFail, idFailedEnded}, []int64{page2[0].ID, page2[1].ID})

	countAll, err := st.CountRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{Limit: 2, Offset: 0})
	require.NoError(t, err)
	assert.Equal(t, 4, countAll)
}

func TestStore_AlertWebhook_ListRecentOrderByCreatedAtThenID(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	_, err := st.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = st.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})

	base := time.Now().UTC().Truncate(time.Microsecond)
	enqueue := func(createdAt time.Time, eventID string) int64 {
		t.Helper()
		id, err := st.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:       eventID,
			EventType:     "raised",
			Payload:       []byte(`{"event":"raised","kind":"quiet","trip_id":4001,"gtfs_trip_id":"T-ORD"}`),
			NextAttemptAt: createdAt,
			CreatedAt:     createdAt,
		})
		require.NoError(t, err)
		return id
	}

	// Enqueue newer CreatedAt first, then older CreatedAt, then two rows with equal CreatedAt.
	newerID := enqueue(base.Add(2*time.Minute), "evt-ord-newer")
	olderID := enqueue(base, "evt-ord-older")
	tieLowID := enqueue(base.Add(time.Minute), "evt-ord-tie-1")
	tieHighID := enqueue(base.Add(time.Minute), "evt-ord-tie-2")
	assert.Less(t, newerID, olderID)
	assert.Less(t, tieLowID, tieHighID)

	got, err := st.ListRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, got, 4)
	assert.Equal(t, []int64{newerID, tieHighID, tieLowID, olderID},
		[]int64{got[0].ID, got[1].ID, got[2].ID, got[3].ID})
}

func TestStore_AlertWebhook_CountRecentCapped(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	_, err := st.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = st.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})

	base := time.Now().UTC().Truncate(time.Microsecond)
	for i := 0; i < alerting.WebhookDeliveryCountCap+1; i++ {
		_, err := st.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
			EventID:       uuid.NewString(),
			EventType:     "raised",
			Payload:       []byte(`{"event":"raised","kind":"quiet","trip_id":5001,"gtfs_trip_id":"T-CAP"}`),
			NextAttemptAt: base,
			CreatedAt:     base.Add(time.Duration(i) * time.Second),
		})
		require.NoError(t, err)
	}

	count, err := st.CountRecentAlertWebhooks(ctx, alerting.WebhookDeliveryFilter{})
	require.NoError(t, err)
	assert.Equal(t, alerting.WebhookDeliveryCountCap, count)
}

func TestStore_AlertWebhook_GetOutbox(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	_, err := st.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = st.Pool().Exec(ctx, "DELETE FROM alert_webhook_outbox")
	})

	_, err = st.GetAlertWebhookOutbox(ctx, 999999)
	require.ErrorIs(t, err, store.ErrWebhookOutboxNotFound)

	base := time.Now().UTC().Truncate(time.Microsecond)
	id1, err := st.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:       "evt-get-1",
		EventType:     "raised",
		Payload:       []byte(`{"event":"raised","kind":"quiet","trip_id":6001,"gtfs_trip_id":"T-GET"}`),
		NextAttemptAt: base,
		CreatedAt:     base,
	})
	require.NoError(t, err)
	require.NoError(t, st.FailAlertWebhookAttempt(ctx, id1, base.Add(time.Minute), 4, 1, "secret raw error"))

	id2, err := st.EnqueueAlertWebhook(ctx, alerting.WebhookOutboxEntry{
		EventID:       "evt-get-2",
		EventType:     "cleared",
		Payload:       []byte(`{"event":"cleared","kind":"quiet","trip_id":6001,"gtfs_trip_id":"T-GET"}`),
		NextAttemptAt: base.Add(2 * time.Minute),
		CreatedAt:     base.Add(2 * time.Minute),
	})
	require.NoError(t, err)

	got1, err := st.GetAlertWebhookOutbox(ctx, id1)
	require.NoError(t, err)
	assert.Equal(t, id1, got1.ID)
	assert.Equal(t, "evt-get-1", got1.EventID)
	assert.Equal(t, "raised", got1.EventType)
	assert.Equal(t, "failed", got1.Status)
	assert.Equal(t, 4, got1.Attempts)
	assert.True(t, got1.Superseded)
	assert.Empty(t, got1.LastError)

	got2, err := st.GetAlertWebhookOutbox(ctx, id2)
	require.NoError(t, err)
	assert.Equal(t, id2, got2.ID)
	assert.Equal(t, "evt-get-2", got2.EventID)
	assert.False(t, got2.Superseded)
}
