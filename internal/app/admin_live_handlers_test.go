package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeVehicleLister struct{ vehicles []store.VehicleResponse }

func (f *fakeVehicleLister) ListVehicles(_ context.Context) ([]store.VehicleResponse, error) {
	return f.vehicles, nil
}
func (f *fakeVehicleLister) GetVehicle(_ context.Context, _ string) (*store.VehicleResponse, error) {
	panic("not implemented")
}
func (f *fakeVehicleLister) UpsertVehicle(_ context.Context, _, _, _ string) (*store.VehicleResponse, error) {
	panic("not implemented")
}
func (f *fakeVehicleLister) DeactivateVehicle(_ context.Context, _ string) error {
	panic("not implemented")
}

type fakeActiveTrips struct {
	m map[string]store.ActiveTripInfo
}

func (f *fakeActiveTrips) ListActiveTripsByVehicle(_ context.Context) (map[string]store.ActiveTripInfo, error) {
	return f.m, nil
}

type errVehicleLister struct{}

func (f *errVehicleLister) ListVehicles(_ context.Context) ([]store.VehicleResponse, error) {
	return nil, assert.AnError
}
func (f *errVehicleLister) GetVehicle(_ context.Context, _ string) (*store.VehicleResponse, error) {
	panic("not implemented")
}
func (f *errVehicleLister) UpsertVehicle(_ context.Context, _, _, _ string) (*store.VehicleResponse, error) {
	panic("not implemented")
}
func (f *errVehicleLister) DeactivateVehicle(_ context.Context, _ string) error {
	panic("not implemented")
}

type errActiveTrips struct{}

func (f *errActiveTrips) ListActiveTripsByVehicle(_ context.Context) (map[string]store.ActiveTripInfo, error) {
	return nil, assert.AnError
}

func TestHandleLiveVehicles(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	speed := 8.5
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", TripID: "gtfs-77", Latitude: -1.29, Longitude: 36.82, Speed: &speed, Timestamp: 1752566400})
	tracker.Update(&model.LocationReport{VehicleID: "ghost-9", TripID: "", Latitude: 0.1, Longitude: 0.2, Timestamp: 1752566400})

	vehicles := &fakeVehicleLister{vehicles: []store.VehicleResponse{{ID: "bus-1", Label: "Bus One", Active: true}}}
	trips := &fakeActiveTrips{m: map[string]store.ActiveTripInfo{
		"bus-1": {TripID: 42, RouteID: "5", GtfsTripID: "gtfs-77", UserID: 3, DriverName: "Asha"},
	}}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	handleLiveVehicles(tracker, vehicles, trips).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Count    int                `json:"count"`
		Vehicles []liveVehicleEntry `json:"vehicles"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	require.Equal(t, 2, resp.Count)

	byID := map[string]liveVehicleEntry{}
	for _, v := range resp.Vehicles {
		byID[v.VehicleID] = v
	}
	b1 := byID["bus-1"]
	assert.Equal(t, "Bus One", b1.Label)
	require.NotNil(t, b1.TripDBID)
	assert.EqualValues(t, 42, *b1.TripDBID)
	assert.Equal(t, "Asha", *b1.DriverName)
	assert.Equal(t, "5", *b1.RouteID)
	assert.Nil(t, b1.Bearing)
	assert.Equal(t, 8.5, *b1.Speed)
	assert.EqualValues(t, 1752566400, b1.ReportedAt)

	g := byID["ghost-9"]
	assert.Equal(t, "ghost-9", g.Label, "label falls back to id when vehicle unknown")
	assert.Nil(t, g.TripDBID)
	assert.Nil(t, g.DriverName)
}

// TestHandleLiveVehicles_Sorted verifies vehicles are sorted by vehicle_id
// for stable output, regardless of tracker map iteration order.
func TestHandleLiveVehicles_Sorted(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	for _, id := range []string{"zebra", "alpha", "mike"} {
		tracker.Update(&model.LocationReport{VehicleID: id, Latitude: 1, Longitude: 1, Timestamp: 1752566400})
	}

	vehicles := &fakeVehicleLister{}
	trips := &fakeActiveTrips{m: map[string]store.ActiveTripInfo{}}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	handleLiveVehicles(tracker, vehicles, trips).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Count    int                `json:"count"`
		Vehicles []liveVehicleEntry `json:"vehicles"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	require.Len(t, resp.Vehicles, 3)
	assert.Equal(t, []string{"alpha", "mike", "zebra"}, []string{
		resp.Vehicles[0].VehicleID, resp.Vehicles[1].VehicleID, resp.Vehicles[2].VehicleID,
	})
}

