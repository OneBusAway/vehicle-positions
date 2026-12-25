package admintest

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/stretchr/testify/require"
)

// ServerRiderEnv is a rider service for the server's own tests, built as main
// builds one, over an apitest.RiderEnv: its schedule, fake store and trusted
// feed, its clock, and the rider routes on its mux. Unlike riderTestEnv it
// keeps the service's own rate limits, which none of these tests comes near.
type ServerRiderEnv struct {
	*apitest.RiderEnv
	Svc *api.RiderService
}

func NewServerRiderEnv(t *testing.T, ix *rider.Index) *ServerRiderEnv {
	t.Helper()
	env := &ServerRiderEnv{RiderEnv: apitest.NewRiderEnv(ix)}
	agg := rider.NewAggregator(rider.DefaultThresholds(), ix.Timezone())
	env.Svc = api.NewRiderService(env.Store, agg, func() *rider.Index { return ix }, env.Trusted, authtest.TestSecret, time.Hour, false)
	env.Svc.SetClock(func() time.Time { return env.Now })
	t.Cleanup(env.Svc.Stop)
	rev := authtest.NewFakeRevocations()
	api.RegisterRiderRoutes(env.Mux, env.Svc, rev, rev)
	return env
}

// startedRide is the part of POST /api/v1/rider/rides's answer the server's
// tests read.
type startedRide struct {
	RideID string `json:"ride_id"`
}

func (e *ServerRiderEnv) StartRide(t *testing.T, token string, body map[string]any) startedRide {
	t.Helper()
	w := e.Do(t, "POST", "/api/v1/rider/rides", token, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var resp startedRide
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	return resp
}

// upload sends pts for rideID, and is the answer's state and status code.
func (e *ServerRiderEnv) Upload(t *testing.T, token, rideID string, pts []map[string]any) (state string, code int) {
	t.Helper()
	w := e.Do(t, "POST", "/api/v1/rider/rides/"+rideID+"/positions", token, map[string]any{"positions": pts})
	var resp struct {
		State string `json:"state"`
	}
	if w.Code == http.StatusOK {
		require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	}
	return resp.State, w.Code
}
