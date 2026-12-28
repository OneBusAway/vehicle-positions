package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandleListTrips_FiltersExactRouteBeforePaging(t *testing.T) {
	st := storetest.New(t)
	storetest.ClearTripTestData(t, st)
	t.Cleanup(func() { storetest.ClearTripTestData(t, st) })
	ctx := context.Background()
	driver := storetest.SetupTripUser(t, st, "Ana", "ana-route@test.com", "bus-list-1", "Bus List 1")
	actual, err := st.StartTrip(ctx, driver, "bus-list-1", "R1", "R1-trip")
	require.NoError(t, err)
	storetest.MustEndTrip(t, st, ctx, actual.ID, driver)
	_, err = st.StartTrip(ctx, driver, "bus-list-1", "R10", "R10-trip")
	require.NoError(t, err)

	h := HandleListTrips(st)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?route_id=R1&limit=1&q=Ana", nil))
	require.Equal(t, http.StatusOK, w.Code)
	var result struct {
		HasMore bool                `json:"has_more"`
		Trips   []model.TripSummary `json:"trips"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&result))
	require.Len(t, result.Trips, 1)
	assert.Equal(t, actual.ID, result.Trips[0].ID)
	assert.Equal(t, "R1", result.Trips[0].RouteID)
	assert.False(t, result.HasMore)

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?route_id="+strings.Repeat("A", model.MaxTripFieldLength+1), nil))
	assert.Equal(t, http.StatusBadRequest, w.Code)
}
