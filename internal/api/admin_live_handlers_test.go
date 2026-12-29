package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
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

func (f *fakeVehicleLister) ListVehicleIdentities(_ context.Context, ids []string) (map[string]store.VehicleIdentity, error) {
	found := make(map[string]store.VehicleIdentity)
	for _, id := range ids {
		for _, v := range f.vehicles {
			if v.ID == id {
				found[id] = store.VehicleIdentity{Label: v.Label, AgencyTag: v.AgencyTag}
			}
		}
	}
	return found, nil
}

type errVehicleLister struct{}

func (f *errVehicleLister) ListVehicleIdentities(_ context.Context, _ []string) (map[string]store.VehicleIdentity, error) {
	return nil, assert.AnError
}

func TestHandleLiveVehicles(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	speed := 8.5
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", TripID: "gtfs-77", Latitude: -1.29, Longitude: 36.82, Speed: &speed, Timestamp: 1752566400})
	tracker.Update(&model.LocationReport{VehicleID: "ghost-9", TripID: "", Latitude: 0.1, Longitude: 0.2, Timestamp: 1752566400})

	vehicles := &fakeVehicleLister{vehicles: []store.VehicleResponse{{ID: "bus-1", Label: "Bus One", AgencyTag: "north-depot", Active: true}}}
	trips := &apitest.FakeActiveTrips{M: map[string]store.ActiveTripInfo{
		"bus-1": {TripID: 42, RouteID: "5", GtfsTripID: "gtfs-77", UserID: 3, DriverName: "Asha"},
	}}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	HandleLiveVehicles(tracker, vehicles, trips).ServeHTTP(w, req)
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
	assert.Equal(t, "north-depot", b1.AgencyTag)
	require.NotNil(t, b1.TripDBID)
	assert.EqualValues(t, 42, *b1.TripDBID)
	assert.Equal(t, "Asha", *b1.DriverName)
	assert.Equal(t, "5", *b1.RouteID)
	assert.Nil(t, b1.Bearing)
	assert.Equal(t, 8.5, *b1.Speed)
	assert.EqualValues(t, 1752566400, b1.ReportedAt)

	g := byID["ghost-9"]
	assert.Equal(t, "ghost-9", g.Label, "label falls back to id when vehicle unknown")
	assert.Empty(t, g.AgencyTag)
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
	trips := &apitest.FakeActiveTrips{M: map[string]store.ActiveTripInfo{}}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	HandleLiveVehicles(tracker, vehicles, trips).ServeHTTP(w, req)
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
	trips := &apitest.FakeActiveTrips{M: map[string]store.ActiveTripInfo{}}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	HandleLiveVehicles(tracker, vehicles, trips).ServeHTTP(w, req)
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
	trips := &apitest.FakeActiveTrips{M: map[string]store.ActiveTripInfo{}}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	HandleLiveVehicles(tracker, vehicles, trips).ServeHTTP(w, req)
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

// TestHandleLiveVehicles_VehicleStoreError verifies a vehicle identity error
// produces a 500 JSON error response.
func TestHandleLiveVehicles_VehicleStoreError(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 1, Timestamp: 1752566400})

	trips := &apitest.FakeActiveTrips{M: map[string]store.ActiveTripInfo{}}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	HandleLiveVehicles(tracker, &errVehicleLister{}, trips).ServeHTTP(w, req)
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
	HandleLiveVehicles(tracker, vehicles, &apitest.ErrActiveTrips{}).ServeHTTP(w, req)
	require.Equal(t, http.StatusInternalServerError, w.Code)

	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.NotEmpty(t, resp["error"])
}

// TestHandleListTrips_StatusFilterPassthrough verifies status, vehicle_id,
// and q query params are translated into the TripFilter passed to the store,
// with limit widened to limit+1 for hasMore detection.
func TestHandleListTrips_StatusFilterPassthrough(t *testing.T) {
	fake := &apitest.FakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?status=active&vehicle_id=bus-1&q=asha", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	assert.Equal(t, model.TripFilter{Status: "active", VehicleID: "bus-1", Q: "asha", Limit: 51, Offset: 0}, fake.Captured)
}

