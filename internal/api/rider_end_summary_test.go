package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestEndRide_ReportsTheFinalAcceptedBatch(t *testing.T) {
	env := newRiderTestEnv(t)
	_, token := env.Register(t)
	ride := env.startRide(t, token, map[string]any{"trip_id": "T1"})
	points := env.WalkPoints(0, 5)
	now := env.Now

	// Pause the position handler after it takes the ride's lock and before
	// it applies the batch. The end request then reaches the same lock.
	pause := make(chan struct{}, 1)
	pause <- struct{}{}
	positionLocked := make(chan struct{})
	resume := make(chan struct{})
	env.svc.SetClock(func() time.Time {
		select {
		case <-pause:
			close(positionLocked)
			select {
			case <-resume:
			case <-t.Context().Done():
			}
		default:
		}
		return now
	})

	path := "/api/v1/rider/rides/" + ride.RideID
	positions := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		positions <- env.Do(t, http.MethodPost, path+"/positions", token, map[string]any{"positions": points})
	}()
	select {
	case <-positionLocked:
	case <-time.After(5 * time.Second):
		t.Fatal("position request did not reach the ride lock")
	}

	ended := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		ended <- env.Do(t, http.MethodPost, path+"/end", token, map[string]any{"reason": "arrived"})
	}()
	require.Eventually(t, func() bool {
		env.svc.positionMu.Lock()
		defer env.svc.positionMu.Unlock()
		lock := env.svc.positionLocks[ride.RideID]
		return lock != nil && lock.refs == 2
	}, 5*time.Second, 5*time.Millisecond, "end request is waiting behind the position batch")
	close(resume)

	select {
	case w := <-positions:
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	case <-time.After(5 * time.Second):
		t.Fatal("position request did not complete")
	}

	select {
	case w := <-ended:
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var result endRideResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
		saved := env.Store.Rides[ride.RideID]
		require.Equal(t, 5, saved.PointsTotal)
		require.Equal(t, saved.PointsTotal, result.Summary.Points)
		require.Equal(t, saved.PointsMatched, result.Summary.Matched)
	case <-time.After(5 * time.Second):
		t.Fatal("end request did not complete")
	}
}
