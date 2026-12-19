package alerting_test

import (
	"context"
	"testing"

	alerting "github.com/OneBusAway/vehicle-positions/internal/alerting"
	alertingtest "github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A post the outbox could not accept is retried from memory, and the pending gauge
// counts it even though the outbox holds nothing. This pins the wider value the metric
// help text describes, so the two cannot drift apart again silently.
func TestAlertWebhook_PendingCountsPostsHeldInMemory(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, 200)
	release := receiver.HoldPosts()
	t.Cleanup(func() { close(release) })
	source := &alertingtest.ScriptedAlerts{}
	store := &fakeWebhookStore{failEnqueue: true}
	h := alerting.NewAlertWebhookWithStore(alertingtest.ConfigFor(t, receiver), source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	source.Set(nil, alertOn("bus-1", 1))
	h.Check(alertingtest.AlertT0)

	stats := h.Stats(context.Background())
	store.mu.Lock()
	outboxRows := len(store.enqueued)
	store.mu.Unlock()

	assert.Equal(t, 0, outboxRows, "the outbox refused the post")
	assert.Equal(t, 1, stats.Pending, "the pending value includes the post held in memory")
	require.Equal(t, 1, stats.Pending-outboxRows, "the difference is the post held in memory")
}
