package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type handoverAdminTripEnder struct {
	admintest.NoopStore
	endStarted chan struct{}
	endRelease chan struct{}
}

func (s *handoverAdminTripEnder) EndTripByID(_ context.Context, id int64) (*model.TripSummary, error) {
	close(s.endStarted)
	<-s.endRelease
	return &model.TripSummary{
		ID:        id,
		UserID:    1,
		VehicleID: "bus-1",
		Status:    "completed",
	}, nil
}

func TestTripsPageEnd_TripHandover_DelayedCleanup(t *testing.T) {
	tr := tracking.NewTracker(5 * time.Minute)
	defer tr.Stop()

	st := &handoverAdminTripEnder{
		endStarted: make(chan struct{}),
		endRelease: make(chan struct{}),
	}
	ui := &AdminUI{
		tracker:   tr,
		tripEnder: st,
	}

	endDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/admin/trips/1/end", nil)
		req.SetPathValue("id", "1")
		req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "admin-1"}))
		rr := httptest.NewRecorder()
		ui.tripEnd(rr, req)
		endDone <- rr
	}()

	<-st.endStarted

	// Trip 2 starts and reports while admin Trips page end-trip for trip 1 is paused.
	now := time.Now()
	tr.MarkTripStarted("bus-1", 2)
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.64,
		Longitude:    -122.35,
		Timestamp:    now.Unix(),
		ServerTripID: 2,
	}, now))

	close(st.endRelease)
	endRR := <-endDone
	require.Equal(t, http.StatusSeeOther, endRR.Code)

	active := tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, int64(2), active[0].ServerTripID)
}
