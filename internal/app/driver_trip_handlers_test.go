package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// TestDriverTripsRoute_Wiring: a driver lists their own trips, and another
// account's user_id in the query changes nothing. A viewer, as everywhere in
// the driver API, is refused.
func TestDriverTripsRoute_Wiring(t *testing.T) {
	token := func(role string) string {
		signed, err := authtest.GenerateJWT(&model.User{ID: 42, Email: "driver@test.com", Role: role}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
		require.NoError(t, err)
		return "Bearer " + signed
	}
	store := &ownTripsStore{}
	mux := newMux(store, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	tests := []struct {
		name string
		auth string
		want int
	}{
		{"no token", "", http.StatusUnauthorized},
		{"a driver", token(model.RoleDriver), http.StatusOK},
		{"an admin", token(model.RoleAdmin), http.StatusOK},
		{"a viewer", token(model.RoleViewer), http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store.captured = model.TripFilter{}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/trips?user_id=7&vehicle_id=bus-9&q=x", nil)
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, tt.want, w.Code, w.Body.String())
			if tt.want == http.StatusOK {
				// The default page of 50, and one more to tell whether
				// there is a next page.
				assert.Equal(t, model.TripFilter{UserID: 42, Limit: 51}, store.captured)
			} else {
				assert.Zero(t, store.captured)
			}
		})
	}
}

// ownTripsStore is a admintest.NoopStore that records what ListTrips is asked for.
type ownTripsStore struct {
	admintest.NoopStore
	captured model.TripFilter
}

func (s *ownTripsStore) ListTrips(_ context.Context, f model.TripFilter) ([]model.TripSummary, error) {
	s.captured = f
	return nil, nil
}
