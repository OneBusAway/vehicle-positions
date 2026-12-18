package retention

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type webhookPruneResult struct {
	deleted int64
	err     error
}

type fakeWebhookPruneStore struct {
	mu      sync.Mutex
	results []webhookPruneResult
	cutoffs []time.Time
}

func (f *fakeWebhookPruneStore) PruneDeliveredAlertWebhooks(ctx context.Context, cutoff time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	index := len(f.cutoffs)
	f.cutoffs = append(f.cutoffs, cutoff)

	var result webhookPruneResult
	if index < len(f.results) {
		result = f.results[index]
	}
	if result.err == nil {
		result.err = ctx.Err()
	}
	if result.err != nil {
		return 0, fmt.Errorf("prune alert webhook outbox: %w", result.err)
	}
	return result.deleted, nil
}

func (f *fakeWebhookPruneStore) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.cutoffs)
}

func (f *fakeWebhookPruneStore) lastCutoff() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cutoffs) == 0 {
		return time.Time{}
	}
	return f.cutoffs[len(f.cutoffs)-1]
}

func TestAlertWebhookPruner_PrunesOnTick(t *testing.T) {
	fake := &fakeWebhookPruneStore{results: []webhookPruneResult{{deleted: 3}}}
	pruner, err := newAlertWebhookPruner(fake, 7*24*time.Hour, 5*time.Millisecond)
	require.NoError(t, err)
	t.Cleanup(pruner.Stop)

	before := time.Now()
	assert.Eventually(t, func() bool {
		return fake.callCount() > 0
	}, time.Second, 5*time.Millisecond, "pruner should run on tick")

	cutoff := fake.lastCutoff()
	expectedCutoff := before.Add(-7 * 24 * time.Hour)
	assert.WithinDuration(t, expectedCutoff, cutoff, time.Second)
}

func TestAlertWebhookPruner_Stop_Idempotent(t *testing.T) {
	pruner, err := newAlertWebhookPruner(&fakeWebhookPruneStore{}, time.Hour, time.Minute)
	require.NoError(t, err)

	assert.NotPanics(t, func() {
		pruner.Stop()
		pruner.Stop()
	}, "Stop is guarded by sync.Once and must tolerate repeat calls")
}

func TestNewAlertWebhookPruner_RefusesInvalidConfig(t *testing.T) {
	tests := []struct {
		name      string
		retention time.Duration
		interval  time.Duration
		wantErr   string
	}{
		{name: "zero retention", retention: 0, interval: time.Minute, wantErr: "retention period must be positive"},
		{name: "negative retention", retention: -time.Hour, interval: time.Minute, wantErr: "retention period must be positive"},
		{name: "zero interval", retention: time.Hour, interval: 0, wantErr: "prune interval must be positive"},
		{name: "negative interval", retention: time.Hour, interval: -time.Second, wantErr: "prune interval must be positive"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeWebhookPruneStore{}
			pruner, err := newAlertWebhookPruner(fake, tt.retention, tt.interval)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Nil(t, pruner)
		})
	}
}

func TestStartAlertWebhookRetention(t *testing.T) {
	for _, tc := range []struct {
		name     string
		webhook  string
		location string
		wantRun  bool
	}{
		{"both unset", "", "", false},
		{"webhook set", "72h", "", true},
		{"fallback to location retention", "", "168h", true},
		{"explicit zero webhook disables even if location set", "0", "168h", false},
		{"unparseable webhook disables", "not-a-duration", "", false},
		{"negative webhook disables", "-24h", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALERT_WEBHOOK_RETENTION_PERIOD", tc.webhook)
			t.Setenv("LOCATION_RETENTION_PERIOD", tc.location)

			fake := &fakeWebhookPruneStore{}
			pruner := StartAlertWebhookRetention(fake)
			if tc.wantRun {
				require.NotNil(t, pruner)
				pruner.Stop()
			} else {
				assert.Nil(t, pruner)
			}
		})
	}
}

func TestAlertWebhookPruner_Stats(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		fake := &fakeWebhookPruneStore{results: []webhookPruneResult{{deleted: 3}}}
		pruner, err := newAlertWebhookPruner(fake, time.Hour, time.Hour)
		require.NoError(t, err)
		t.Cleanup(pruner.Stop)

		pruner.prune(pruner.ctx)

		stats := pruner.Stats()
		assert.Equal(t, uint64(1), stats.RunsSuccess)
		assert.Equal(t, uint64(0), stats.RunsError)
		assert.Equal(t, uint64(3), stats.PrunedRows)
	})

	t.Run("error", func(t *testing.T) {
		fake := &fakeWebhookPruneStore{results: []webhookPruneResult{{err: errors.New("connection refused")}}}
		pruner, err := newAlertWebhookPruner(fake, time.Hour, time.Hour)
		require.NoError(t, err)
		t.Cleanup(pruner.Stop)

		pruner.prune(pruner.ctx)

		stats := pruner.Stats()
		assert.Equal(t, uint64(0), stats.RunsSuccess)
		assert.Equal(t, uint64(1), stats.RunsError)
		assert.Equal(t, uint64(0), stats.PrunedRows)
	})
}
