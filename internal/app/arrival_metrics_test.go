package app

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type arrivalMetricsStore struct {
	metricsTestStore
	learner *arrivals.Learner
}

func (s *arrivalMetricsStore) ArrivalReloadStats() *arrivals.ReloadStats {
	return s.learner.ReloadStats()
}

type arrivalReloadFixture struct {
	askedStore
	passes  atomic.Int32
	retried chan struct{}
}

func (s *arrivalReloadFixture) SegmentTimes(context.Context, time.Time) ([]arrivals.SegmentTime, error) {
	if s.passes.Add(1) == 1 {
		return []arrivals.SegmentTime{{FromStopID: "ST1", ToStopID: "ST2", Runs: 1, Took: time.Minute, Scheduled: time.Minute}}, nil
	}
	close(s.retried)
	return nil, errors.New("fixture database temporarily unavailable")
}

func TestMetrics_ArrivalReloadHealth(t *testing.T) {
	source := &arrivalReloadFixture{retried: make(chan struct{})}
	learner := arrivals.StartLearner(source, func() *rider.Index { return nil }, 60, time.Hour)
	t.Cleanup(learner.Stop)
	select {
	case <-source.retried:
	case <-time.After(5 * time.Second):
		t.Fatal("arrival learner did not retry the read")
	}
	learner.Stop()

	buildMux := func(store *arrivalMetricsStore) parsedMetrics {
		mux := newMux(store, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false,
			apitest.TestMetricsToken, nil, nil, nil, quietAlerts(), nil, feedhealth.NewFeedHealth(time.Now), nil)
		return scrape(t, mux)
	}

	m := buildMux(&arrivalMetricsStore{learner: learner})
	assert.Equal(t, "1", m.value(t, `vehicle_positions_arrival_table_reloads_total{outcome="success"}`))
	assert.Equal(t, "1", m.value(t, `vehicle_positions_arrival_table_reloads_total{outcome="error"}`))
	assert.Equal(t, "1", m.value(t, "vehicle_positions_arrival_table_rows"))
	timestamp, err := strconv.ParseInt(m.value(t, "vehicle_positions_arrival_table_last_success_timestamp_seconds"), 10, 64)
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), time.Unix(timestamp, 0), 5*time.Second)

	disabled := buildMux(&arrivalMetricsStore{})
	assert.NotContains(t, disabled.body, "vehicle_positions_arrival_table_")
}