// TestHandleListTrips_HasMore verifies that when the store returns limit+1
// rows, the response reports has_more:true and trims to exactly limit rows.
func TestHandleListTrips_HasMore(t *testing.T) {
	trips := make([]model.TripSummary, 3)
	for i := range trips {
		trips[i] = model.TripSummary{ID: int64(i + 1)}
	}
	fake := &apitest.FakeTripLister{Trips: trips}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?limit=2", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)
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
	assert.Equal(t, 3, fake.Captured.Limit, "store must be called with limit+1")
}

// TestHandleListTrips_NoMore verifies has_more is false when the store
// returns fewer rows than limit+1.
func TestHandleListTrips_NoMore(t *testing.T) {
	fake := &apitest.FakeTripLister{Trips: []model.TripSummary{{ID: 1}}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?limit=5", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)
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
	fake := &apitest.FakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?limit=abc", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestHandleListTrips_LimitOutOfRange verifies limit=0 and limit>200 are
// rejected.
func TestHandleListTrips_LimitOutOfRange(t *testing.T) {
	for _, limit := range []string{"0", "201", "-1"} {
		t.Run("limit="+limit, func(t *testing.T) {
			fake := &apitest.FakeTripLister{}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?limit="+limit, nil)
			w := httptest.NewRecorder()
			HandleListTrips(fake).ServeHTTP(w, req)
			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

// TestHandleListTrips_BadOffset verifies a non-numeric offset is rejected.
func TestHandleListTrips_BadOffset(t *testing.T) {
	fake := &apitest.FakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?offset=abc", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestHandleListTrips_BadStatus verifies status values other than "",
// "active", or "completed" are rejected.
func TestHandleListTrips_BadStatus(t *testing.T) {
	fake := &apitest.FakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?status=bogus", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestHandleListTrips_TrimsQuery: spaces around q and route_id are dropped, as
// they are around the filters of the vehicles and users list endpoints.
func TestHandleListTrips_TrimsQuery(t *testing.T) {
	fake := &apitest.FakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?q=+t-41+&route_id=+R1+", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "t-41", fake.Captured.Q)
	assert.Equal(t, "R1", fake.Captured.RouteID)
}

// TestHandleListTrips_QueryLengthCap verifies q shares httpx.MaxFieldLength
// with the vehicles and users list endpoints rather than forwarding unbounded
// ILIKE patterns to Postgres.
func TestHandleListTrips_QueryLengthCap(t *testing.T) {
	qError := fmt.Sprintf("q must be at most %d characters", httpx.MaxFieldLength)
	tests := []struct {
		name       string
		query      string
		wantStatus int
		wantQ      string
		wantError  string
	}{
		{
			name:       "q at the maximum length",
			query:      "?q=" + strings.Repeat("a", httpx.MaxFieldLength),
			wantStatus: http.StatusOK,
			wantQ:      strings.Repeat("a", httpx.MaxFieldLength),
		},
		{
			name:       "q one past the maximum length",
			query:      "?q=" + strings.Repeat("a", httpx.MaxFieldLength+1),
			wantStatus: http.StatusBadRequest,
			wantError:  qError,
		},
		{
			name:       "q at the maximum length in Devanagari",
			query:      "?q=" + url.QueryEscape(strings.Repeat("ब", httpx.MaxFieldLength)),
			wantStatus: http.StatusOK,
			wantQ:      strings.Repeat("ब", httpx.MaxFieldLength),
		},
		{
			name:       "q one past the maximum length in Devanagari",
			query:      "?q=" + url.QueryEscape(strings.Repeat("ब", httpx.MaxFieldLength+1)),
			wantStatus: http.StatusBadRequest,
			wantError:  qError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &apitest.FakeTripLister{}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips"+tt.query, nil)
			w := httptest.NewRecorder()
			HandleListTrips(fake).ServeHTTP(w, req)

			require.Equal(t, tt.wantStatus, w.Code)
			if tt.wantStatus != http.StatusOK {
				assert.Equal(t, tt.wantError, apitest.DecodeErrorResponse(t, w))
				assert.Empty(t, fake.Captured.Q)
				return
			}
			assert.Equal(t, tt.wantQ, fake.Captured.Q)
		})
	}
}

// TestHandleListTrips_Defaults verifies the default limit (50) and offset
// (0) are applied when the query params are omitted.
func TestHandleListTrips_Defaults(t *testing.T) {
	fake := &apitest.FakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 51, fake.Captured.Limit)
	assert.Equal(t, 0, fake.Captured.Offset)
}

// TestHandleListTrips_StoreError verifies a store error produces a 500 JSON
// error response.
func TestHandleListTrips_StoreError(t *testing.T) {
	fake := &apitest.FakeTripLister{Err: assert.AnError}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// TestHandleTripLocations_NotFound verifies ErrTripNotFound from
// GetTripSummary produces a 404.
func TestHandleTripLocations_NotFound(t *testing.T) {
	fake := &apitest.FakeTripTrailStore{TripErr: store.ErrTripNotFound}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/999/locations", nil)
	req.SetPathValue("id", "999")
	w := httptest.NewRecorder()
	HandleTripLocations(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestHandleTripLocations_NonNumericID verifies a non-numeric {id} path
// value produces a 404, same as an unknown numeric id.
func TestHandleTripLocations_NonNumericID(t *testing.T) {
	fake := &apitest.FakeTripTrailStore{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/not-a-number/locations", nil)
	req.SetPathValue("id", "not-a-number")
	w := httptest.NewRecorder()
	HandleTripLocations(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Zero(t, fake.Calls)
}

func TestHandleTripLocations_NonPositiveID(t *testing.T) {
	for _, id := range []string{"0", "-1"} {
		t.Run(id, func(t *testing.T) {
			fake := &apitest.FakeTripTrailStore{}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/"+id+"/locations", nil)
			req.SetPathValue("id", id)
			w := httptest.NewRecorder()
			HandleTripLocations(fake).ServeHTTP(w, req)
			assert.Equal(t, http.StatusNotFound, w.Code)
			assert.Equal(t, "trip not found", apitest.DecodeError(t, w))
			assert.Zero(t, fake.Calls, "store must not be asked for trip %q", id)
		})
	}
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
	fake := &apitest.FakeTripTrailStore{Trip: trip, Points: points}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5/locations", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	HandleTripLocations(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp struct {
		Trip   model.TripSummary `json:"trip"`
		Points []struct {
			ID         int64    `json:"id"`
			Latitude   float64  `json:"latitude"`
			Longitude  float64  `json:"longitude"`
			Bearing    *float64 `json:"bearing"`
			Speed      *float64 `json:"speed"`
			Accuracy   *float64 `json:"accuracy"`
			ReportedAt int64    `json:"reported_at"`
			ReceivedAt string   `json:"received_at"`
		} `json:"points"`
		Pagination struct {
			Limit      int    `json:"limit"`
			HasMore    bool   `json:"has_more"`
			NextCursor string `json:"next_cursor"`
			ServerTime int64  `json:"server_time"`
		} `json:"pagination"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, int64(5), resp.Trip.ID)
	assert.Equal(t, "bus-1", resp.Trip.VehicleID)
	assert.Equal(t, defaultTripTrailPageSize, resp.Pagination.Limit)
	assert.False(t, resp.Pagination.HasMore)
	assert.Empty(t, resp.Pagination.NextCursor)
	assert.Positive(t, resp.Pagination.ServerTime)
	assert.WithinDuration(t, time.Now(), time.Unix(resp.Pagination.ServerTime, 0), 5*time.Second)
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

// TestHandleTripLocations_PaginatesPoints verifies that the trip locations
// endpoint returns a bounded first page and an opaque cursor for the next page.
func TestHandleTripLocations_PaginatesPoints(t *testing.T) {
	trip := &model.TripSummary{ID: 5, VehicleID: "bus-1", Status: "completed"}
	points := make([]model.LocationPoint, 3)
	for i := range points {
		points[i] = model.LocationPoint{
			ID: int64(i + 1), Latitude: float64(i), Longitude: float64(i),
			Timestamp: int64(1752566400 + i), ReceivedAt: time.Unix(1752566405+int64(i), 0).UTC(),
		}
	}
	fake := &apitest.FakeTripTrailStore{Trip: trip, Points: points}

	firstReq := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5/locations?limit=2", nil)
	firstReq.SetPathValue("id", "5")
	first := httptest.NewRecorder()
	HandleTripLocations(fake).ServeHTTP(first, firstReq)
	require.Equal(t, http.StatusOK, first.Code)
	var firstResp tripTrailResponse
	require.NoError(t, json.NewDecoder(first.Body).Decode(&firstResp))
	require.Len(t, firstResp.Points, 2)
	assert.Equal(t, int64(1), firstResp.Points[0].ID)
	assert.Equal(t, int64(2), firstResp.Points[1].ID)
	assert.True(t, firstResp.Pagination.HasMore)
	assert.Positive(t, firstResp.Pagination.ServerTime)
	require.NotEmpty(t, firstResp.Pagination.NextCursor)

	secondReq := httptest.NewRequest(http.MethodGet,
		"/api/v1/admin/trips/5/locations?limit=2&cursor="+firstResp.Pagination.NextCursor, nil)
	secondReq.SetPathValue("id", "5")
	second := httptest.NewRecorder()
	HandleTripLocations(fake).ServeHTTP(second, secondReq)
	require.Equal(t, http.StatusOK, second.Code)
	var secondResp tripTrailResponse
	require.NoError(t, json.NewDecoder(second.Body).Decode(&secondResp))
	require.Len(t, secondResp.Points, 1)
	assert.Equal(t, int64(3), secondResp.Points[0].ID)
	assert.False(t, secondResp.Pagination.HasMore)
	assert.Positive(t, secondResp.Pagination.ServerTime)
	assert.Empty(t, secondResp.Pagination.NextCursor)
}

func TestHandleTripLocations_UpdatesFindBackfilledReports(t *testing.T) {
	trip := &model.TripSummary{ID: 5, VehicleID: "bus-1", Status: "active"}
	fake := &apitest.FakeTripTrailStore{Trip: trip, Points: []model.LocationPoint{
		{ID: 10, Timestamp: 1752566500, ReceivedAt: time.Unix(1752566505, 0).UTC()},
		// This point was recorded earlier, but inserted after point 10.
		{ID: 11, Timestamp: 1752566450, ReceivedAt: time.Unix(1752566510, 0).UTC()},
	}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5/locations?after_id=10&received_after=1752566400&limit=10", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	HandleTripLocations(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var resp tripTrailResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	require.Len(t, resp.Points, 1)
	assert.Equal(t, int64(11), resp.Points[0].ID)
	assert.Equal(t, int64(1752566450), resp.Points[0].ReportedAt, "older reported_at must still be returned")
	assert.Equal(t, int64(11), resp.Pagination.NextAfterID)
	assert.Equal(t, int64(10), fake.AfterID)
	assert.Equal(t, time.Unix(1752566400, 0).UTC(), fake.ReceivedAfter)
	assert.Positive(t, resp.Pagination.ServerTime)
}

func TestHandleTripLocations_RejectsInvalidPagination(t *testing.T) {
	for _, tc := range []struct {
		name  string
		query string
	}{
		{name: "zero limit", query: "?limit=0"},
		{name: "too large", query: "?limit=1001"},
		{name: "not a number", query: "?limit=many"},
		{name: "invalid cursor", query: "?cursor=not-valid!"},
		{name: "unsupported format", query: "?format=xml"},
		{name: "negative update cursor", query: "?after_id=-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &apitest.FakeTripTrailStore{Trip: &model.TripSummary{ID: 5}}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5/locations"+tc.query, nil)
			req.SetPathValue("id", "5")
			w := httptest.NewRecorder()
			HandleTripLocations(fake).ServeHTTP(w, req)
			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

// TestHandleTripLocations_StoreError verifies a GetTripSummary error other
// than ErrTripNotFound produces a 500.
func TestHandleTripLocations_StoreError(t *testing.T) {
	fake := &apitest.FakeTripTrailStore{TripErr: assert.AnError}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5/locations", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	HandleTripLocations(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// TestHandleTripLocations_LocationsStoreError verifies a ListTripLocations
// error produces a 500.
func TestHandleTripLocations_LocationsStoreError(t *testing.T) {
	fake := &apitest.FakeTripTrailStore{Trip: &model.TripSummary{ID: 5}, PointsErr: assert.AnError}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5/locations", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	HandleTripLocations(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// TestHandleListTrips_UserIDFilterPassthrough verifies user_id is parsed and
// forwarded to the store as TripFilter.UserID.
func TestHandleListTrips_UserIDFilterPassthrough(t *testing.T) {
	fake := &apitest.FakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?user_id=7", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	assert.Equal(t, int64(7), fake.Captured.UserID)
}

// TestHandleListTrips_NoUserIDMeansAllDrivers verifies an absent user_id
// leaves the filter at 0, which ListTrips treats as "no driver filter".
func TestHandleListTrips_NoUserIDMeansAllDrivers(t *testing.T) {
	fake := &apitest.FakeTripLister{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips", nil)
	w := httptest.NewRecorder()
	HandleListTrips(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	assert.Zero(t, fake.Captured.UserID)
}

// TestHandleListTrips_InvalidUserID verifies a present but unusable user_id is
// rejected rather than silently collapsing into the 0 "all drivers" sentinel,
// which would quietly return every trip instead of the caller's filter.
func TestHandleListTrips_InvalidUserID(t *testing.T) {
	for _, userID := range []string{"0", "-1", "abc", "1.5", ""} {
		t.Run("user_id="+userID, func(t *testing.T) {
			fake := &apitest.FakeTripLister{}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips?user_id="+userID, nil)
			w := httptest.NewRecorder()
			HandleListTrips(fake).ServeHTTP(w, req)

			if userID == "" {
				// An empty value is indistinguishable from an absent param.
				assert.Equal(t, http.StatusOK, w.Code)
				return
			}
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Zero(t, fake.Captured.UserID, "store must not be filtered on a rejected user_id")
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
	fake := &apitest.FakeTripTrailStore{Trip: trip}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	HandleGetTrip(fake).ServeHTTP(w, req)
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
	fake := &apitest.FakeTripTrailStore{Trip: &model.TripSummary{ID: 5, Status: "active"}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	HandleGetTrip(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var raw map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&raw))
	assert.NotContains(t, raw, "end_time")
}

// TestHandleGetTrip_NotFound verifies an unknown id produces a 404.
func TestHandleGetTrip_NotFound(t *testing.T) {
	fake := &apitest.FakeTripTrailStore{TripErr: store.ErrTripNotFound}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/999", nil)
	req.SetPathValue("id", "999")
	w := httptest.NewRecorder()
	HandleGetTrip(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestHandleGetTrip_NonNumericID verifies a non-numeric {id} produces a 404,
// matching HandleTripLocations rather than leaking a parse error.
func TestHandleGetTrip_NonNumericID(t *testing.T) {
	fake := &apitest.FakeTripTrailStore{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/not-a-number", nil)
	req.SetPathValue("id", "not-a-number")
	w := httptest.NewRecorder()
	HandleGetTrip(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Zero(t, fake.Calls)
}

func TestHandleGetTrip_NonPositiveID(t *testing.T) {
	for _, id := range []string{"0", "-1"} {
		t.Run(id, func(t *testing.T) {
			fake := &apitest.FakeTripTrailStore{}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/"+id, nil)
			req.SetPathValue("id", id)
			w := httptest.NewRecorder()
			HandleGetTrip(fake).ServeHTTP(w, req)
			assert.Equal(t, http.StatusNotFound, w.Code)
			assert.Equal(t, "trip not found", apitest.DecodeError(t, w))
			assert.Zero(t, fake.Calls, "store must not be asked for trip %q", id)
		})
	}
}

// TestHandleGetTrip_NilTripWithoutError verifies the defensive nil guard
// returns 404 instead of panicking on a (nil, nil) store result.
func TestHandleGetTrip_NilTripWithoutError(t *testing.T) {
	fake := &apitest.FakeTripTrailStore{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	HandleGetTrip(fake).ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestHandleGetTrip_StoreError verifies a store failure produces a 500 and
// does not leak the underlying error to the client.
func TestHandleGetTrip_StoreError(t *testing.T) {
	fake := &apitest.FakeTripTrailStore{TripErr: assert.AnError}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/trips/5", nil)
	req.SetPathValue("id", "5")
	w := httptest.NewRecorder()
	HandleGetTrip(fake).ServeHTTP(w, req)
	require.Equal(t, http.StatusInternalServerError, w.Code)

	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, "internal server error", resp["error"])
	assert.NotContains(t, resp["error"], assert.AnError.Error())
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
	fake := &apitest.FakeTripByIDEnder{Trip: &model.TripSummary{
		ID: 5, VehicleID: "bus-1", VehicleLabel: "Bus 1",
		UserID: 7, DriverName: "Asha", StartTime: time.Unix(1752566400, 0).UTC(),
		EndTime: &end, Status: "completed",
	}}

	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })

	w := httptest.NewRecorder()
	HandleAdminEndTrip(fake, apitest.NewTestTracker(t)).ServeHTTP(w, adminEndTripRequest("5"))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, int64(5), fake.ID)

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
			fake := &apitest.FakeTripByIDEnder{}
			w := httptest.NewRecorder()
			HandleAdminEndTrip(fake, apitest.NewTestTracker(t)).ServeHTTP(w, adminEndTripRequest(id))

			assert.Equal(t, http.StatusNotFound, w.Code)
			assert.Equal(t, "trip not found", apitest.DecodeError(t, w))
			assert.Zero(t, fake.Calls, "the store must not be asked to end trip %q", id)
		})
	}
}

func TestHandleAdminEndTrip_NoSuchTrip(t *testing.T) {
	fake := &apitest.FakeTripByIDEnder{Err: store.ErrTripNotFound}
	w := httptest.NewRecorder()
	HandleAdminEndTrip(fake, apitest.NewTestTracker(t)).ServeHTTP(w, adminEndTripRequest("999"))

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, "trip not found", apitest.DecodeError(t, w))
}

// TestHandleAdminEndTrip_AlreadyEnded verifies an ended trip is a 409, not a
// 404, so a client can tell "already done" from "wrong id".
func TestHandleAdminEndTrip_AlreadyEnded(t *testing.T) {
	fake := &apitest.FakeTripByIDEnder{Err: store.ErrTripNotActive}
	w := httptest.NewRecorder()
	HandleAdminEndTrip(fake, apitest.NewTestTracker(t)).ServeHTTP(w, adminEndTripRequest("5"))

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "trip is not active", apitest.DecodeError(t, w))
}

// TestHandleAdminEndTrip_StoreError verifies a store failure is a 500 that
// does not leak the underlying error to the client.
func TestHandleAdminEndTrip_StoreError(t *testing.T) {
	fake := &apitest.FakeTripByIDEnder{Err: errors.New("end trip by id: connection refused")}
	w := httptest.NewRecorder()
	HandleAdminEndTrip(fake, apitest.NewTestTracker(t)).ServeHTTP(w, adminEndTripRequest("5"))

	require.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "connection refused")
	assert.Equal(t, "internal server error", apitest.DecodeError(t, w))
}

// TestHandleAdminEndTrip_RemovesFromFeed verifies the ended trip's vehicle
// leaves the feed now rather than when its last report goes stale, and no
// other vehicle goes with it.
func TestHandleAdminEndTrip_RemovesFromFeed(t *testing.T) {
	tracker := apitest.NewTestTracker(t, "bus-1", "bus-2")
	fake := &apitest.FakeTripByIDEnder{Trip: &model.TripSummary{ID: 5, VehicleID: "bus-1", UserID: 7, Status: "completed"}}

	w := httptest.NewRecorder()
	HandleAdminEndTrip(fake, tracker).ServeHTTP(w, adminEndTripRequest("5"))

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, []string{"bus-2"}, apitest.FeedVehicleIDs(tracker))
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
			tracker := apitest.NewTestTracker(t, "bus-1")
			w := httptest.NewRecorder()
			HandleAdminEndTrip(&apitest.FakeTripByIDEnder{Err: tc.err}, tracker).ServeHTTP(w, adminEndTripRequest("5"))

			require.Equal(t, tc.wantStatus, w.Code)
			assert.Equal(t, []string{"bus-1"}, apitest.FeedVehicleIDs(tracker))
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

func TestHandleLiveVehicles_OnlyLatestReportSuppliesOccupancy(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	now := time.Now().Unix()
	report := func(ts int64, status *string) {
		tracker.Update(&model.LocationReport{
			VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: ts, OccupancyStatus: status,
		})
	}
	full := "FULL"
	report(now, &full)
	handler := HandleLiveVehicles(tracker, &fakeVehicleLister{}, &apitest.FakeActiveTrips{})

	field := func() json.RawMessage {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil))
		require.Equal(t, http.StatusOK, w.Code)
		var payload struct {
			Vehicles []map[string]json.RawMessage `json:"vehicles"`
		}
		require.NoError(t, json.NewDecoder(w.Body).Decode(&payload))
		require.Len(t, payload.Vehicles, 1)
		return payload.Vehicles[0]["occupancy_status"]
	}
	assert.Equal(t, json.RawMessage(`"FULL"`), field())
	report(now+1, nil)
	assert.Equal(t, json.RawMessage("null"), field())
}
