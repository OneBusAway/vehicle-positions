package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/feeds/feedstest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func postLocation(handler http.HandlerFunc, loc model.LocationReport) *httptest.ResponseRecorder {
	body, _ := json.Marshal(loc)
	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func postLocationWithBody(handler http.HandlerFunc, body []byte, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	ctx := context.WithValue(req.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "driver-1"})
	w := httptest.NewRecorder()
	handler(w, req.WithContext(ctx))
	return w
}

func getFeed(handler http.HandlerFunc, query string) *httptest.ResponseRecorder {
	url := "/gtfs-rt/vehicle-positions"
	if query != "" {
		url += "?" + query
	}
	req := httptest.NewRequest("GET", url, nil)
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

// servedFeed is the feed HandleGetFeed serves for tracker's vehicles, decoded
// as a consumer reads it.
func servedFeed(t *testing.T, tracker *tracking.Tracker) *gtfsrt.FeedMessage {
	t.Helper()
	w := getFeed(feeds.HandleGetFeed(tracker, RiderOff{}), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var feed gtfsrt.FeedMessage
	require.NoError(t, proto.Unmarshal(w.Body.Bytes(), &feed))
	return &feed
}

func TestGetFeed_Protobuf(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})

	handler := feeds.HandleGetFeed(tracker, RiderOff{})
	w := getFeed(handler, "")

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/x-protobuf", w.Header().Get("Content-Type"))

	var feed gtfsrt.FeedMessage
	err := proto.Unmarshal(w.Body.Bytes(), &feed)
	require.NoError(t, err)
	require.Len(t, feed.Entity, 1)
	assert.Equal(t, "bus-1", feed.Entity[0].GetId())
}

func TestGetFeed_JSON(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})

	handler := feeds.HandleGetFeed(tracker, RiderOff{})
	w := getFeed(handler, "format=json")

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))

	var feed gtfsrt.FeedMessage
	err := protojson.Unmarshal(w.Body.Bytes(), &feed)
	require.NoError(t, err)
	require.Len(t, feed.Entity, 1)
}

func TestGetFeed_Empty(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)

	handler := feeds.HandleGetFeed(tracker, RiderOff{})
	w := getFeed(handler, "")

	assert.Equal(t, http.StatusOK, w.Code)

	var feed gtfsrt.FeedMessage
	err := proto.Unmarshal(w.Body.Bytes(), &feed)
	require.NoError(t, err)
	assert.Empty(t, feed.Entity)
}

func TestGetFeed_StaleExcluded(t *testing.T) {
	tracker := tracking.NewTracker(1 * time.Millisecond)
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})

	handler := feeds.HandleGetFeed(tracker, RiderOff{})
	assert.Eventually(t, func() bool {
		w := getFeed(handler, "")
		var feed gtfsrt.FeedMessage
		if err := proto.Unmarshal(w.Body.Bytes(), &feed); err != nil {
			return false
		}
		return len(feed.Entity) == 0
	}, 100*time.Millisecond, 2*time.Millisecond, "stale vehicle should be excluded from feed")
}

