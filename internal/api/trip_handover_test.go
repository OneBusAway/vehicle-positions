package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type handoverTripStore struct {
	endStarted chan struct{}
	endRelease chan struct{}
	nextTripID int64
}

func (s *handoverTripStore) StartTrip(_ context.Context, userID int64, vehicleID, routeID, gtfsTripID string) (*store.TripResponse, error) {
	s.nextTripID++
	return &store.TripResponse{
		ID:         s.nextTripID,
		UserID:     userID,
		VehicleID:  vehicleID,
		RouteID:    routeID,
		GtfsTripID: gtfsTripID,
		Status:     "active",
		StartTime:  time.Now(),
	}, nil
}

func (s *handoverTripStore) EndTrip(_ context.Context, _ int64, _ int64, _ *time.Time) (string, error) {
	if s.endStarted != nil {
		close(s.endStarted)
		<-s.endRelease
	}
	return "bus-1", nil
}

func (s *handoverTripStore) EndTripByID(_ context.Context, id int64) (*model.TripSummary, error) {
	if s.endStarted != nil {
		close(s.endStarted)
		<-s.endRelease
	}
	return &model.TripSummary{
		ID:        id,
		UserID:    1,
		VehicleID: "bus-1",
		Status:    "completed",
	}, nil
}

type handoverLocationStore struct {
	serverTripID int64
}

func (s *handoverLocationStore) AuthorizeLocation(_ context.Context, loc *model.LocationReport) error {
	loc.ServerTripID = s.serverTripID
	return nil
}

func (s *handoverLocationStore) SaveLocation(_ context.Context, _ *model.LocationReport) error {
	return nil
}

func withDriverClaims(r *http.Request, sub string) *http.Request {
	claims := jwt.MapClaims{"sub": sub}
	return r.WithContext(context.WithValue(r.Context(), auth.ClaimsKey, claims))
}

func TestHandleEndTrip_TripHandover_DelayedCleanup(t *testing.T) {
	tr := tracking.NewTracker(5 * time.Minute)
	defer tr.Stop()

	st := &handoverTripStore{
		endStarted: make(chan struct{}),
		endRelease: make(chan struct{}),
		nextTripID: 1,
	}
	locStore := &handoverLocationStore{serverTripID: 2}

	endHandler := HandleEndTrip(st, tr)
	startHandler := HandleStartTrip(st, nil, tr)
	reportHandler := HandlePostLocation(locStore, tr, auth.NewVehicleRateLimiter())

	// Driver A (trip 1) ends trip; pause after DB commit, before tracker cleanup.
	endDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		body, _ := json.Marshal(EndTripRequest{TripID: 1})
		req := withDriverClaims(httptest.NewRequest(http.MethodPost, "/api/v1/trips/end", bytes.NewReader(body)), "1")
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		endHandler.ServeHTTP(rr, req)
		endDone <- rr
	}()

	<-st.endStarted

	// Driver B starts trip 2 on the same vehicle and reports a position.
	startBody, _ := json.Marshal(StartTripRequest{VehicleID: "bus-1", RouteID: "R1", GtfsTripID: "T1"})
	startReq := withDriverClaims(httptest.NewRequest(http.MethodPost, "/api/v1/trips/start", bytes.NewReader(startBody)), "2")
	startReq.Header.Set("Content-Type", "application/json")
	startRR := httptest.NewRecorder()
	startHandler.ServeHTTP(startRR, startReq)
	require.Equal(t, http.StatusCreated, startRR.Code)

	reportBody, _ := json.Marshal(model.LocationReport{
		VehicleID: "bus-1",
		TripID:    "T1",
		RouteID:   "R1",
		Latitude:  47.62,
		Longitude: -122.33,
		Timestamp: time.Now().Unix(),
	})
	reportReq := withDriverClaims(httptest.NewRequest(http.MethodPost, "/api/v1/locations", bytes.NewReader(reportBody)), "2")
	reportReq.Header.Set("Content-Type", "application/json")
	reportRR := httptest.NewRecorder()
	reportHandler.ServeHTTP(reportRR, reportReq)
	require.Equal(t, http.StatusCreated, reportRR.Code)

	// Resume A's delayed cleanup.
	close(st.endRelease)
	endRR := <-endDone
	require.Equal(t, http.StatusOK, endRR.Code)

	active := tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, int64(2), active[0].ServerTripID)
	assert.InDelta(t, 47.62, active[0].Latitude, 1e-6)
}

func TestHandleAdminEndTrip_TripHandover_DelayedCleanup(t *testing.T) {
	tr := tracking.NewTracker(5 * time.Minute)
	defer tr.Stop()

	st := &handoverTripStore{
		endStarted: make(chan struct{}),
		endRelease: make(chan struct{}),
		nextTripID: 1,
	}
	locStore := &handoverLocationStore{serverTripID: 2}

	adminEndHandler := HandleAdminEndTrip(st, tr)
	reportHandler := HandlePostLocation(locStore, tr, auth.NewVehicleRateLimiter())

	endDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := withDriverClaims(httptest.NewRequest(http.MethodPost, "/api/v1/admin/trips/1/end", nil), "admin-1")
		req.SetPathValue("id", "1")
		rr := httptest.NewRecorder()
		adminEndHandler.ServeHTTP(rr, req)
		endDone <- rr
	}()

	<-st.endStarted

	// Trip 2 reports while admin end-trip for trip 1 is paused before tracker cleanup.
	tr.MarkTripStarted("bus-1", 2)
	reportBody, _ := json.Marshal(model.LocationReport{
		VehicleID: "bus-1",
		TripID:    "T1",
		RouteID:   "R1",
		Latitude:  47.63,
		Longitude: -122.34,
		Timestamp: time.Now().Unix(),
	})
	reportReq := withDriverClaims(httptest.NewRequest(http.MethodPost, "/api/v1/locations", bytes.NewReader(reportBody)), "2")
	reportReq.Header.Set("Content-Type", "application/json")
	reportRR := httptest.NewRecorder()
	reportHandler.ServeHTTP(reportRR, reportReq)
	require.Equal(t, http.StatusCreated, reportRR.Code)

	close(st.endRelease)
	endRR := <-endDone
	require.Equal(t, http.StatusOK, endRR.Code)

	active := tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, int64(2), active[0].ServerTripID)
}
