package api

import (
	"context"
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

func TestPositions_RecoveryReturnsAcceptedResponseWhenFinishRideFails(t *testing.T) {
	env := newRiderTestEnv(t)
	riderID, token := env.Register(t)
	ride := env.startRide(t, token, map[string]any{"trip_id": "T1"})

	// This batch ends the ride through off-route rejection.
	batch := env.WalkPoints(0, 6)
	for i := range batch {
		batch[i]["longitude"] = -122.3200
	}

	// Fail the original point write and its automatic recovery attempt.
	env.Store.RecordRidePointsErr = assert.AnError
	env.Store.RecordRidePointsErrCount = 2

	// The next ride-finalization attempt must fail independently.
	env.Store.FinishRideErr = assert.AnError

	_, code := env.upload(t, token, ride.RideID, batch)
	require.Equal(t, http.StatusInternalServerError, code)

	assert.Empty(t, env.Store.Points[ride.RideID])

	// Exact retry: point persistence succeeds, but FinishRide fails.
	response, code := env.upload(t, token, ride.RideID, batch)

	require.Equal(t, http.StatusOK, code,
		"durable point persistence must not be reported as a failed batch")

	assert.Equal(t, "rejected", response.State)
	assert.Equal(t, "off_route", response.EndReason)
	assert.Equal(t, 5, response.Accepted)
	assert.Equal(t, 1, response.Ignored)
	assert.True(t, response.Ended)

	// The points were persisted exactly once.
	assert.Len(t, env.Store.Points[ride.RideID], 5)
	assert.Equal(t, 5, env.Store.Rides[ride.RideID].PointsTotal)

	// Finalization failed, so the ended session remains for the reaper.
	assert.Equal(t, "active", env.Store.Rides[ride.RideID].Status)

	snap, ok := env.svc.agg.Snapshot(ride.RideID)
	require.True(t, ok)
	assert.True(t, snap.Ended)

	// The next reap successfully files the ride.
	env.svc.ReapRides(context.Background(), env.Now)

	assert.Equal(t, "ended", env.Store.Rides[ride.RideID].Status)
	assert.Equal(t, "off_route", env.Store.Rides[ride.RideID].EndReason)
	assert.Equal(t, -1, env.Store.Riders[riderID].Score)
	assert.Equal(t, 1, env.Store.Riders[riderID].RidesTotal)

	_, ok = env.svc.agg.Snapshot(ride.RideID)
	assert.False(t, ok, "successfully filed session should be removed")
}

func TestPositions_RecoveryAnswersStoredBatchWhenFilingFails(t *testing.T) {
	env := newRiderTestEnv(t)
	riderID, token := env.Register(t)
	ride := env.startRide(t, token, map[string]any{"trip_id": "T1"})

	// This batch ends the ride through off-route rejection.
	batch := env.WalkPoints(0, 6)
	for i := range batch {
		batch[i]["longitude"] = -122.3200
	}

	// The original point write fails; the recovery's flush succeeds.
	env.Store.RecordRidePointsErr = assert.AnError
	env.Store.RecordRidePointsErrCount = 1

	// Filing the ride fails independently, once.
	env.Store.FinishRideErr = assert.AnError

	resp, code := env.upload(t, token, ride.RideID, batch)
	require.Equal(t, http.StatusOK, code, "the flush stored the batch, so the rider is told it was stored")
	assert.True(t, resp.Ended, "the client sees the ride is over")
	assert.Equal(t, "off_route", resp.EndReason, "and why it ended")

	// The points were stored by the recovery's flush...
	assert.Len(t, env.Store.Points[ride.RideID], 5)
	assert.Equal(t, 5, env.Store.Rides[ride.RideID].PointsTotal)
	assert.Empty(t, env.Store.Pending, "the retained batch is gone from memory and the store")

	// ...but filing failed, so the ride row is untouched and the ended
	// session waits for the reaper.
	assert.Equal(t, "active", env.Store.Rides[ride.RideID].Status)
	snap, ok := env.svc.agg.Snapshot(ride.RideID)
	require.True(t, ok)
	assert.True(t, snap.Ended)

	// The next reap files the ride.
	env.svc.ReapRides(context.Background(), env.Now)
	assert.Equal(t, "ended", env.Store.Rides[ride.RideID].Status)
	assert.Equal(t, "off_route", env.Store.Rides[ride.RideID].EndReason)
	assert.Equal(t, -1, env.Store.Riders[riderID].Score)
}

func TestPositions_RetainedBatchIsPersistedUntilFlushed(t *testing.T) {
	env := newRiderTestEnv(t)
	_, token := env.Register(t)
	ride := env.startRide(t, token, map[string]any{"trip_id": "T1"})
	batch := env.WalkPoints(0, 5)

	// The point write fails: the batch is retained, in memory and in the store.
	env.Store.FailNext = assert.AnError
	_, code := env.upload(t, token, ride.RideID, batch)
	require.Equal(t, http.StatusInternalServerError, code)

	stored, ok := env.Store.Pending[ride.RideID]
	require.True(t, ok, "the retention wrote a durable copy")
	assert.Equal(t, ride.RideID, stored.RideID)
	assert.NotEmpty(t, stored.Records)
	assert.NotEmpty(t, stored.Progress)

	// The exact retry flushes it: both copies are gone and the points landed.
	resp, code := env.upload(t, token, ride.RideID, batch)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, 5, resp.Accepted)
	assert.Len(t, env.Store.Points[ride.RideID], 5)
	assert.Empty(t, env.Store.Pending, "the flush clears the durable copy too")
}

func TestPositions_FailedPendingDeleteKeepsBatchBlocking(t *testing.T) {
	env := newRiderTestEnv(t)
	_, token := env.Register(t)
	ride := env.startRide(t, token, map[string]any{"trip_id": "T1"})
	batch := env.WalkPoints(0, 5)

	// The point write fails: the batch is retained.
	env.Store.FailNext = assert.AnError
	_, code := env.upload(t, token, ride.RideID, batch)
	require.Equal(t, http.StatusInternalServerError, code)
	require.Contains(t, env.Store.Pending, ride.RideID)

	// The flush stores the points, but deleting the durable copy keeps failing.
	env.Store.ClearPendingErr = assert.AnError
	_, code = env.upload(t, token, ride.RideID, batch)
	require.Equal(t, http.StatusInternalServerError, code, "an undeletable durable copy fails the flush")
	assert.Len(t, env.Store.Points[ride.RideID], 5, "the points themselves are stored")
	assert.Contains(t, env.Store.Pending, ride.RideID, "the batch stays pending while its row exists")

	// A newer batch must not advance the ride past the incomplete cleanup.
	newer := env.WalkPoints(50, 5)
	_, code = env.upload(t, token, ride.RideID, newer)
	require.Equal(t, http.StatusInternalServerError, code)
	assert.Len(t, env.Store.Points[ride.RideID], 5, "the newer batch is blocked behind the pending one")

	// Once the delete succeeds, the same-batch retry answers normally.
	env.Store.ClearPendingErr = nil
	resp, code := env.upload(t, token, ride.RideID, batch)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, 5, resp.Accepted)
	assert.NotContains(t, env.Store.Pending, ride.RideID)
}