func TestHandlePostLocation_Validation(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	// Each row gets its own driver ID in claims so validation cases don't exhaust
	// the per-driver rate limit before reaching body validation.
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	tests := []struct {
		name       string
		loc        model.LocationReport
		wantStatus int
		want       string
	}{
		{
			name:       "missing vehicle_id",
			loc:        model.LocationReport{Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "vehicle_id is required",
		},
		{
			name:       "latitude too high",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 91, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "latitude must be between -90 and 90",
		},
		{
			name:       "latitude too low",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: -91, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "latitude must be between -90 and 90",
		},
		{
			name:       "longitude too high",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 181, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "longitude must be between -180 and 180",
		},
		{
			name:       "reject null coordinates (0,0)",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 0, Longitude: 0, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "latitude and longitude cannot both be zero (likely GPS error)",
		},
		{
			name:       "zero timestamp",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: 0},
			wantStatus: http.StatusBadRequest,
			want:       "timestamp must be positive",
		},
		{
			name:       "vehicle_id too long",
			loc:        model.LocationReport{VehicleID: "abcdefghijklmnopqrstuvwxyz-abcdefghijklmnopqrstuvwxyz", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "vehicle_id must be at most 50 characters",
		},
		{
			name:       "vehicle_id with spaces",
			loc:        model.LocationReport{VehicleID: "bus 1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "vehicle_id must contain only alphanumeric characters, dots, hyphens, and underscores",
		},
		{
			name:       "vehicle_id with special characters",
			loc:        model.LocationReport{VehicleID: "bus@1!", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "vehicle_id must contain only alphanumeric characters, dots, hyphens, and underscores",
		},
		{
			name:       "timestamp too far in past",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: 100},
			wantStatus: http.StatusBadRequest,
			want:       "timestamp must be within 5 minutes of server time",
		},
		{
			name:       "timestamp too far in future",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix() + 600},
			wantStatus: http.StatusBadRequest,
			want:       "timestamp must be within 5 minutes of server time",
		},
		{
			name:       "bearing negative",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Bearing: float64ptr(-1), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "bearing must be between 0 and 360 (inclusive)",
		},
		{
			name:       "bearing too high",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Bearing: float64ptr(361), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "bearing must be between 0 and 360 (inclusive)",
		},
		{
			name:       "speed negative",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Speed: float64ptr(-5), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "speed must be non-negative",
		},
		{
			name:       "bearing just below zero",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Bearing: float64ptr(-0.001), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "bearing must be between 0 and 360 (inclusive)",
		},
		{
			name:       "bearing just above 360",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Bearing: float64ptr(360.001), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "bearing must be between 0 and 360 (inclusive)",
		},
		{
			name:       "speed just below zero",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Speed: float64ptr(-0.001), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "speed must be non-negative",
		},
		{
			name:       "route_id too long",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: strings.Repeat("r", 101)},
			wantStatus: http.StatusBadRequest,
			want:       "route_id must be at most 100 characters",
		},
		{
			name:       "trip_id too long",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), TripID: strings.Repeat("t", 101)},
			wantStatus: http.StatusBadRequest,
			want:       "trip_id must be at most 100 characters",
		},
		{
			name:       "route_id too long in Devanagari",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: strings.Repeat("ब", 101)},
			wantStatus: http.StatusBadRequest,
			want:       "route_id must be at most 100 characters",
		},
		{
			name:       "ids as long as they may be in Devanagari",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: strings.Repeat("ब", 100), TripID: strings.Repeat("ब", 100)},
			wantStatus: http.StatusCreated,
		},
		{
			name:       "trip_id too long in Devanagari",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), TripID: strings.Repeat("ब", 101)},
			wantStatus: http.StatusBadRequest,
			want:       "trip_id must be at most 100 characters",
		},
		{
			name:       "start_date wrong shape",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: "5", StartDate: "2026-09-06"},
			wantStatus: http.StatusBadRequest,
			want:       "start_date must be YYYYMMDD",
		},
		{
			name:       "start_date not a date",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: "5", StartDate: "20261399"},
			wantStatus: http.StatusBadRequest,
			want:       "start_date must be a valid YYYYMMDD date",
		},
		{
			name:       "start_date without trip or route",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), StartDate: "20260906"},
			wantStatus: http.StatusBadRequest,
			want:       "start_date requires trip_id or route_id",
		},
		{
			name:       "route_id and start_date accepted",
			loc:        model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: "5", StartDate: "20260906"},
			wantStatus: http.StatusCreated,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := postLocationWithClaims(handler, tc.loc, jwt.MapClaims{"sub": "driver-" + tc.name})

			assert.Equal(t, tc.wantStatus, w.Code, w.Body.String())

			if tc.want == "" {
				return
			}
			var resp map[string]string
			err := json.NewDecoder(w.Body).Decode(&resp)
			require.NoError(t, err)
			assert.Contains(t, resp["error"], tc.want)
		})
	}
}

func TestHandlePostLocation_TripFieldsReachTracker(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	loc := model.LocationReport{
		VehicleID: "bus-1",
		TripID:    "trip-0830",
		RouteID:   "5",
		StartDate: "20260906",
		Latitude:  -1.29,
		Longitude: 36.82,
		Timestamp: time.Now().Unix(),
	}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "driver-1"})

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, "trip-0830", active[0].TripID)
	assert.Equal(t, "5", active[0].RouteID)
	assert.Equal(t, "20260906", active[0].StartDate)
}

