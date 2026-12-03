package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
)

// TestVehicleID_OnlyDotsCanStillBeDeactivated: a vehicle saved with such an id
// before can still be deactivated, through the API by a client that sends the
// dots escaped.
func TestVehicleID_OnlyDotsCanStillBeDeactivated(t *testing.T) {
	st := newMockVehicleStore()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	mux := http.NewServeMux()
	mux.Handle("DELETE /api/v1/admin/vehicles/{id}", HandleDeactivateVehicle(st, tracker))
	for id, path := range map[string]string{".": "%2e", "..": "%2e%2e"} {
		st.vehicles[id] = &store.VehicleResponse{ID: id, Active: true}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/v1/admin/vehicles/"+path, nil))
		assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
		assert.False(t, st.vehicles[id].Active)
	}
}
