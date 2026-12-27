package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandleLiveVehicles_NoLabelGoesByItsID(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.Update(&model.LocationReport{VehicleID: "bus-7", Latitude: -1.29, Longitude: 36.82, Timestamp: 1752566400})
	tracker.Update(&model.LocationReport{VehicleID: "bus-8", Latitude: -1.28, Longitude: 36.81, Timestamp: 1752566400})
	vehicles := &fakeVehicleLister{vehicles: []store.VehicleResponse{
		{ID: "bus-7", Label: "", Active: true},
		{ID: "bus-8", Label: "Bus Eight", Active: true},
	}}

	w := httptest.NewRecorder()
	HandleLiveVehicles(tracker, vehicles, &apitest.FakeActiveTrips{M: map[string]store.ActiveTripInfo{}}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil))
	require.Equal(t, http.StatusOK, w.Code)

	var resp liveVehiclesResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	labels := map[string]string{}
	for _, v := range resp.Vehicles {
		labels[v.VehicleID] = v.Label
	}
	assert.Equal(t, map[string]string{"bus-7": "bus-7", "bus-8": "Bus Eight"}, labels, "the map's list, markers and card show nothing but the label")
}

func TestHandleLiveVehicles_TagsOlderRegisteredVehicles(t *testing.T) {
	st := storetest.New(t)
	ctx := t.Context()
	deleteFixture := func() {
		_, err := st.Pool().Exec(context.Background(), `DELETE FROM vehicles WHERE id LIKE 'live-tag-fixture-%'`)
		require.NoError(t, err)
	}
	deleteFixture()
	t.Cleanup(deleteFixture)
	_, err := st.Pool().Exec(ctx, `
		INSERT INTO vehicles (id, label, agency_tag, created_at)
		VALUES ('live-tag-fixture-bus', 'Hill bus', 'hill-depot', NOW() - INTERVAL '35 days')
	`)
	require.NoError(t, err)
	_, err = st.Pool().Exec(ctx, `
		INSERT INTO vehicles (id, label)
		SELECT CONCAT('live-tag-fixture-other-', i), 'Other' FROM generate_series(1, 1000) AS i
	`)
	require.NoError(t, err)

	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.Update(&model.LocationReport{VehicleID: "live-tag-fixture-bus", Latitude: 1, Longitude: 1, Timestamp: 1752566400})
	w := httptest.NewRecorder()
	HandleLiveVehicles(tracker, st, &apitest.FakeActiveTrips{}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"label":"Hill bus"`)
	assert.Contains(t, w.Body.String(), `"agency_tag":"hill-depot"`)
}