func TestHandlePostLocation_TrimsTripFields(t *testing.T) {
	newHandler := func(t *testing.T) (http.HandlerFunc, *tracking.Tracker) {
		tracker := tracking.NewTracker(5 * time.Minute)
		t.Cleanup(tracker.Stop)
		return HandlePostLocation(&apitest.MockStore{}, tracker, auth.NewVehicleRateLimiter()), tracker
	}
	claims := jwt.MapClaims{"sub": "driver-1"}

	t.Run("surrounding whitespace is trimmed before the tracker sees it", func(t *testing.T) {
		handler, tracker := newHandler(t)
		w := postLocationWithClaims(handler, model.LocationReport{
			VehicleID: "bus-1", TripID: "  trip-0830 ", RouteID: " 5\t", StartDate: "20260906",
			Latitude: -1.29, Longitude: 36.82, Timestamp: time.Now().Unix(),
		}, claims)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		active := tracker.ActiveVehicles()
		require.Len(t, active, 1)
		assert.Equal(t, "trip-0830", active[0].TripID)
		assert.Equal(t, "5", active[0].RouteID)
	})

	t.Run("whitespace-only ids publish no TripDescriptor", func(t *testing.T) {
		handler, tracker := newHandler(t)
		w := postLocationWithClaims(handler, model.LocationReport{
			VehicleID: "bus-1", TripID: " ", RouteID: "   ",
			Latitude: -1.29, Longitude: 36.82, Timestamp: time.Now().Unix(),
		}, claims)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		feed := servedFeed(t, tracker)
		require.Len(t, feed.Entity, 1)
		assert.Nil(t, feed.Entity[0].Vehicle.Trip)
	})

	t.Run("start_date with whitespace-only ids is rejected", func(t *testing.T) {
		handler, _ := newHandler(t)
		w := postLocationWithClaims(handler, model.LocationReport{
			VehicleID: "bus-1", RouteID: "  ", StartDate: "20260906",
			Latitude: -1.29, Longitude: 36.82, Timestamp: time.Now().Unix(),
		}, claims)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "start_date requires trip_id or route_id")
	})
}

func TestHandleAdminStatus_Empty(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	handler := HandleAdminStatus(tracker, time.Now())
	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))

	var resp adminStatusResponse
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)

	assert.Equal(t, "ok", resp.Status)
	assert.Equal(t, 0, resp.ActiveVehicles)
	assert.Equal(t, 0, resp.TotalVehiclesTracked)
	assert.Nil(t, resp.LastUpdate)
}

func TestHandleAdminStatus_WithVehicles(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})
	tracker.Update(&model.LocationReport{VehicleID: "bus-2", Latitude: 3, Longitude: 4, Timestamp: time.Now().Unix()})

	handler := HandleAdminStatus(tracker, time.Now())
	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp adminStatusResponse
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)

	assert.Equal(t, "ok", resp.Status)
	assert.Equal(t, 2, resp.ActiveVehicles)
	assert.Equal(t, 2, resp.TotalVehiclesTracked)
	require.NotNil(t, resp.LastUpdate)
	assert.False(t, resp.LastUpdate.IsZero())
}

func TestHandleAdminStatus_Uptime(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	startTime := time.Now().Add(-10 * time.Second)
	handler := HandleAdminStatus(tracker, startTime)
	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	var resp adminStatusResponse
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)

	assert.GreaterOrEqual(t, resp.UptimeSeconds, int64(10))
}

func TestHandleAdminStatus_ZeroVehiclesNotNull(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	handler := HandleAdminStatus(tracker, time.Now())
	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	var raw map[string]any
	err := json.NewDecoder(w.Body).Decode(&raw)
	require.NoError(t, err)

	assert.Equal(t, float64(0), raw["active_vehicles"])
	assert.Equal(t, float64(0), raw["total_vehicles_tracked"])
}

func TestHandlePostLocation_ValidVehicleIDBoundary(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	// Exactly 50 chars with hyphens and underscores
	loc := model.LocationReport{VehicleID: "abcdefghij-klmnopqrst_uvwxyz-1234567890_abcdefghij", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	require.Len(t, loc.VehicleID, 50)
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "driver-1"})

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.True(t, mStore.Saved)
}

type mockHealthChecker struct {
	err error
}

func (m mockHealthChecker) Ping(ctx context.Context) error {
	return m.err
}

func postLocationWithClaims(handler http.HandlerFunc, loc model.LocationReport, claims jwt.MapClaims) *httptest.ResponseRecorder {
	body, _ := json.Marshal(loc)
	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), auth.ClaimsKey, claims)
	w := httptest.NewRecorder()
	handler(w, req.WithContext(ctx))
	return w
}

func TestHandlePostLocation_HappyPath(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "driver-1"})

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.True(t, mStore.Saved, "location should be saved to store")
	assert.Len(t, tracker.ActiveVehicles(), 1, "tracker should be updated")
}

func TestHandleReadiness_OK(t *testing.T) {
	handler := HandleReadiness(mockHealthChecker{})
	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()

	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))

	var resp readinessResponse
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Status)
}

func TestHandleReadiness_DBUnavailable(t *testing.T) {
	handler := HandleReadiness(mockHealthChecker{err: fmt.Errorf("db down")})
	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()

	handler(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))

	var resp readinessResponse
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "degraded", resp.Status)
}

func TestHandlePostLocation_StoreFailure(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	mStore := &apitest.MockStore{Err: fmt.Errorf("database down")}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "driver-1"})

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Len(t, tracker.ActiveVehicles(), 0, "tracker should NOT be updated on DB failure")
}