// TestHandleLiveVehicles_Empty verifies an empty tracker returns an empty
// (non-null) vehicles array and a zero count.
func TestHandleLiveVehicles_Empty(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	vehicles := &fakeVehicleLister{}
	trips := &fakeActiveTrips{m: map[string]store.ActiveTripInfo{}}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	handleLiveVehicles(tracker, vehicles, trips).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Count    int                `json:"count"`
		Vehicles []liveVehicleEntry `json:"vehicles"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, 0, resp.Count)
	assert.NotNil(t, resp.Vehicles)
	assert.Len(t, resp.Vehicles, 0)
}

// TestHandleLiveVehicles_UpdatedAtFormat verifies UpdatedAt is RFC3339 UTC.
func TestHandleLiveVehicles_UpdatedAtFormat(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 1, Timestamp: 1752566400})

	vehicles := &fakeVehicleLister{}
	trips := &fakeActiveTrips{m: map[string]store.ActiveTripInfo{}}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	handleLiveVehicles(tracker, vehicles, trips).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Vehicles []liveVehicleEntry `json:"vehicles"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	require.Len(t, resp.Vehicles, 1)
	parsed, err := time.Parse(time.RFC3339, resp.Vehicles[0].UpdatedAt)
	require.NoError(t, err, "updated_at must be RFC3339")
	assert.Equal(t, time.UTC, parsed.Location())
}

// TestHandleLiveVehicles_VehicleStoreError verifies a ListVehicles error
// produces a 500 JSON error response.
func TestHandleLiveVehicles_VehicleStoreError(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 1, Timestamp: 1752566400})

	trips := &fakeActiveTrips{m: map[string]store.ActiveTripInfo{}}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	handleLiveVehicles(tracker, &errVehicleLister{}, trips).ServeHTTP(w, req)
	require.Equal(t, http.StatusInternalServerError, w.Code)

	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.NotEmpty(t, resp["error"])
}

// TestHandleLiveVehicles_TripStoreError verifies a ListActiveTripsByVehicle
// error produces a 500 JSON error response.
func TestHandleLiveVehicles_TripStoreError(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 1, Timestamp: 1752566400})

	vehicles := &fakeVehicleLister{}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	handleLiveVehicles(tracker, vehicles, &errActiveTrips{}).ServeHTTP(w, req)
	require.Equal(t, http.StatusInternalServerError, w.Code)

	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.NotEmpty(t, resp["error"])
}

// fakeTripLister is a TripLister test double that captures the TripFilter it
// was called with, so tests can assert query params were translated
// correctly.
type fakeTripLister struct {
	trips    []model.TripSummary
	err      error
	captured model.TripFilter
}

func (f *fakeTripLister) ListTrips(_ context.Context, filter model.TripFilter) ([]model.TripSummary, error) {
	f.captured = filter
	if f.err != nil {
		return nil, f.err
	}
	return f.trips, nil
}

// fakeTripTrailStore is a TripTrailStore test double.
type fakeTripTrailStore struct {
	trip      *model.TripSummary
	tripErr   error
	points    []model.LocationPoint
	pointsErr error
}

func (f *fakeTripTrailStore) GetTripSummary(_ context.Context, _ int64) (*model.TripSummary, error) {
	return f.trip, f.tripErr
}

func (f *fakeTripTrailStore) ListTripLocations(_ context.Context, _ int64) ([]model.LocationPoint, error) {
	return f.points, f.pointsErr
}

