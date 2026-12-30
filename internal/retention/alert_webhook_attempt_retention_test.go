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

type webhookAttemptPruneResult struct {
	deleted int64
	err     error
}

type fakeWebhookAttemptPruneStore struct {
	mu      sync.Mutex
	results []webhookAttemptPruneResult
	cutoffs []time.Time
}

func (f *fakeWebhookAttemptPruneStore) PruneAlertWebhookAttempts(ctx context.Context, cutoff time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	index := len(f.cutoffs)
	f.cutoffs = append(f.cutoffs, cutoff)

	var result webhookAttemptPruneResult
	if index < len(f.results) {
		result = f.results[index]
	}
	if result.err == nil {
		result.err = ctx.Err()
	}
	if result.err != nil {
		return 0, fmt.Errorf("prune alert webhook attempts: %w", result.err)
	}
	return result.deleted, nil
}

func (f *fakeWebhookAttemptPruneStore) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.cutoffs)
}

func (f *fakeWebhookAttemptPruneStore) lastCutoff() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cutoffs) == 0 {
		return time.Time{}
	}
	return f.cutoffs[len(f.cutoffs)-1]
}

func TestAlertWebhookAttemptPruner_PrunesOnTick(t *testing.T) {
	fake := &fakeWebhookAttemptPruneStore{results: []webhookAttemptPruneResult{{deleted: 5}}}
	pruner, err := newAlertWebhookAttemptPruner(fake, 48*time.Hour, 5*time.Millisecond)
	require.NoError(t, err)
	t.Cleanup(pruner.Stop)

	before := time.Now()
	assert.Eventually(t, func() bool {
		return fake.callCount() > 0
	}, time.Second, 5*time.Millisecond, "pruner should run on tick")

	cutoff := fake.lastCutoff()
	expectedCutoff := before.Add(-48 * time.Hour)
	assert.WithinDuration(t, expectedCutoff, cutoff, time.Second)
}

func TestAlertWebhookAttemptPruner_Stop_Idempotent(t *testing.T) {
	pruner, err := newAlertWebhookAttemptPruner(&fakeWebhookAttemptPruneStore{}, time.Hour, time.Minute)
	require.NoError(t, err)

	assert.NotPanics(t, func() {
		pruner.Stop()
		pruner.Stop()
	}, "Stop is guarded by sync.Once and must tolerate repeat calls")
}

func TestNewAlertWebhookAttemptPruner_RefusesInvalidConfig(t *testing.T) {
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
			fake := &fakeWebhookAttemptPruneStore{}
			pruner, err := newAlertWebhookAttemptPruner(fake, tt.retention, tt.interval)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Nil(t, pruner)
		})
	}
}

func TestStartAlertWebhookAttemptRetention(t *testing.T) {
	for _, tc := range []struct {
		name     string
		attempts string
		webhook  string
		location string
		wantRun  bool
	}{
		{"all unset", "", "", "", false},
		{"explicit zero", "0", "", "", false},
		{"does not inherit location or webhook retention", "", "72h", "168h", false},
		{"positive duration enables independently", "48h", "", "", true},
		{"unparseable disables", "not-a-duration", "72h", "168h", false},
		{"negative disables", "-24h", "72h", "168h", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALERT_WEBHOOK_ATTEMPT_RETENTION_PERIOD", tc.attempts)
			t.Setenv("ALERT_WEBHOOK_RETENTION_PERIOD", tc.webhook)
			t.Setenv("LOCATION_RETENTION_PERIOD", tc.location)

			fake := &fakeWebhookAttemptPruneStore{}
			pruner := StartAlertWebhookAttemptRetention(fake)
			if tc.wantRun {
				require.NotNil(t, pruner)
				pruner.Stop()
			} else {
				assert.Nil(t, pruner)
			}
		})
	}
}

func TestAlertWebhookAttemptPruner_Stats(t *testing.T) {
	t.Run("nil pruner", func(t *testing.T) {
		var p *AlertWebhookAttemptPruner
		assert.Equal(t, PrunerStats{}, p.Stats())
	})

	t.Run("success", func(t *testing.T) {
		fake := &fakeWebhookAttemptPruneStore{results: []webhookAttemptPruneResult{{deleted: 4}}}
		pruner, err := newAlertWebhookAttemptPruner(fake, time.Hour, time.Hour)
		require.NoError(t, err)
		t.Cleanup(pruner.Stop)

		pruner.prune(pruner.ctx)

		stats := pruner.Stats()
		assert.Equal(t, uint64(1), stats.RunsSuccess)
		assert.Equal(t, uint64(0), stats.RunsError)
		assert.Equal(t, uint64(4), stats.PrunedRows)
	})

	t.Run("error", func(t *testing.T) {
		fake := &fakeWebhookAttemptPruneStore{results: []webhookAttemptPruneResult{{err: errors.New("connection refused")}}}
		pruner, err := newAlertWebhookAttemptPruner(fake, time.Hour, time.Hour)
		require.NoError(t, err)
		t.Cleanup(pruner.Stop)

		pruner.prune(pruner.ctx)

		stats := pruner.Stats()
		assert.Equal(t, uint64(0), stats.RunsSuccess)
		assert.Equal(t, uint64(1), stats.RunsError)
		assert.Equal(t, uint64(0), stats.PrunedRows)
	})
}

func TestRegistry_IncludesAlertWebhookAttemptStats(t *testing.T) {
	fake := &fakeWebhookAttemptPruneStore{results: []webhookAttemptPruneResult{{deleted: 6}}}
	pruner, err := newAlertWebhookAttemptPruner(fake, time.Hour, time.Hour)
	require.NoError(t, err)
	t.Cleanup(pruner.Stop)

	pruner.prune(pruner.ctx)

	reg := NewRegistry(nil, nil, nil, nil, pruner)
	stats := reg.RetentionStats()
	assert.Equal(t, PrunerStats{RunsSuccess: 1, RunsError: 0, PrunedRows: 6}, stats.AlertWebhookAttempt)

	var nilReg *Registry
	assert.Equal(t, RetentionStats{}, nilReg.RetentionStats())
}