func TestHandlePostLocation_AuthorizationRejected(t *testing.T) {
	tests := []struct {
		name    string
		authErr error
		status  int
		message string
	}{
		{"not assigned", store.ErrNotAssigned, http.StatusForbidden, "driver is not assigned to this vehicle"},
		{"vehicle inactive", store.ErrVehicleInactive, http.StatusForbidden, "vehicle is inactive"},
		{"no active trip", store.ErrNoActiveTrip, http.StatusConflict, "driver has no active trip on this vehicle"},
		{"trip mismatch", store.ErrTripMismatch, http.StatusConflict, "trip_id or route_id does not match the driver's active trip"},
		{"store error", fmt.Errorf("database down"), http.StatusInternalServerError, "failed to authorize location"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := tracking.NewTracker(5 * time.Minute)
			mStore := &apitest.MockStore{AuthErr: tc.authErr}
			handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

			loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
			w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "42"})

			assert.Equal(t, tc.status, w.Code)
			var resp map[string]string
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
			assert.Equal(t, tc.message, resp["error"])
			assert.False(t, mStore.Saved, "a rejected report must not be saved")
			assert.Len(t, tracker.ActiveVehicles(), 0, "a rejected report must not reach the feed")
		})
	}
}

func TestHandlePostLocation_InvalidJSON(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	handler := HandlePostLocation(nil, tracker, auth.NewVehicleRateLimiter())

	w := postLocationWithBody(handler, []byte("{bad json"), "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "invalid JSON")
}

// A body past the 1 MiB cap answers 413, as every other JSON endpoint does,
// not 400 "invalid JSON".
func TestHandlePostLocation_BodyTooLarge(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	handler := HandlePostLocation(nil, tracker, auth.NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"` + strings.Repeat("a", 1<<20) + `","latitude":1,"longitude":2,"timestamp":100}`)
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Equal(t, "request body too large", apitest.DecodeErrorResponse(t, w))
}

// A report that fits, followed by space that takes the body past the cap, is
// still too large: 413, not the 400 of the trailing-data check (#937).
func TestHandlePostLocation_TrailingBytesPastTheCap(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	handler := HandlePostLocation(nil, tracker, auth.NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":100}` + strings.Repeat(" ", 1<<20))
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Equal(t, "request body too large", apitest.DecodeErrorResponse(t, w))
}

func TestHandlePostLocation_ContentTypeRequired(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	handler := HandlePostLocation(nil, tracker, auth.NewVehicleRateLimiter())
	body := []byte(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":100}`)

	w := postLocationWithBody(handler, body, "")
	assert.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "Content-Type must be application/json")

	w = postLocationWithBody(handler, body, "text/plain")
	assert.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	err = json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "Content-Type must be application/json")
}

func TestHandlePostLocation_ContentTypeWithCharsetAccepted(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":%d}`, time.Now().Unix()))
	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	ctx := context.WithValue(req.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "driver-1"})
	w := httptest.NewRecorder()
	handler(w, req.WithContext(ctx))

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.True(t, mStore.Saved, "location should be saved for valid application/json content type")
}

func TestHandlePostLocation_UnknownFieldRejected(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	handler := HandlePostLocation(nil, tracker, auth.NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":100,"extra":"x"}`)
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "unknown field")
}

func TestHandlePostLocation_TrailingJSONRejected(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	handler := HandlePostLocation(nil, tracker, auth.NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":100}{"x":1}`)
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "single JSON object")
}

func TestHandlePostLocation_TrailingEmptyJSONObjectRejected(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	handler := HandlePostLocation(nil, tracker, auth.NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":100}{}`)
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "single JSON object")
}

func TestHandlePostLocation_TrailingGarbageRejected(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	handler := HandlePostLocation(nil, tracker, auth.NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":100}GARBAGE`)
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "invalid JSON:")
}

func TestHandlePostLocation_TrailingWhitespaceAccepted(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf("{\"vehicle_id\":\"bus-1\",\"latitude\":1,\"longitude\":2,\"timestamp\":%d}   \n", time.Now().Unix()))
	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "driver-1"})
	w := httptest.NewRecorder()
	handler(w, req.WithContext(ctx))

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.True(t, mStore.Saved, "location should be saved when only trailing whitespace exists")
}

func TestHandlePostLocation_DriverIDExtractedFromClaims(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	claims := jwt.MapClaims{"sub": "42", "email": "driver@test.com", "role": "driver"}

	w := postLocationWithClaims(handler, loc, claims)

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, "42", mStore.LastDriverID, "driver_id must be populated from JWT sub claim")
}