// TestHandleListTrips_StatusFilterPassthrough verifies status, vehicle_id,
// and q query params are translated into the TripFilter passed to the store,
// with limit widened to limit+1 for hasMore detection.
func TestHandleListTrips_StatusFilterPassthrough(t *testing.T) {
	fake := &fakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?status=active&vehicle_id=bus-1&q=asha", nil)
	w := httptest.NewRecorder()
	handleListTrips(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	assert.Equal(t, model.TripFilter{Status: "active", VehicleID: "bus-1", Q: "asha", Limit: 51, Offset: 0}, fake.captured)
}

// TestHandleListTrips_HasMore verifies that when the store returns limit+1
// rows, the response reports has_more:true and trims to exactly limit rows.
func TestHandleListTrips_HasMore(t *testing.T) {
	trips := make([]model.TripSummary, 3)
	for i := range trips {
		trips[i] = model.TripSummary{ID: int64(i + 1)}
	}
	fake := &fakeTripLister{trips: trips}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?limit=2", nil)
	w := httptest.NewRecorder()
	handleListTrips(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Count   int                 `json:"count"`
		HasMore bool                `json:"has_more"`
		Trips   []model.TripSummary `json:"trips"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.True(t, resp.HasMore)
	assert.Equal(t, 2, resp.Count)
	require.Len(t, resp.Trips, 2)
	assert.Equal(t, 3, fake.captured.Limit, "store must be called with limit+1")
}

// TestHandleListTrips_NoMore verifies has_more is false when the store
// returns fewer rows than limit+1.
func TestHandleListTrips_NoMore(t *testing.T) {
	fake := &fakeTripLister{trips: []model.TripSummary{{ID: 1}}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?limit=5", nil)
	w := httptest.NewRecorder()
	handleListTrips(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		HasMore bool                `json:"has_more"`
		Trips   []model.TripSummary `json:"trips"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.False(t, resp.HasMore)
	assert.Len(t, resp.Trips, 1)
}

// TestHandleListTrips_BadLimit verifies a non-numeric limit is rejected.
func TestHandleListTrips_BadLimit(t *testing.T) {
	fake := &fakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?limit=abc", nil)
	w := httptest.NewRecorder()
	handleListTrips(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestHandleListTrips_LimitOutOfRange verifies limit=0 and limit>200 are
// rejected.
func TestHandleListTrips_LimitOutOfRange(t *testing.T) {
	for _, limit := range []string{"0", "201", "-1"} {
		t.Run("limit="+limit, func(t *testing.T) {
			fake := &fakeTripLister{}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?limit="+limit, nil)
			w := httptest.NewRecorder()
			handleListTrips(fake).ServeHTTP(w, req)
			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

// TestHandleListTrips_BadOffset verifies a non-numeric offset is rejected.
func TestHandleListTrips_BadOffset(t *testing.T) {
	fake := &fakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?offset=abc", nil)
	w := httptest.NewRecorder()
	handleListTrips(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestHandleListTrips_BadStatus verifies status values other than "",
// "active", or "completed" are rejected.
func TestHandleListTrips_BadStatus(t *testing.T) {
	fake := &fakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?status=bogus", nil)
	w := httptest.NewRecorder()
	handleListTrips(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestHandleListTrips_Defaults verifies the default limit (50) and offset
// (0) are applied when the query params are omitted.
func TestHandleListTrips_Defaults(t *testing.T) {
	fake := &fakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips", nil)
	w := httptest.NewRecorder()
	handleListTrips(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 51, fake.captured.Limit)
	assert.Equal(t, 0, fake.captured.Offset)
}

// TestHandleListTrips_StoreError verifies a store error produces a 500 JSON
// error response.
func TestHandleListTrips_StoreError(t *testing.T) {
	fake := &fakeTripLister{err: assert.AnError}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips", nil)
	w := httptest.NewRecorder()
	handleListTrips(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// TestHandleTripLocations_NotFound verifies ErrTripNotFound from
// GetTripSummary produces a 404.
func TestHandleTripLocations_NotFound(t *testing.T) {
	fake := &fakeTripTrailStore{tripErr: store.ErrTripNotFound}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/999/locations", nil)
	req.SetPathValue("id", "999")
	w := httptest.NewRecorder()
	handleTripLocations(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestHandleTripLocations_NonNumericID verifies a non-numeric {id} path
// value produces a 404, same as an unknown numeric id.
func TestHandleTripLocations_NonNumericID(t *testing.T) {
	fake := &fakeTripTrailStore{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/not-a-number/locations", nil)
	req.SetPathValue("id", "not-a-number")
	w := httptest.NewRecorder()
	handleTripLocations(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestHandleTripLocations_HappyPath verifies the trip summary and point
// trail are mapped correctly, in particular LocationPoint.Timestamp ->
// reported_at (unix int) and ReceivedAt -> RFC3339 UTC string.
func TestHandleTripLocations_HappyPath(t *testing.T) {
	speed := 12.5
	bearing := 90.0
	trip := &model.TripSummary{ID: 5, VehicleID: "bus-1", Status: "completed"}
	points := []model.LocationPoint{
		{
			Latitude: -1.29, Longitude: 36.82,
			Bearing: &bearing, Speed: &speed,
			Timestamp:  1752566400,
			ReceivedAt: time.Unix(1752566405, 0),
		},
	}
	fake := &fakeTripTrailStore{trip: trip, points: points}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5/locations", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	handleTripLocations(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Trip   model.TripSummary `json:"trip"`
		Points []struct {
			Latitude   float64  `json:"latitude"`
			Longitude  float64  `json:"longitude"`
			Bearing    *float64 `json:"bearing"`
			Speed      *float64 `json:"speed"`
			Accuracy   *float64 `json:"accuracy"`
			ReportedAt int64    `json:"reported_at"`
			ReceivedAt string   `json:"received_at"`
		} `json:"points"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, int64(5), resp.Trip.ID)
	assert.Equal(t, "bus-1", resp.Trip.VehicleID)
	require.Len(t, resp.Points, 1)
	p := resp.Points[0]
	assert.Equal(t, -1.29, p.Latitude)
	assert.Equal(t, 36.82, p.Longitude)
	require.NotNil(t, p.Bearing)
	assert.Equal(t, 90.0, *p.Bearing)
	require.NotNil(t, p.Speed)
	assert.Equal(t, 12.5, *p.Speed)
	assert.Nil(t, p.Accuracy)
	assert.EqualValues(t, 1752566400, p.ReportedAt)

	parsed, err := time.Parse(time.RFC3339, p.ReceivedAt)
	require.NoError(t, err, "received_at must be RFC3339")
	assert.Equal(t, time.UTC, parsed.Location())
	assert.Equal(t, int64(1752566405), parsed.Unix())
}

// TestHandleTripLocations_StoreError verifies a GetTripSummary error other
// than ErrTripNotFound produces a 500.
func TestHandleTripLocations_StoreError(t *testing.T) {
	fake := &fakeTripTrailStore{tripErr: assert.AnError}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5/locations", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	handleTripLocations(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// TestHandleTripLocations_LocationsStoreError verifies a ListTripLocations
// error produces a 500.
func TestHandleTripLocations_LocationsStoreError(t *testing.T) {
	fake := &fakeTripTrailStore{trip: &model.TripSummary{ID: 5}, pointsErr: assert.AnError}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5/locations", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	handleTripLocations(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// TestHandleListTrips_UserIDFilterPassthrough verifies user_id is parsed and
// forwarded to the store as TripFilter.UserID.
func TestHandleListTrips_UserIDFilterPassthrough(t *testing.T) {
	fake := &fakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?user_id=7", nil)
	w := httptest.NewRecorder()
	handleListTrips(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	assert.Equal(t, int64(7), fake.captured.UserID)
}

// TestHandleListTrips_NoUserIDMeansAllDrivers verifies an absent user_id
// leaves the filter at 0, which ListTrips treats as "no driver filter".
func TestHandleListTrips_NoUserIDMeansAllDrivers(t *testing.T) {
	fake := &fakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips", nil)
	w := httptest.NewRecorder()
	handleListTrips(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	assert.Zero(t, fake.captured.UserID)
}

// TestHandleListTrips_InvalidUserID verifies a present but unusable user_id is
// rejected rather than silently collapsing into the 0 "all drivers" sentinel,
// which would quietly return every trip instead of the caller's filter.
func TestHandleListTrips_InvalidUserID(t *testing.T) {
	for _, userID := range []string{"0", "-1", "abc", "1.5", ""} {
		t.Run("user_id="+userID, func(t *testing.T) {
			fake := &fakeTripLister{}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?user_id="+userID, nil)
			w := httptest.NewRecorder()
			handleListTrips(fake).ServeHTTP(w, req)

			if userID == "" {
				// An empty value is indistinguishable from an absent param.
				assert.Equal(t, http.StatusOK, w.Code)
				return
			}
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Zero(t, fake.captured.UserID, "store must not be filtered on a rejected user_id")
		})
	}
}

// TestHandleGetTrip_HappyPath verifies the trip summary is returned unwrapped,
// including the vehicle label and driver name joins.
func TestHandleGetTrip_HappyPath(t *testing.T) {
	end := time.Unix(1752570000, 0).UTC()
	trip := &model.TripSummary{
		ID: 5, VehicleID: "bus-1", VehicleLabel: "Bus 1",
		UserID: 7, DriverName: "Asha", RouteID: "route-9",
		GtfsTripID: "gtfs-3", StartTime: time.Unix(1752566400, 0).UTC(),
		EndTime: &end, Status: "completed",
	}
	fake := &fakeTripTrailStore{trip: trip}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	handleGetTrip(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var got model.TripSummary
	require.NoError(t, json.NewDecoder(w.Body).Decode(&got))
	assert.Equal(t, int64(5), got.ID)
	assert.Equal(t, "Bus 1", got.VehicleLabel)
	assert.Equal(t, "Asha", got.DriverName)
	assert.Equal(t, int64(7), got.UserID)
	require.NotNil(t, got.EndTime)
	assert.Equal(t, end, got.EndTime.UTC())
}

// TestHandleGetTrip_ActiveTripOmitsEndTime verifies an active trip's null
// end_time round-trips as an absent field rather than a zero timestamp.
func TestHandleGetTrip_ActiveTripOmitsEndTime(t *testing.T) {
	fake := &fakeTripTrailStore{trip: &model.TripSummary{ID: 5, Status: "active"}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	handleGetTrip(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var raw map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&raw))
	assert.NotContains(t, raw, "end_time")
}

// TestHandleGetTrip_NotFound verifies an unknown id produces a 404.
func TestHandleGetTrip_NotFound(t *testing.T) {
	fake := &fakeTripTrailStore{tripErr: store.ErrTripNotFound}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/999", nil)
	req.SetPathValue("id", "999")
	w := httptest.NewRecorder()
	handleGetTrip(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestHandleGetTrip_NonNumericID verifies a non-numeric {id} produces a 404,
// matching handleTripLocations rather than leaking a parse error.
func TestHandleGetTrip_NonNumericID(t *testing.T) {
	fake := &fakeTripTrailStore{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/not-a-number", nil)
	req.SetPathValue("id", "not-a-number")
	w := httptest.NewRecorder()
	handleGetTrip(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestHandleGetTrip_NilTripWithoutError verifies the defensive nil guard
// returns 404 instead of panicking on a (nil, nil) store result.
func TestHandleGetTrip_NilTripWithoutError(t *testing.T) {
	fake := &fakeTripTrailStore{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	handleGetTrip(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestHandleGetTrip_StoreError verifies a store failure produces a 500 and
// does not leak the underlying error to the client.
func TestHandleGetTrip_StoreError(t *testing.T) {
	fake := &fakeTripTrailStore{tripErr: assert.AnError}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	handleGetTrip(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusInternalServerError, w.Code)

	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, "internal server error", resp["error"])
	assert.NotContains(t, resp["error"], assert.AnError.Error())
}

// fakeTripByIDEnder returns a scripted result and records how it was called.
type fakeTripByIDEnder struct {
	trip  *model.TripSummary
	err   error
	calls int
	id    int64
}

func (f *fakeTripByIDEnder) EndTripByID(_ context.Context, id int64) (*model.TripSummary, error) {
	f.calls++
	f.id = id
	return f.trip, f.err
}

// newTestTracker returns a tracker in which each vehicle in reporting has just
// reported, so it is in the feed.
func newTestTracker(t *testing.T, reporting ...string) *tracking.Tracker {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	for _, id := range reporting {
		tracker.Update(&model.LocationReport{VehicleID: id, Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})
	}
	return tracker
}

// feedVehicleIDs returns the ids of the vehicles the feed publishes, sorted.
func feedVehicleIDs(tracker *tracking.Tracker) []string {
	ids := make([]string, 0)
	for _, v := range tracker.ActiveVehicles() {
		ids = append(ids, v.VehicleID)
	}
	slices.Sort(ids)
	return ids
}

// adminEndTripRequest builds the request as it reaches the handler: the path
// value set by the mux and admin claims set by auth.RequireAuth.
func adminEndTripRequest(id string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/trips/"+id+"/end", nil)
	req.SetPathValue("id", id)
	return req.WithContext(auth.ContextWithClaims(req.Context(), jwt.MapClaims{"sub": "2", "role": model.RoleAdmin}))
}

// TestHandleAdminEndTrip_EndsTrip verifies the ended trip is returned and the
// end is logged with the admin who did it, since no column records that.
// Not safe for t.Parallel(); uses global logger.
func TestHandleAdminEndTrip_EndsTrip(t *testing.T) {
	end := time.Unix(1752570000, 0).UTC()
	fake := &fakeTripByIDEnder{trip: &model.TripSummary{
		ID: 5, VehicleID: "bus-1", VehicleLabel: "Bus 1",
		UserID: 7, DriverName: "Asha", StartTime: time.Unix(1752566400, 0).UTC(),
		EndTime: &end, Status: "completed",
	}}

	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })

	w := httptest.NewRecorder()
	handleAdminEndTrip(fake, newTestTracker(t)).ServeHTTP(w, adminEndTripRequest("5"))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, int64(5), fake.id)

	var got model.TripSummary
	require.NoError(t, json.NewDecoder(w.Body).Decode(&got))
	assert.Equal(t, int64(5), got.ID)
	assert.Equal(t, "completed", got.Status)
	require.NotNil(t, got.EndTime)
	assert.Equal(t, end, got.EndTime.UTC())

	assert.Contains(t, logs.String(), `msg="admin ended trip"`)
	assert.Contains(t, logs.String(), "trip_id=5")
	assert.Contains(t, logs.String(), "driver_id=7")
	assert.Contains(t, logs.String(), "vehicle_id=bus-1")
	assert.Contains(t, logs.String(), "admin_sub=2")
}

// TestHandleAdminEndTrip_InvalidID verifies an id that cannot name a trip is
// a 404 without asking the store, as on GET /api/v1/admin/trips/{id}.
func TestHandleAdminEndTrip_InvalidID(t *testing.T) {
	for _, id := range []string{"abc", "0", "-1"} {
		t.Run(id, func(t *testing.T) {
			fake := &fakeTripByIDEnder{}
			w := httptest.NewRecorder()
			handleAdminEndTrip(fake, newTestTracker(t)).ServeHTTP(w, adminEndTripRequest(id))

			assert.Equal(t, http.StatusNotFound, w.Code)
			assert.Equal(t, "trip not found", decodeError(t, w))
			assert.Zero(t, fake.calls, "the store must not be asked to end trip %q", id)
		})
	}
}

func TestHandleAdminEndTrip_NoSuchTrip(t *testing.T) {
	fake := &fakeTripByIDEnder{err: store.ErrTripNotFound}
	w := httptest.NewRecorder()
	handleAdminEndTrip(fake, newTestTracker(t)).ServeHTTP(w, adminEndTripRequest("999"))

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, "trip not found", decodeError(t, w))
}

// TestHandleAdminEndTrip_AlreadyEnded verifies an ended trip is a 409, not a
// 404, so a client can tell "already done" from "wrong id".
func TestHandleAdminEndTrip_AlreadyEnded(t *testing.T) {
	fake := &fakeTripByIDEnder{err: store.ErrTripNotActive}
	w := httptest.NewRecorder()
	handleAdminEndTrip(fake, newTestTracker(t)).ServeHTTP(w, adminEndTripRequest("5"))

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "trip is not active", decodeError(t, w))
}

// TestHandleAdminEndTrip_StoreError verifies a store failure is a 500 that
// does not leak the underlying error to the client.
func TestHandleAdminEndTrip_StoreError(t *testing.T) {
	fake := &fakeTripByIDEnder{err: errors.New("end trip by id: connection refused")}
	w := httptest.NewRecorder()
	handleAdminEndTrip(fake, newTestTracker(t)).ServeHTTP(w, adminEndTripRequest("5"))

	require.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "connection refused")
	assert.Equal(t, "internal server error", decodeError(t, w))
}

// TestHandleAdminEndTrip_RemovesFromFeed verifies the ended trip's vehicle
// leaves the feed now rather than when its last report goes stale, and no
// other vehicle goes with it.
func TestHandleAdminEndTrip_RemovesFromFeed(t *testing.T) {
	tracker := newTestTracker(t, "bus-1", "bus-2")
	fake := &fakeTripByIDEnder{trip: &model.TripSummary{ID: 5, VehicleID: "bus-1", UserID: 7, Status: "completed"}}

	w := httptest.NewRecorder()
	handleAdminEndTrip(fake, tracker).ServeHTTP(w, adminEndTripRequest("5"))

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, []string{"bus-2"}, feedVehicleIDs(tracker))
}

// TestHandleAdminEndTrip_FailedEndLeavesFeed verifies an end that did not
// happen leaves the feed alone. An already-ended trip's vehicle may be out on
// a new trip.
func TestHandleAdminEndTrip_FailedEndLeavesFeed(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"no such trip", store.ErrTripNotFound, http.StatusNotFound},
		{"already ended", store.ErrTripNotActive, http.StatusConflict},
		{"store error", errors.New("end trip by id: connection refused"), http.StatusInternalServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := newTestTracker(t, "bus-1")
			w := httptest.NewRecorder()
			handleAdminEndTrip(&fakeTripByIDEnder{err: tc.err}, tracker).ServeHTTP(w, adminEndTripRequest("5"))

			require.Equal(t, tc.wantStatus, w.Code)
			assert.Equal(t, []string{"bus-1"}, feedVehicleIDs(tracker))
		})
	}
}

// TestHandleLiveVehicles_ScheduleDeviation: the live answer carries each
// vehicle's deviation in whole seconds, late positive, and null, not 0, when
// it is not known.
func TestHandleLiveVehicles_ScheduleDeviation(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	tracker := trackingtest.NewPlacingTracker(t, ix)
	for _, loc := range []*model.LocationReport{
		trackingtest.DeviationReport(t6, "late", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 13, 30)),
		trackingtest.DeviationReport(t6, "early", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 5, 30)),
		trackingtest.DeviationReport(t6, "on-time", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 7, 30)),
		trackingtest.DeviationReport(t6, "at-first-stop", trackingtest.DeviationServiceDate, 0, trackingtest.Clock(day, 12, 2, 0)),
	} {
		require.True(t, tracker.UpdateAuthorized(loc, time.Now()))
	}

	entries := liveEntries(t, tracker)
	for vehicle, want := range map[string]string{"late": "360", "early": "-120", "on-time": "0", "at-first-stop": "null"} {
		assert.Equal(t, want, string(entries[vehicle]["schedule_deviation_s"]), vehicle)
	}
}
