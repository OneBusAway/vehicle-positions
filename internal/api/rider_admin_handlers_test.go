package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRiderAdminStatus_Disabled(t *testing.T) {
	w := httptest.NewRecorder()
	HandleRiderAdminStatus(RiderOff{}).ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/admin/rider/status", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"enabled":false}`, w.Body.String())
}

func TestRiderAdminStatus_Enabled(t *testing.T) {
	env := newRiderTestEnv(t)
	riderID, tok := env.Register(t)
	env.Store.Riders[riderID].Tier = "trusted"
	ride := env.startRide(t, tok, map[string]any{"trip_id": "T1"})
	env.upload(t, tok, ride.RideID, env.WalkPoints(0, 3))
	env.Trusted.FeedHealth = []rider.FeedHealth{{URL: "http://feed", LastSuccess: time.Now(), Entities: 3}}

	w := httptest.NewRecorder()
	HandleRiderAdminStatus(env.svc).ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/admin/rider/status", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var st RiderStatusResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&st))
	assert.True(t, st.Enabled)
	require.NotNil(t, st.GTFS)
	assert.Equal(t, 4, st.GTFS.Trips)
	assert.Equal(t, "America/Los_Angeles", st.GTFS.Timezone)
	require.Len(t, st.TrustedFeeds, 1)
	assert.Equal(t, 3, st.TrustedFeeds[0].Entities)
	assert.NotEmpty(t, st.TrustedFeeds[0].LastSuccess)
	require.NotNil(t, st.Riders)
	assert.Equal(t, 1, st.Riders.Total)
	assert.Equal(t, 1, st.Riders.Trusted)
	require.NotNil(t, st.Rides)
	assert.Equal(t, 1, st.Rides.Active)
	assert.Equal(t, 1, st.Rides.Publishable, "trusted rider, verified, fresh, not covered")
}

func TestRiderAdminRides(t *testing.T) {
	env := newRiderTestEnv(t)
	_, tok := env.Register(t)
	for i := 0; i < 3; i++ {
		r := env.startRide(t, tok, map[string]any{"trip_id": "T1"})
		if i < 2 {
			env.Do(t, "POST", "/api/v1/rider/rides/"+r.RideID+"/end", tok, map[string]any{"reason": "arrived"})
		}
	}
	h := HandleRiderAdminRides(env.Store)
	get := func(q string) adminRidesResponse {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/admin/rider/rides"+q, nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp adminRidesResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
		return resp
	}
	active := get("")
	assert.Equal(t, 1, active.Count)
	assert.Equal(t, "active", active.Rides[0].Status)
	assert.Nil(t, active.Rides[0].EndedAt)
	ended := get("?status=ended&limit=1")
	assert.Equal(t, 1, ended.Count)
	assert.True(t, ended.HasMore)
	assert.NotNil(t, ended.Rides[0].EndedAt)
	assert.Equal(t, "arrived", ended.Rides[0].EndReason)
	page2 := get("?status=ended&limit=1&offset=1")
	assert.False(t, page2.HasMore)

	for _, q := range []string{"?status=weird", "?limit=0", "?limit=201", "?offset=-1"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/admin/rider/rides"+q, nil))
		assert.Equal(t, http.StatusBadRequest, w.Code, q)
	}
}

// The admin ride list and the Rider mode page filter by the same two statuses,
// the only ones a stored ride has; anything else, a different case included,
// is refused.
func TestIsRiderRideStatus(t *testing.T) {
	for status, want := range map[string]bool{"active": true, "ended": true, "": false, "Active": false, "cancelled": false} {
		assert.Equal(t, want, IsRiderRideStatus(status), "%q", status)
	}
}