// TestHandlePostLocation_MissingJWTContext replaces the old
// TestHandlePostLocation_DriverIDEmptyWithoutJWTContext.
// Missing claims now means auth.RequireAuth middleware did not run — a server
// misconfiguration — so the handler must return 500 and must not save.
func TestHandlePostLocation_MissingJWTContext(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocation(handler, loc)

	assert.Equal(t, http.StatusInternalServerError, w.Code, "missing JWT context must return 500, not silently proceed")
	assert.False(t, mStore.Saved, "location must not be saved when JWT context is absent")

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "internal server error", resp["error"])
}

// TestHandlePostLocation_MissingSubClaim verifies that a JWT with no "sub"
// returns 401 rather than proceeding with an empty driver_id.
func TestHandlePostLocation_MissingSubClaim(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"email": "driver@test.com"})

	assert.Equal(t, http.StatusUnauthorized, w.Code, "missing sub claim must return 401")
	assert.False(t, mStore.Saved, "location must not be saved when sub claim is absent")

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "missing subject")
}

// TestHandlePostLocation_EmptySubClaim verifies that a JWT with sub == ""
// returns 401 rather than saving a location with an empty driver_id.
func TestHandlePostLocation_EmptySubClaim(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": ""})

	assert.Equal(t, http.StatusUnauthorized, w.Code, "empty sub claim must return 401")
	assert.False(t, mStore.Saved, "location must not be saved when sub claim is empty")
}

func TestHandlePostLocation_DriverIDNotAcceptedFromClient(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":%d,"driver_id":"spoofed"}`, time.Now().Unix()))
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code, "driver_id in JSON body must be rejected as unknown field")
}

func TestHandlePostLocation_VehicleLabelNotAcceptedFromClient(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":%d,"VehicleLabel":"Spoofed"}`, time.Now().Unix()))
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "unknown field", "the label is the admin's, so a driver must not be able to set it")
	assert.False(t, mStore.Saved)
}

