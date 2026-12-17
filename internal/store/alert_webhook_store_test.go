package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

	entry := alerting.WebhookOutboxEntry{
		EventID:        "evt-001",
		AlertHistoryID: &alertID,
		EventType:      "raised",
		Payload:        []byte(`{"event":"raised","id":"evt-001"}`),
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
	assert.Equal(t, "evt-001", claimed[0].EventID)
	assert.Equal(t, "pending", claimed[0].Status)
	assert.Equal(t, 0, claimed[0].Attempts)

	// Fail attempt and backoff
	retryAt := historyTime.Add(5 * time.Minute)
	err = store.FailAlertWebhookAttempt(ctx, outboxID, retryAt, 1, 3, "connection refused")
	require.NoError(t, err)

	// Should not be claimable before retryAt
	claimed, err = store.ClaimPendingAlertWebhooks(ctx, historyTime.Add(2*time.Minute), 10)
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
	err = store.MarkAlertWebhookDelivered(ctx, outboxID, deliveredAt)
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
	assert.True(t, openAlerts[0].HasOutbox, "must match outbox record even without alert_history_id and with nanoseconds in raised_at")
	assert.Equal(t, "Bus 1", openAlerts[0].VehicleLabel, "must restore vehicle label from vehicle table or outbox")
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

	// While raised is in flight (next_attempt_at in future), cleared must NOT be claimed
	claimedNext, err := store.ClaimPendingAlertWebhooks(ctx, historyTime, 1)
	require.NoError(t, err)
	assert.Empty(t, claimedNext, "cleared must not be claimed while raised is in flight")

	// On stop: release claimed raised row
	err = store.ReleaseClaimedAlertWebhooks(ctx, []int64{raisedID}, historyTime)
	require.NoError(t, err)

	// Now raised is claimable again: both raised and cleared can be claimed in order
	reclaimed, err := store.ClaimPendingAlertWebhooks(ctx, historyTime, 2)
	require.NoError(t, err)
	require.Len(t, reclaimed, 2)
	assert.Equal(t, raisedID, reclaimed[0].ID)
	assert.Equal(t, clearedID, reclaimed[1].ID)

	// Mark both delivered
	err = store.MarkAlertWebhookDelivered(ctx, raisedID, historyTime)
	require.NoError(t, err)
	err = store.MarkAlertWebhookDelivered(ctx, clearedID, historyTime)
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

	// While raised 1 is claimed (next_attempt_at in future), neither cleared 2 nor raised 3 can be claimed
	claimedWhileInFlight, err := store.ClaimPendingAlertWebhooks(ctx, historyTime, 10)
	require.NoError(t, err)
	assert.Empty(t, claimedWhileInFlight, "neither cleared 2 nor raised 3 can be claimed while raised 1 is claimed")

	// 4. Claim runs out on raised 1: all 3 are claimed in strict order: r1, c2, r3
	reclaimed, err := store.ClaimPendingAlertWebhooks(ctx, historyTime.Add(6*time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, reclaimed, 3)
	assert.Equal(t, r1ID, reclaimed[0].ID)
	assert.Equal(t, c2ID, reclaimed[1].ID)
	assert.Equal(t, r3ID, reclaimed[2].ID)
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
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, outbox1ID, eventTime))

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
	require.NoError(t, store.MarkAlertWebhookDelivered(ctx, outbox2ID, eventTime))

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
