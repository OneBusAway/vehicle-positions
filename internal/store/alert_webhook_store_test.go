package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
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

	// Prune delivered
	pruned, err := store.PruneDeliveredAlertWebhooks(ctx, deliveredAt.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, int64(1), pruned)
}