// TestPostLocation_VehicleLabelReachesFeed drives the real store. The label an
// admin gives a vehicle is published as vehicle.label, as in the README's feed
// example, and a rename reaches the feed with the vehicle's next accepted
// report: the feed reads the label off the tracker, not the database.
func TestPostLocation_VehicleLabelReachesFeed(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	driver := storetest.SetupTripUser(t, store, "Label Driver", "label-feed@test.com", "vehicle-042", "Bus 42")
	_, err := store.StartTrip(ctx, driver, "vehicle-042", "5", "t_5_0830")
	require.NoError(t, err)

	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	rl := auth.NewKeyedRateLimiter(time.Millisecond, 10, false)
	defer rl.Stop()
	post := HandlePostLocation(store, tracker, rl)
	claims := jwt.MapClaims{"sub": strconv.FormatInt(driver, 10)}
	now := time.Now().Unix()
	report := func(ts int64) {
		t.Helper()
		w := postLocationWithClaims(post, model.LocationReport{VehicleID: "vehicle-042", Latitude: -1.2921, Longitude: 36.8219, Timestamp: ts}, claims)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	feedLabel := func() *string {
		t.Helper()
		feed := servedFeed(t, tracker)
		require.Len(t, feed.Entity, 1)
		require.Empty(t, feedstest.ValidateFeedCompliance(t, feed))
		return feed.Entity[0].Vehicle.Vehicle.Label
	}

	report(now - 2)
	assert.Equal(t, proto.String("Bus 42"), feedLabel())

	_, err = store.UpsertVehicle(ctx, "vehicle-042", "Bus 42A", "")
	require.NoError(t, err)
	assert.Equal(t, proto.String("Bus 42"), feedLabel(), "a rename waits for the vehicle's next report")
	report(now - 1)
	assert.Equal(t, proto.String("Bus 42A"), feedLabel(), "the next report carries the rename")

	_, err = store.UpsertVehicle(ctx, "vehicle-042", "", "")
	require.NoError(t, err)
	report(now)
	assert.Nil(t, feedLabel(), "a cleared label leaves vehicle.label unset, not empty")
}

// TestHandlePostLocation_RateLimitBlocksARequestBeyondTheBurst uses
// postLocationWithClaims because the rate limiter is keyed on driver_id from
// JWT sub, not vehicle_id. The burst lets one early report through, so the
// third request is the one refused.
func TestHandlePostLocation_RateLimitBlocksARequestBeyondTheBurst(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	rl := auth.NewVehicleRateLimiter()
	handler := HandlePostLocation(mStore, tracker, rl)

	loc := model.LocationReport{VehicleID: "bus-rl", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	claims := jwt.MapClaims{"sub": "driver-rl"}

	w1 := postLocationWithClaims(handler, loc, claims)
	assert.Equal(t, http.StatusCreated, w1.Code, "first request must succeed")

	w2 := postLocationWithClaims(handler, loc, claims)
	assert.Equal(t, http.StatusCreated, w2.Code, "the burst absorbs one report that arrives early")

	w3 := postLocationWithClaims(handler, loc, claims)
	assert.Equal(t, http.StatusTooManyRequests, w3.Code, "a request beyond the burst must be rate limited")
	assert.Equal(t, "5", w3.Header().Get("Retry-After"), "the next report is let through five seconds on")

	var resp map[string]string
	err := json.NewDecoder(w3.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "rate limit exceeded")
}

// TestHandlePostLocation_RateLimitNotSavedOnExcess uses postLocationWithClaims
// because the rate limiter is now keyed on driver_id from JWT sub, not vehicle_id.
func TestHandlePostLocation_RateLimitNotSavedOnExcess(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	rl := auth.NewVehicleRateLimiter()
	handler := HandlePostLocation(mStore, tracker, rl)

	loc := model.LocationReport{VehicleID: "bus-flood", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	claims := jwt.MapClaims{"sub": "driver-flood"}

	postLocationWithClaims(handler, loc, claims)
	postLocationWithClaims(handler, loc, claims)
	mStore.SaveCount = 0

	postLocationWithClaims(handler, loc, claims)
	assert.Equal(t, 0, mStore.SaveCount, "rate-limited request must not reach the store")
}

// TestHandlePostLocation_RateLimitDifferentVehiclesAreIndependent uses
// postLocationWithClaims because rate limiting is now per driver_id, not vehicle_id.
func TestHandlePostLocation_RateLimitDifferentVehiclesAreIndependent(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	rl := auth.NewVehicleRateLimiter()
	handler := HandlePostLocation(mStore, tracker, rl)

	now := time.Now().Unix()
	locA := model.LocationReport{VehicleID: "bus-A", Latitude: 1, Longitude: 2, Timestamp: now}
	locB := model.LocationReport{VehicleID: "bus-B", Latitude: 1, Longitude: 2, Timestamp: now}
	claimsA := jwt.MapClaims{"sub": "driver-A"}
	claimsB := jwt.MapClaims{"sub": "driver-B"}

	// The limiter lets a driver's first two reports through at once.
	for range 2 {
		assert.Equal(t, http.StatusCreated, postLocationWithClaims(handler, locA, claimsA).Code)
		assert.Equal(t, http.StatusCreated, postLocationWithClaims(handler, locB, claimsB).Code)
	}

	assert.Equal(t, http.StatusTooManyRequests, postLocationWithClaims(handler, locA, claimsA).Code)
	assert.Equal(t, http.StatusTooManyRequests, postLocationWithClaims(handler, locB, claimsB).Code)
}

func TestHandlePostLocation_RateLimitsBeforeDecodingBody(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	rl := auth.NewVehicleRateLimiter()
	handler := HandlePostLocation(mStore, tracker, rl)

	loc := model.LocationReport{VehicleID: "bus-rl", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	claims := jwt.MapClaims{"sub": "driver-rl"}

	// Consume the rate limit burst (burst of 2).
	require.Equal(t, http.StatusCreated, postLocationWithClaims(handler, loc, claims).Code)
	require.Equal(t, http.StatusCreated, postLocationWithClaims(handler, loc, claims).Code)

	// A third request is rate-limited; verify body is never read or decoded.
	body := &unreadBodyReader{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", body)
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), auth.ClaimsKey, claims)
	w := httptest.NewRecorder()
	handler(w, req.WithContext(ctx))

	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "5", w.Header().Get("Retry-After"))
	assert.False(t, body.readCalled, "rate-limited request must not read or decode request body")
}

func TestHandlePostLocation_RateLimitedReturns429OnInvalidPayload(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &apitest.MockStore{}
	rl := auth.NewVehicleRateLimiter()
	handler := HandlePostLocation(mStore, tracker, rl)

	loc := model.LocationReport{VehicleID: "bus-rl", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	claims := jwt.MapClaims{"sub": "driver-rl"}

	// Consume the rate limit burst.
	require.Equal(t, http.StatusCreated, postLocationWithClaims(handler, loc, claims).Code)
	require.Equal(t, http.StatusCreated, postLocationWithClaims(handler, loc, claims).Code)

	// An over-limit caller sending invalid JSON must get 429, not 400.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", bytes.NewReader([]byte("{malformed json")))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), auth.ClaimsKey, claims)
	w := httptest.NewRecorder()
	handler(w, req.WithContext(ctx))

	assert.Equal(t, http.StatusTooManyRequests, w.Code, "rate-limited request with invalid JSON must return 429")

	// An over-limit caller failing validation (e.g. invalid latitude) must get 429, not 400.
	badLoc := model.LocationReport{VehicleID: "bus-rl", Latitude: 999, Longitude: 2, Timestamp: time.Now().Unix()}
	w2 := postLocationWithClaims(handler, badLoc, claims)
	assert.Equal(t, http.StatusTooManyRequests, w2.Code, "rate-limited request with invalid fields must return 429")
}

func TestHandlePostLocation_ExplicitZeroOptionalFieldsPreserved(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf(`{
		"vehicle_id":"bus-1",
		"latitude":1,
		"longitude":2,
		"bearing":0,
		"speed":0,
		"accuracy":0,
		"timestamp":%d
	}`, time.Now().Unix()))

	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "driver-zero"})
	w := httptest.NewRecorder()

	handler(w, req.WithContext(ctx))

	assert.Equal(t, http.StatusCreated, w.Code)

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)

	require.NotNil(t, active[0].Bearing)
	assert.Equal(t, 0.0, *active[0].Bearing)

	require.NotNil(t, active[0].Speed)
	assert.Equal(t, 0.0, *active[0].Speed)

	require.NotNil(t, active[0].Accuracy)
	assert.Equal(t, 0.0, *active[0].Accuracy)
}

