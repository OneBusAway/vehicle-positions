package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
)

// tripsOnBus1 is a store whose driver starts and ends every trip on bus-1.
type tripsOnBus1 struct{ admintest.NoopStore }

func (*tripsOnBus1) StartTrip(_ context.Context, userID int64, vehicleID, routeID, gtfsTripID string) (*store.TripResponse, error) {
	return &store.TripResponse{ID: 2, UserID: userID, VehicleID: vehicleID, RouteID: routeID, GtfsTripID: gtfsTripID, Status: "active"}, nil
}

func (*tripsOnBus1) EndTrip(_ context.Context, _, _ int64, _ *time.Time) (string, error) {
	return "bus-1", nil
}

// TestTripRoutes_NewTripStartsAtItsFirstStop drives the next run of a loop
// through the real mux: the start route must mark the vehicle on the same
// tracker the location route places its reports with.
func TestTripRoutes_NewTripStartsAtItsFirstStop(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t3 := ridertest.MustTrip(t, ix, "T3")
	tracker := trackingtest.NewPlacingTracker(t, ix)
	limiter := auth.NewVehicleRateLimiter()
	t.Cleanup(limiter.Stop)
	mux := newMux(&tripsOnBus1{}, tracker, limiter, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	token, err := authtest.GenerateJWT(&model.User{ID: 42, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	post := func(path string, body any) *httptest.ResponseRecorder {
		data, err := json.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	trackingtest.ReportOn(t, tracker, "T3", "20260902", t3.Shape.PointAt(t3.Shape.Length-30))
	require.Equal(t, 4, trackingtest.ReportOn(t, tracker, "T3", "20260902", ridertest.LoopClosingCorner(t3)).StopSequence)

	// End/start the trip strictly before HandlePostLocation's time.Now()
	// authorization timestamp so coarse system clocks cannot tie removedAt
	// with authorizedAt.
	removed := time.Now().Add(-time.Second)
	tracker.SetClock(func() time.Time { return removed })
	rec := post("/api/v1/trips/end", api.EndTripRequest{TripID: 1})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = post("/api/v1/trips/start", api.StartTripRequest{VehicleID: "bus-1", RouteID: "R2", GtfsTripID: "T5"})
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	tracker.SetClock(time.Now)
	pos := ridertest.LoopOpeningCorner(t3)
	rec = post("/api/v1/locations", map[string]any{
		"vehicle_id": "bus-1", "trip_id": "T5", "start_date": "20260902",
		"latitude": pos.Lat, "longitude": pos.Lon, "timestamp": time.Now().Unix(),
	})
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	vehicles := tracker.ActiveVehicles()
	require.Len(t, vehicles, 1)
	assert.Equal(t, 1, vehicles[0].StopSequence, "the next run starts at its first stop")
}
