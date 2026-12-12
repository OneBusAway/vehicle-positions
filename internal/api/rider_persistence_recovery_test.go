package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPositions_PersistenceFailureExactRetry(t *testing.T) {
	env := newRiderTestEnv(t)
	_, token := env.Register(t)
	ride := env.startRide(t, token, map[string]any{"trip_id": "T1"})
	batch := env.WalkPoints(0, 5)

	env.Store.FailNext = assert.AnError
	_, code := env.upload(t, token, ride.RideID, batch)
	require.Equal(t, http.StatusInternalServerError, code)
	assert.Empty(t, env.Store.Points[ride.RideID])

	snap, ok := env.svc.agg.Snapshot(ride.RideID)
	require.True(t, ok)
	assert.Equal(t, 5, snap.Summary.Counts.Total)

	response, code := env.upload(t, token, ride.RideID, batch)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, 5, response.Accepted)
	assert.Len(t, env.Store.Points[ride.RideID], 5)
	assert.Equal(t, 5, env.Store.Rides[ride.RideID].PointsTotal)

	snap, ok = env.svc.agg.Snapshot(ride.RideID)
	require.True(t, ok)
	assert.Equal(t, 5, snap.Summary.Counts.Total, "an exact retry must not apply points twice")
}

func TestPositions_PersistenceFailureBlocksNewerBatchUntilRecovered(t *testing.T) {
	env := newRiderTestEnv(t)
	_, token := env.Register(t)
	ride := env.startRide(t, token, map[string]any{"trip_id": "T1"})
	first := env.WalkPoints(0, 5)

	env.Store.FailNext = assert.AnError
	_, code := env.upload(t, token, ride.RideID, first)
	require.Equal(t, http.StatusInternalServerError, code)

	second := env.WalkPoints(50, 5)
	env.Store.FailNext = assert.AnError
	_, code = env.upload(t, token, ride.RideID, second)
	require.Equal(t, http.StatusInternalServerError, code)

	snap, ok := env.svc.agg.Snapshot(ride.RideID)
	require.True(t, ok)
	assert.Equal(t, 5, snap.Summary.Counts.Total, "the newer batch must not overtake the pending batch")
	assert.Empty(t, env.Store.Points[ride.RideID])

	response, code := env.upload(t, token, ride.RideID, second)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, 5, response.Accepted)
	assert.Len(t, env.Store.Points[ride.RideID], 10)
	assert.Equal(t, 10, env.Store.Rides[ride.RideID].PointsTotal)

	snap, ok = env.svc.agg.Snapshot(ride.RideID)
	require.True(t, ok)
	assert.Equal(t, 10, snap.Summary.Counts.Total)
}

func TestEndRide_FlushesPendingPositionBatch(t *testing.T) {
	env := newRiderTestEnv(t)
	_, token := env.Register(t)
	ride := env.startRide(t, token, map[string]any{"trip_id": "T1"})
	batch := env.WalkPoints(0, 5)

	env.Store.FailNext = assert.AnError
	_, code := env.upload(t, token, ride.RideID, batch)
	require.Equal(t, http.StatusInternalServerError, code)

	w := env.Do(
		t,
		"POST",
		"/api/v1/rider/rides/"+ride.RideID+"/end",
		token,
		map[string]any{"reason": "arrived"},
	)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	assert.Len(t, env.Store.Points[ride.RideID], 5)
	assert.Equal(t, "ended", env.Store.Rides[ride.RideID].Status)
	assert.Equal(t, 5, env.Store.Rides[ride.RideID].PointsTotal)
}