func TestHandlePostLocation_MissingOptionalFieldsRemainNil(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf(`{
		"vehicle_id":"bus-1",
		"latitude":1,
		"longitude":2,
		"timestamp":%d
	}`, time.Now().Unix()))

	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "driver-nil"})
	w := httptest.NewRecorder()

	handler(w, req.WithContext(ctx))

	assert.Equal(t, http.StatusCreated, w.Code)

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Nil(t, active[0].Bearing)
	assert.Nil(t, active[0].Speed)
	assert.Nil(t, active[0].Accuracy)
}

func TestHandlePostLocation_BearingSpeedBoundaries(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	tests := []struct {
		name string
		sub  string
		loc  model.LocationReport
	}{
		{"bearing exactly 0 (north)", "driver-bearing-0", model.LocationReport{
			VehicleID: "bus-1", Latitude: 1, Longitude: 2,
			Bearing: float64ptr(0), Timestamp: time.Now().Unix()}},
		{"bearing exactly 360", "driver-bearing-360", model.LocationReport{
			VehicleID: "bus-2", Latitude: 1, Longitude: 2,
			Bearing: float64ptr(360), Timestamp: time.Now().Unix()}},
		{"bearing 359.99", "driver-bearing-359", model.LocationReport{
			VehicleID: "bus-3", Latitude: 1, Longitude: 2,
			Bearing: float64ptr(359.99), Timestamp: time.Now().Unix()}},
		{"speed exactly 0 (stationary)", "driver-speed-0", model.LocationReport{
			VehicleID: "bus-4", Latitude: 1, Longitude: 2,
			Speed: float64ptr(0), Timestamp: time.Now().Unix()}},
		{"nil bearing (not provided)", "driver-bearing-nil", model.LocationReport{
			VehicleID: "bus-5", Latitude: 1, Longitude: 2,
			Timestamp: time.Now().Unix()}},
		{"nil speed (not provided)", "driver-speed-nil", model.LocationReport{
			VehicleID: "bus-6", Latitude: 1, Longitude: 2,
			Timestamp: time.Now().Unix()}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mStore := &apitest.MockStore{}
			handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())
			w := postLocationWithClaims(handler, tc.loc, jwt.MapClaims{"sub": tc.sub})
			assert.Equal(t, http.StatusCreated, w.Code, "boundary value should be accepted")
			assert.True(t, mStore.Saved, "boundary value should have been saved")
		})
	}
}

// raceStore deactivates the vehicle (as the admin endpoint does: Tracker.Remove
// after its write) while the report is being authorized.
type raceStore struct {
	apitest.MockStore
	tracker *tracking.Tracker
}

func (s *raceStore) AuthorizeLocation(_ context.Context, loc *model.LocationReport) error {
	s.tracker.Remove(loc.VehicleID)
	return nil
}

// TestHandlePostLocation_DeactivationDuringReportKeepsVehicleOut is the race
// a review found: authorization passes, the vehicle is deactivated, and the
// report must not then put the vehicle back in the feed.
func TestHandlePostLocation_DeactivationDuringReportKeepsVehicleOut(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	store := &raceStore{tracker: tracker}
	handler := HandlePostLocation(store, tracker, auth.NewVehicleRateLimiter())

	loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "42"})

	assert.Equal(t, http.StatusCreated, w.Code, "the report is still stored")
	assert.True(t, store.Saved)
	assert.Empty(t, tracker.ActiveVehicles(), "but the deactivated vehicle stays out of the feed")
}

// TestHandlePostLocation_TypeMismatchSanitized: a field of the wrong type is
// reported without the server's Go struct name, as every other JSON endpoint
// reports it.
func TestHandlePostLocation_TypeMismatchSanitized(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	handler := HandlePostLocation(&apitest.MockStore{}, tracker, auth.NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"bus-1","latitude":"north","longitude":2,"timestamp":100}`)
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Contains(t, resp["error"], `invalid JSON: field "latitude" has invalid type`)
	assert.NotContains(t, resp["error"], "Go struct field")
	assert.NotContains(t, resp["error"], "LocationReport")
}

// TestHandlePostLocation_CoarseFixIgnored: a fix coarser than
// model.MaxAccuracy is answered and dropped, neither stored nor published.
func TestHandlePostLocation_CoarseFixIgnored(t *testing.T) {
	tests := []struct {
		name     string
		accuracy *float64
		kept     bool
	}{
		{"no accuracy given", nil, true},
		{"a satellite fix", float64ptr(8), true},
		{"at the limit", float64ptr(model.MaxAccuracy), true},
		{"just past the limit", float64ptr(model.MaxAccuracy + 0.5), false},
		{"a cell tower's", float64ptr(600), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := tracking.NewTracker(5 * time.Minute)
			mStore := &apitest.MockStore{}
			handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

			loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Accuracy: tc.accuracy, Timestamp: time.Now().Unix()}
			w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "driver-1"})

			var resp map[string]string
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
			if tc.kept {
				assert.Equal(t, http.StatusCreated, w.Code)
				assert.Equal(t, "ok", resp["status"])
				assert.Equal(t, 1, mStore.SaveCount)
				assert.Len(t, tracker.ActiveVehicles(), 1)
				return
			}
			assert.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, "ignored", resp["status"])
			assert.Zero(t, mStore.SaveCount, "a coarse fix must not be stored")
			assert.Empty(t, tracker.ActiveVehicles(), "a coarse fix must not reach the feed")
		})
	}
}

// TestHandlePostLocation_CoarseFixLeavesTheVehicleWhereItWas: the feed keeps
// the last good fix, position and time, when a coarse one follows it.
func TestHandlePostLocation_CoarseFixLeavesTheVehicleWhereItWas(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())
	claims := jwt.MapClaims{"sub": "driver-1"}

	good := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Accuracy: float64ptr(8), Timestamp: time.Now().Unix() - 10}
	require.Equal(t, http.StatusCreated, postLocationWithClaims(handler, good, claims).Code)
	coarse := model.LocationReport{VehicleID: "bus-1", Latitude: 1.004, Longitude: 2.004, Accuracy: float64ptr(600), Timestamp: time.Now().Unix()}
	require.Equal(t, http.StatusOK, postLocationWithClaims(handler, coarse, claims).Code)

	assert.Equal(t, 1, mStore.SaveCount)
	feed := servedFeed(t, tracker)
	require.Len(t, feed.Entity, 1)
	vehicle := feed.Entity[0].GetVehicle()
	assert.InDelta(t, 1, vehicle.GetPosition().GetLatitude(), 1e-6)
	assert.InDelta(t, 2, vehicle.GetPosition().GetLongitude(), 1e-6)
	assert.Equal(t, uint64(good.Timestamp), vehicle.GetTimestamp())
}

// TestHandlePostLocation_CoarseFixStillHearsTheTripEnded: the phone learns its
// trip is over from the reply to a report, whatever the fix in it.
func TestHandlePostLocation_CoarseFixStillHearsTheTripEnded(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	mStore := &apitest.MockStore{AuthErr: store.ErrNoActiveTrip}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Accuracy: float64ptr(600), Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "42"})

	assert.Equal(t, http.StatusConflict, w.Code)
}

// TestMaxAccuracy_IsTheRiderEngines: one limit for a fix from either app.
func TestMaxAccuracy_IsTheRiderEngines(t *testing.T) {
	assert.Equal(t, rider.DefaultThresholds().MaxAccuracy, model.MaxAccuracy)
}

func TestHandlePostLocation_RejectsNegativeAccuracy(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	mStore := &apitest.MockStore{}
	handler := HandlePostLocation(mStore, tracker, auth.NewVehicleRateLimiter())

	loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Accuracy: float64ptr(-1), Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "driver-1"})

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "accuracy must be non-negative", apitest.DecodeError(t, w))
	assert.Zero(t, mStore.SaveCount)
	assert.Empty(t, tracker.ActiveVehicles())
}
