package main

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
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func float64ptr(v float64) *float64 {
	return &v
}

func postLocation(handler http.HandlerFunc, loc LocationReport) *httptest.ResponseRecorder {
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
	w := httptest.NewRecorder()
	handler(w, req)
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

func TestBuildFeed_Empty(t *testing.T) {
	feed := buildFeed(nil, nil)

	require.NotNil(t, feed.Header)
	assert.Equal(t, "2.0", feed.Header.GetGtfsRealtimeVersion())
	assert.Equal(t, gtfsrt.FeedHeader_FULL_DATASET, feed.Header.GetIncrementality())
	assert.NotZero(t, feed.Header.GetTimestamp())
	assert.Empty(t, feed.Entity)
}

func TestBuildFeed_WithVehicles(t *testing.T) {
	now := time.Now().Unix()
	bus1Ts := now - 100
	bus2Ts := now

	vehicles := []*VehicleState{
		{
			VehicleID: "bus-1",
			TripID:    "trip-0830",
			RouteID:   "5",
			StartDate: "20260906",
			Latitude:  -1.29,
			Longitude: 36.82,
			Bearing:   float64ptr(180),
			Speed:     float64ptr(8.5),
			Timestamp: bus1Ts,
		},
		// bus-2 unchanged: no trip fields at all.
		{
			VehicleID: "bus-2",
			Latitude:  -1.30,
			Longitude: 36.83,
			Timestamp: bus2Ts,
		},
		{
			VehicleID: "bus-3",
			RouteID:   "7",
			Latitude:  -1.31,
			Longitude: 36.84,
			Timestamp: bus2Ts,
		},
	}

	feed := buildFeed(vehicles, nil)

	require.Len(t, feed.Entity, 3)

	var bus1, bus2, bus3 *gtfsrt.FeedEntity
	for _, e := range feed.Entity {
		switch e.GetId() {
		case "bus-1":
			bus1 = e
		case "bus-2":
			bus2 = e
		case "bus-3":
			bus3 = e
		}
	}

	require.NotNil(t, bus1)
	assert.Equal(t, float32(-1.29), bus1.Vehicle.Position.GetLatitude())
	assert.Equal(t, float32(36.82), bus1.Vehicle.Position.GetLongitude())
	assert.Equal(t, float32(180), bus1.Vehicle.Position.GetBearing())
	assert.Equal(t, float32(8.5), bus1.Vehicle.Position.GetSpeed())
	assert.Equal(t, uint64(bus1Ts), bus1.Vehicle.GetTimestamp())
	require.NotNil(t, bus1.Vehicle.Trip)
	assert.Equal(t, "trip-0830", bus1.Vehicle.Trip.GetTripId())
	assert.Equal(t, "5", bus1.Vehicle.Trip.GetRouteId())
	assert.Equal(t, "20260906", bus1.Vehicle.Trip.GetStartDate())

	require.NotNil(t, bus2)
	assert.Nil(t, bus2.Vehicle.Trip, "bus-2 has no trip, Trip should be nil")

	require.NotNil(t, bus3)
	require.NotNil(t, bus3.Vehicle.Trip, "a route-only report still gets a TripDescriptor")
	assert.Nil(t, bus3.Vehicle.Trip.TripId, "route-only report must not invent a trip_id")
	assert.Equal(t, "7", bus3.Vehicle.Trip.GetRouteId())
	assert.Nil(t, bus3.Vehicle.Trip.StartDate)

	// E012: header timestamp must be >= max entity timestamp.
	assert.GreaterOrEqual(t, feed.Header.GetTimestamp(), uint64(bus2Ts),
		"header timestamp must be >= max entity timestamp (E012)")
}

// TestBuildFeed_VehicleLabel: vehicle.label is the name a rider matches against
// the vehicle in front of them. A vehicle with no label leaves it unset rather
// than publishing an empty name or repeating the id.
func TestBuildFeed_VehicleLabel(t *testing.T) {
	tests := []struct {
		name  string
		label string
		want  *string
	}{
		{"labelled", "Bus 42", proto.String("Bus 42")},
		{"padded", " Bus 42  ", proto.String("Bus 42")},
		{"empty", "", nil},
		{"whitespace only", "   ", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			feed := buildFeed([]*VehicleState{{
				VehicleID:    "vehicle-042",
				VehicleLabel: tc.label,
				Latitude:     -1.2921,
				Longitude:    36.8219,
				Timestamp:    time.Now().Unix(),
			}}, nil)
			require.Len(t, feed.Entity, 1)
			descriptor := feed.Entity[0].Vehicle.Vehicle
			require.NotNil(t, descriptor)
			assert.Equal(t, "vehicle-042", descriptor.GetId())
			assert.Equal(t, tc.want, descriptor.Label)
			assert.Empty(t, validateFeedCompliance(t, feed))
		})
	}
}

func TestBuildFeed_TripDescriptorFields(t *testing.T) {
	now := time.Now().Unix()
	cases := []struct {
		name           string
		state          *VehicleState
		wantDescriptor bool
		wantTripID     string
		wantRoute      string
		wantDate       string
	}{
		{"trip only", &VehicleState{VehicleID: "a", TripID: "T1", Latitude: 1, Longitude: 1, Timestamp: now}, true, "T1", "", ""},
		{"route only", &VehicleState{VehicleID: "b", RouteID: "R1", Latitude: 1, Longitude: 1, Timestamp: now}, true, "", "R1", ""},
		{"route and date", &VehicleState{VehicleID: "c", RouteID: "R1", StartDate: "20260906", Latitude: 1, Longitude: 1, Timestamp: now}, true, "", "R1", "20260906"},
		{"all three", &VehicleState{VehicleID: "d", TripID: "T1", RouteID: "R1", StartDate: "20260906", Latitude: 1, Longitude: 1, Timestamp: now}, true, "T1", "R1", "20260906"},
		{"nothing", &VehicleState{VehicleID: "e", Latitude: 1, Longitude: 1, Timestamp: now}, false, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feed := buildFeed([]*VehicleState{tc.state}, nil)
			require.Len(t, feed.Entity, 1)
			trip := feed.Entity[0].Vehicle.Trip
			if !tc.wantDescriptor {
				assert.Nil(t, trip)
				return
			}
			require.NotNil(t, trip)
			assert.Equal(t, tc.wantTripID, trip.GetTripId())
			assert.Equal(t, tc.wantRoute, trip.GetRouteId())
			assert.Equal(t, tc.wantDate, trip.GetStartDate())
			// Absent fields must be absent, not empty strings.
			assert.Equal(t, tc.wantTripID == "", trip.TripId == nil)
			assert.Equal(t, tc.wantRoute == "", trip.RouteId == nil)
			assert.Equal(t, tc.wantDate == "", trip.StartDate == nil)
		})
	}
}

func TestGetFeed_Protobuf(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	tracker.Update(&LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})

	handler := handleGetFeed(tracker, riderOff{})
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
	tracker := NewTracker(5 * time.Minute)
	tracker.Update(&LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})

	handler := handleGetFeed(tracker, riderOff{})
	w := getFeed(handler, "format=json")

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))

	var feed gtfsrt.FeedMessage
	err := protojson.Unmarshal(w.Body.Bytes(), &feed)
	require.NoError(t, err)
	require.Len(t, feed.Entity, 1)
}

func TestGetFeed_Empty(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)

	handler := handleGetFeed(tracker, riderOff{})
	w := getFeed(handler, "")

	assert.Equal(t, http.StatusOK, w.Code)

	var feed gtfsrt.FeedMessage
	err := proto.Unmarshal(w.Body.Bytes(), &feed)
	require.NoError(t, err)
	assert.Empty(t, feed.Entity)
}

func TestGetFeed_StaleExcluded(t *testing.T) {
	tracker := NewTracker(1 * time.Millisecond)
	tracker.Update(&LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})

	handler := handleGetFeed(tracker, riderOff{})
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
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	// Every row but the last fails validate() before the store or claims are
	// ever touched, so a real store and driver claims are harmless for those
	// rows and required for the one row that reaches 201.
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	tests := []struct {
		name       string
		loc        LocationReport
		wantStatus int
		want       string
	}{
		{
			name:       "missing vehicle_id",
			loc:        LocationReport{Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "vehicle_id is required",
		},
		{
			name:       "latitude too high",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 91, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "latitude must be between -90 and 90",
		},
		{
			name:       "latitude too low",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: -91, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "latitude must be between -90 and 90",
		},
		{
			name:       "longitude too high",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 181, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "longitude must be between -180 and 180",
		},
		{
			name:       "reject null coordinates (0,0)",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 0, Longitude: 0, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "latitude and longitude cannot both be zero (likely GPS error)",
		},
		{
			name:       "zero timestamp",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: 0},
			wantStatus: http.StatusBadRequest,
			want:       "timestamp must be positive",
		},
		{
			name:       "vehicle_id too long",
			loc:        LocationReport{VehicleID: "abcdefghijklmnopqrstuvwxyz-abcdefghijklmnopqrstuvwxyz", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "vehicle_id must be at most 50 characters",
		},
		{
			name:       "vehicle_id with spaces",
			loc:        LocationReport{VehicleID: "bus 1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "vehicle_id must contain only alphanumeric characters, dots, hyphens, and underscores",
		},
		{
			name:       "vehicle_id with special characters",
			loc:        LocationReport{VehicleID: "bus@1!", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "vehicle_id must contain only alphanumeric characters, dots, hyphens, and underscores",
		},
		{
			name:       "timestamp too far in past",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: 100},
			wantStatus: http.StatusBadRequest,
			want:       "timestamp must be within 5 minutes of server time",
		},
		{
			name:       "timestamp too far in future",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix() + 600},
			wantStatus: http.StatusBadRequest,
			want:       "timestamp must be within 5 minutes of server time",
		},
		{
			name:       "bearing negative",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Bearing: float64ptr(-1), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "bearing must be between 0 and 360 (inclusive)",
		},
		{
			name:       "bearing too high",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Bearing: float64ptr(361), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "bearing must be between 0 and 360 (inclusive)",
		},
		{
			name:       "speed negative",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Speed: float64ptr(-5), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "speed must be non-negative",
		},
		{
			name:       "bearing just below zero",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Bearing: float64ptr(-0.001), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "bearing must be between 0 and 360 (inclusive)",
		},
		{
			name:       "bearing just above 360",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Bearing: float64ptr(360.001), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "bearing must be between 0 and 360 (inclusive)",
		},
		{
			name:       "speed just below zero",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Speed: float64ptr(-0.001), Timestamp: time.Now().Unix()},
			wantStatus: http.StatusBadRequest,
			want:       "speed must be non-negative",
		},
		{
			name:       "route_id too long",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: strings.Repeat("r", 101)},
			wantStatus: http.StatusBadRequest,
			want:       "route_id must be at most 100 characters",
		},
		{
			name:       "trip_id too long",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), TripID: strings.Repeat("t", 101)},
			wantStatus: http.StatusBadRequest,
			want:       "trip_id must be at most 100 characters",
		},
		{
			name:       "route_id too long in Devanagari",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: strings.Repeat("ब", 101)},
			wantStatus: http.StatusBadRequest,
			want:       "route_id must be at most 100 characters",
		},
		{
			name:       "ids as long as they may be in Devanagari",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: strings.Repeat("ब", 100), TripID: strings.Repeat("ब", 100)},
			wantStatus: http.StatusCreated,
		},
		{
			name:       "trip_id too long in Devanagari",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), TripID: strings.Repeat("ब", 101)},
			wantStatus: http.StatusBadRequest,
			want:       "trip_id must be at most 100 characters",
		},
		{
			name:       "start_date wrong shape",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: "5", StartDate: "2026-09-06"},
			wantStatus: http.StatusBadRequest,
			want:       "start_date must be YYYYMMDD",
		},
		{
			name:       "start_date not a date",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: "5", StartDate: "20261399"},
			wantStatus: http.StatusBadRequest,
			want:       "start_date must be a valid YYYYMMDD date",
		},
		{
			name:       "start_date without trip or route",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), StartDate: "20260906"},
			wantStatus: http.StatusBadRequest,
			want:       "start_date requires trip_id or route_id",
		},
		{
			name:       "route_id and start_date accepted",
			loc:        LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), RouteID: "5", StartDate: "20260906"},
			wantStatus: http.StatusCreated,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := postLocationWithClaims(handler, tc.loc, jwt.MapClaims{"sub": "driver-1"})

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
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	loc := LocationReport{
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
	newHandler := func(t *testing.T) (http.HandlerFunc, *Tracker) {
		tracker := NewTracker(5 * time.Minute)
		t.Cleanup(tracker.Stop)
		return handlePostLocation(&mockStore{}, tracker, NewVehicleRateLimiter()), tracker
	}
	claims := jwt.MapClaims{"sub": "driver-1"}

	t.Run("surrounding whitespace is trimmed before the tracker sees it", func(t *testing.T) {
		handler, tracker := newHandler(t)
		w := postLocationWithClaims(handler, LocationReport{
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
		w := postLocationWithClaims(handler, LocationReport{
			VehicleID: "bus-1", TripID: " ", RouteID: "   ",
			Latitude: -1.29, Longitude: 36.82, Timestamp: time.Now().Unix(),
		}, claims)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		feed := buildFeed(tracker.ActiveVehicles(), nil)
		require.Len(t, feed.Entity, 1)
		assert.Nil(t, feed.Entity[0].Vehicle.Trip)
	})

	t.Run("start_date with whitespace-only ids is rejected", func(t *testing.T) {
		handler, _ := newHandler(t)
		w := postLocationWithClaims(handler, LocationReport{
			VehicleID: "bus-1", RouteID: "  ", StartDate: "20260906",
			Latitude: -1.29, Longitude: 36.82, Timestamp: time.Now().Unix(),
		}, claims)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, w.Body.String(), "start_date requires trip_id or route_id")
	})
}

func TestHandleAdminStatus_Empty(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	handler := handleAdminStatus(tracker, time.Now())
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
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	tracker.Update(&LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})
	tracker.Update(&LocationReport{VehicleID: "bus-2", Latitude: 3, Longitude: 4, Timestamp: time.Now().Unix()})

	handler := handleAdminStatus(tracker, time.Now())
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
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	startTime := time.Now().Add(-10 * time.Second)
	handler := handleAdminStatus(tracker, startTime)
	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	var resp adminStatusResponse
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)

	assert.GreaterOrEqual(t, resp.UptimeSeconds, int64(10))
}

func TestHandleAdminStatus_ZeroVehiclesNotNull(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	handler := handleAdminStatus(tracker, time.Now())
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
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	// Exactly 50 chars with hyphens and underscores
	loc := LocationReport{VehicleID: "abcdefghij-klmnopqrst_uvwxyz-1234567890_abcdefghij", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	require.Len(t, loc.VehicleID, 50)
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "driver-1"})

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.True(t, mStore.saved)
}

func TestLocationReport_TimestampSkewBoundary(t *testing.T) {
	// validate() reads the clock again after this test does, and the second
	// can tick over in between. A tick moves the report one second further
	// into the past, so the accepted cases sit one second inside the window
	// and the rejected-ahead case two seconds outside it: at 301 s a tick
	// would put it right on the limit, and the limit is accepted.
	cases := []struct {
		name    string
		offset  int64
		wantErr string
	}{
		{name: "299 s ahead accepted", offset: 299},
		{name: "302 s ahead rejected", offset: 302, wantErr: "timestamp must be within 5 minutes of server time"},
		{name: "299 s behind accepted", offset: -299},
		{name: "301 s behind rejected", offset: -301, wantErr: "timestamp must be within 5 minutes of server time"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix() + tc.offset}
			err := loc.validate()
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, tc.wantErr)
		})
	}
}

type mockStore struct {
	err          error
	authErr      error
	saved        bool
	saveCount    int
	lastDriverID string
}

type mockHealthChecker struct {
	err error
}

func (m mockHealthChecker) Ping(ctx context.Context) error {
	return m.err
}

func (m *mockStore) AuthorizeLocation(_ context.Context, _ *LocationReport) error {
	return m.authErr
}

func (m *mockStore) SaveLocation(ctx context.Context, loc *LocationReport) error {
	if m.err != nil {
		return m.err
	}
	m.saved = true
	m.saveCount++
	m.lastDriverID = loc.DriverID
	return nil
}

func postLocationWithClaims(handler http.HandlerFunc, loc LocationReport, claims jwt.MapClaims) *httptest.ResponseRecorder {
	body, _ := json.Marshal(loc)
	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), claimsKey, claims)
	w := httptest.NewRecorder()
	handler(w, req.WithContext(ctx))
	return w
}

func TestHandlePostLocation_HappyPath(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "driver-1"})

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.True(t, mStore.saved, "location should be saved to store")
	assert.Len(t, tracker.ActiveVehicles(), 1, "tracker should be updated")
}

func TestHandleReadiness_OK(t *testing.T) {
	handler := handleReadiness(mockHealthChecker{})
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
	handler := handleReadiness(mockHealthChecker{err: fmt.Errorf("db down")})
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
	tracker := NewTracker(5 * time.Minute)
	mStore := &mockStore{err: fmt.Errorf("database down")}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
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
		{"not assigned", ErrNotAssigned, http.StatusForbidden, "driver is not assigned to this vehicle"},
		{"vehicle inactive", ErrVehicleInactive, http.StatusForbidden, "vehicle is inactive"},
		{"no active trip", ErrNoActiveTrip, http.StatusConflict, "driver has no active trip on this vehicle"},
		{"trip mismatch", ErrTripMismatch, http.StatusConflict, "trip_id or route_id does not match the driver's active trip"},
		{"store error", fmt.Errorf("database down"), http.StatusInternalServerError, "failed to authorize location"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := NewTracker(5 * time.Minute)
			mStore := &mockStore{authErr: tc.authErr}
			handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

			loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
			w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "42"})

			assert.Equal(t, tc.status, w.Code)
			var resp map[string]string
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
			assert.Equal(t, tc.message, resp["error"])
			assert.False(t, mStore.saved, "a rejected report must not be saved")
			assert.Len(t, tracker.ActiveVehicles(), 0, "a rejected report must not reach the feed")
		})
	}
}

func TestHandlePostLocation_InvalidJSON(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	handler := handlePostLocation(nil, tracker, NewVehicleRateLimiter())

	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader([]byte("{bad json")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "invalid JSON")
}

func TestHandlePostLocation_ContentTypeRequired(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	handler := handlePostLocation(nil, tracker, NewVehicleRateLimiter())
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
	tracker := NewTracker(5 * time.Minute)
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":%d}`, time.Now().Unix()))
	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	ctx := context.WithValue(req.Context(), claimsKey, jwt.MapClaims{"sub": "driver-1"})
	w := httptest.NewRecorder()
	handler(w, req.WithContext(ctx))

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.True(t, mStore.saved, "location should be saved for valid application/json content type")
}

func TestHandlePostLocation_UnknownFieldRejected(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	handler := handlePostLocation(nil, tracker, NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":100,"extra":"x"}`)
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "unknown field")
}

func TestHandlePostLocation_TrailingJSONRejected(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	handler := handlePostLocation(nil, tracker, NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":100}{"x":1}`)
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "single JSON object")
}

func TestHandlePostLocation_TrailingEmptyJSONObjectRejected(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	handler := handlePostLocation(nil, tracker, NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":100}{}`)
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "single JSON object")
}

func TestHandlePostLocation_TrailingGarbageRejected(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	handler := handlePostLocation(nil, tracker, NewVehicleRateLimiter())

	body := []byte(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":100}GARBAGE`)
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "invalid JSON:")
}

func TestHandlePostLocation_TrailingWhitespaceAccepted(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf("{\"vehicle_id\":\"bus-1\",\"latitude\":1,\"longitude\":2,\"timestamp\":%d}   \n", time.Now().Unix()))
	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), claimsKey, jwt.MapClaims{"sub": "driver-1"})
	w := httptest.NewRecorder()
	handler(w, req.WithContext(ctx))

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.True(t, mStore.saved, "location should be saved when only trailing whitespace exists")
}

func TestHandlePostLocation_DriverIDExtractedFromClaims(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	claims := jwt.MapClaims{"sub": "42", "email": "driver@test.com", "role": "driver"}

	w := postLocationWithClaims(handler, loc, claims)

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, "42", mStore.lastDriverID, "driver_id must be populated from JWT sub claim")
}

// TestHandlePostLocation_MissingJWTContext replaces the old
// TestHandlePostLocation_DriverIDEmptyWithoutJWTContext.
// Missing claims now means requireAuth middleware did not run — a server
// misconfiguration — so the handler must return 500 and must not save.
func TestHandlePostLocation_MissingJWTContext(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocation(handler, loc)

	assert.Equal(t, http.StatusInternalServerError, w.Code, "missing JWT context must return 500, not silently proceed")
	assert.False(t, mStore.saved, "location must not be saved when JWT context is absent")

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "internal server error", resp["error"])
}

// TestHandlePostLocation_MissingSubClaim verifies that a JWT with no "sub"
// returns 401 rather than proceeding with an empty driver_id.
func TestHandlePostLocation_MissingSubClaim(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"email": "driver@test.com"})

	assert.Equal(t, http.StatusUnauthorized, w.Code, "missing sub claim must return 401")
	assert.False(t, mStore.saved, "location must not be saved when sub claim is absent")

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "missing subject")
}

// TestHandlePostLocation_EmptySubClaim verifies that a JWT with sub == ""
// returns 401 rather than saving a location with an empty driver_id.
func TestHandlePostLocation_EmptySubClaim(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": ""})

	assert.Equal(t, http.StatusUnauthorized, w.Code, "empty sub claim must return 401")
	assert.False(t, mStore.saved, "location must not be saved when sub claim is empty")
}

func TestHandlePostLocation_DriverIDNotAcceptedFromClient(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":%d,"driver_id":"spoofed"}`, time.Now().Unix()))
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code, "driver_id in JSON body must be rejected as unknown field")
}

func TestHandlePostLocation_VehicleLabelNotAcceptedFromClient(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":%d,"VehicleLabel":"Spoofed"}`, time.Now().Unix()))
	w := postLocationWithBody(handler, body, "application/json")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, decodeError(t, w), "unknown field", "the label is the admin's, so a driver must not be able to set it")
	assert.False(t, mStore.saved)
}

// TestPostLocation_VehicleLabelReachesFeed drives the real store. The label an
// admin gives a vehicle is published as vehicle.label, as in the README's feed
// example, and a rename reaches the feed with the vehicle's next accepted
// report: the feed reads the label off the tracker, not the database.
func TestPostLocation_VehicleLabelReachesFeed(t *testing.T) {
	store := newTestStore(t)
	clearTripTestData(t, store)
	t.Cleanup(func() { clearTripTestData(t, store) })
	ctx := context.Background()

	driver := setupTripUser(t, store, "Label Driver", "label-feed@test.com", "vehicle-042", "Bus 42")
	_, err := store.StartTrip(ctx, driver, "vehicle-042", "5", "t_5_0830")
	require.NoError(t, err)

	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	rl := NewKeyedRateLimiter(time.Millisecond, 10, false)
	defer rl.Stop()
	post := handlePostLocation(store, tracker, rl)
	claims := jwt.MapClaims{"sub": strconv.FormatInt(driver, 10)}
	now := time.Now().Unix()
	report := func(ts int64) {
		t.Helper()
		w := postLocationWithClaims(post, LocationReport{VehicleID: "vehicle-042", Latitude: -1.2921, Longitude: 36.8219, Timestamp: ts}, claims)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	feedLabel := func() *string {
		t.Helper()
		feed := buildFeed(tracker.ActiveVehicles(), nil)
		require.Len(t, feed.Entity, 1)
		require.Empty(t, validateFeedCompliance(t, feed))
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
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	rl := NewVehicleRateLimiter()
	handler := handlePostLocation(mStore, tracker, rl)

	loc := LocationReport{VehicleID: "bus-rl", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	claims := jwt.MapClaims{"sub": "driver-rl"}

	w1 := postLocationWithClaims(handler, loc, claims)
	assert.Equal(t, http.StatusCreated, w1.Code, "first request must succeed")

	w2 := postLocationWithClaims(handler, loc, claims)
	assert.Equal(t, http.StatusCreated, w2.Code, "the burst absorbs one report that arrives early")

	w3 := postLocationWithClaims(handler, loc, claims)
	assert.Equal(t, http.StatusTooManyRequests, w3.Code, "a request beyond the burst must be rate limited")

	var resp map[string]string
	err := json.NewDecoder(w3.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "rate limit exceeded")
}

// TestHandlePostLocation_RateLimitNotSavedOnExcess uses postLocationWithClaims
// because the rate limiter is now keyed on driver_id from JWT sub, not vehicle_id.
func TestHandlePostLocation_RateLimitNotSavedOnExcess(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	rl := NewVehicleRateLimiter()
	handler := handlePostLocation(mStore, tracker, rl)

	loc := LocationReport{VehicleID: "bus-flood", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	claims := jwt.MapClaims{"sub": "driver-flood"}

	postLocationWithClaims(handler, loc, claims)
	postLocationWithClaims(handler, loc, claims)
	mStore.saveCount = 0

	postLocationWithClaims(handler, loc, claims)
	assert.Equal(t, 0, mStore.saveCount, "rate-limited request must not reach the store")
}

// TestHandlePostLocation_RateLimitDifferentVehiclesAreIndependent uses
// postLocationWithClaims because rate limiting is now per driver_id, not vehicle_id.
func TestHandlePostLocation_RateLimitDifferentVehiclesAreIndependent(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	mStore := &mockStore{}
	rl := NewVehicleRateLimiter()
	handler := handlePostLocation(mStore, tracker, rl)

	now := time.Now().Unix()
	locA := LocationReport{VehicleID: "bus-A", Latitude: 1, Longitude: 2, Timestamp: now}
	locB := LocationReport{VehicleID: "bus-B", Latitude: 1, Longitude: 2, Timestamp: now}
	claimsA := jwt.MapClaims{"sub": "driver-A"}
	claimsB := jwt.MapClaims{"sub": "driver-B"}

	for range rateBurst {
		assert.Equal(t, http.StatusCreated, postLocationWithClaims(handler, locA, claimsA).Code)
		assert.Equal(t, http.StatusCreated, postLocationWithClaims(handler, locB, claimsB).Code)
	}

	assert.Equal(t, http.StatusTooManyRequests, postLocationWithClaims(handler, locA, claimsA).Code)
	assert.Equal(t, http.StatusTooManyRequests, postLocationWithClaims(handler, locB, claimsB).Code)
}

func TestHandlePostLocation_ExplicitZeroOptionalFieldsPreserved(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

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
	ctx := context.WithValue(req.Context(), claimsKey, jwt.MapClaims{"sub": "driver-zero"})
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
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	mStore := &mockStore{}
	handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())

	body := []byte(fmt.Sprintf(`{
		"vehicle_id":"bus-1",
		"latitude":1,
		"longitude":2,
		"timestamp":%d
	}`, time.Now().Unix()))

	req := httptest.NewRequest("POST", "/api/v1/locations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), claimsKey, jwt.MapClaims{"sub": "driver-nil"})
	w := httptest.NewRecorder()

	handler(w, req.WithContext(ctx))

	assert.Equal(t, http.StatusCreated, w.Code)

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Nil(t, active[0].Bearing)
	assert.Nil(t, active[0].Speed)
	assert.Nil(t, active[0].Accuracy)
}

func TestBuildFeed_PreservesExplicitZeroBearingAndSpeed(t *testing.T) {
	zero := 0.0
	vehicles := []*VehicleState{
		{
			VehicleID: "bus-1",
			Latitude:  1,
			Longitude: 2,
			Bearing:   &zero,
			Speed:     &zero,
			Timestamp: time.Now().Unix(),
		},
	}

	feed := buildFeed(vehicles, nil)
	require.Len(t, feed.Entity, 1)

	pos := feed.Entity[0].Vehicle.Position
	require.NotNil(t, pos.Bearing)
	assert.Equal(t, float32(0), pos.GetBearing())

	require.NotNil(t, pos.Speed)
	assert.Equal(t, float32(0), pos.GetSpeed())
}

func TestBuildFeed_OmitsUnsetBearingAndSpeed(t *testing.T) {
	vehicles := []*VehicleState{
		{
			VehicleID: "bus-1",
			Latitude:  1,
			Longitude: 2,
			Timestamp: time.Now().Unix(),
		},
	}

	feed := buildFeed(vehicles, nil)
	require.Len(t, feed.Entity, 1)

	pos := feed.Entity[0].Vehicle.Position
	assert.Equal(t, float32(1), pos.GetLatitude())
	assert.Equal(t, float32(2), pos.GetLongitude())
	assert.Nil(t, pos.Bearing)
	assert.Nil(t, pos.Speed)
}

func TestHandlePostLocation_BearingSpeedBoundaries(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	tests := []struct {
		name string
		sub  string
		loc  LocationReport
	}{
		{"bearing exactly 0 (north)", "driver-bearing-0", LocationReport{
			VehicleID: "bus-1", Latitude: 1, Longitude: 2,
			Bearing: float64ptr(0), Timestamp: time.Now().Unix()}},
		{"bearing exactly 360", "driver-bearing-360", LocationReport{
			VehicleID: "bus-2", Latitude: 1, Longitude: 2,
			Bearing: float64ptr(360), Timestamp: time.Now().Unix()}},
		{"bearing 359.99", "driver-bearing-359", LocationReport{
			VehicleID: "bus-3", Latitude: 1, Longitude: 2,
			Bearing: float64ptr(359.99), Timestamp: time.Now().Unix()}},
		{"speed exactly 0 (stationary)", "driver-speed-0", LocationReport{
			VehicleID: "bus-4", Latitude: 1, Longitude: 2,
			Speed: float64ptr(0), Timestamp: time.Now().Unix()}},
		{"nil bearing (not provided)", "driver-bearing-nil", LocationReport{
			VehicleID: "bus-5", Latitude: 1, Longitude: 2,
			Timestamp: time.Now().Unix()}},
		{"nil speed (not provided)", "driver-speed-nil", LocationReport{
			VehicleID: "bus-6", Latitude: 1, Longitude: 2,
			Timestamp: time.Now().Unix()}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mStore := &mockStore{}
			handler := handlePostLocation(mStore, tracker, NewVehicleRateLimiter())
			w := postLocationWithClaims(handler, tc.loc, jwt.MapClaims{"sub": tc.sub})
			assert.Equal(t, http.StatusCreated, w.Code, "boundary value should be accepted")
			assert.True(t, mStore.saved, "boundary value should have been saved")
		})
	}
}

// TestVehicleRateLimiter_ToleratesJitter replays the gaps a client reporting
// every 5 s by its own clock produces once network delay is added: one gap
// short, the next long by the same amount. None may be refused.
func TestVehicleRateLimiter_ToleratesJitter(t *testing.T) {
	// The same bucket NewVehicleRateLimiter gives each driver, driven by
	// explicit times so the test needs no sleeps.
	limiter := rate.NewLimiter(rate.Every(rateInterval), rateBurst)
	at := time.Now()
	for i, gap := range []time.Duration{0, 4500 * time.Millisecond, 5500 * time.Millisecond, 4200 * time.Millisecond, 5800 * time.Millisecond, 5 * time.Second} {
		at = at.Add(gap)
		assert.True(t, limiter.AllowN(at, 1), "report %d after a %s gap was refused", i, gap)
	}
}

// raceStore deactivates the vehicle (as the admin endpoint does: Tracker.Remove
// after its write) while the report is being authorized.
type raceStore struct {
	mockStore
	tracker *Tracker
}

func (s *raceStore) AuthorizeLocation(_ context.Context, loc *LocationReport) error {
	s.tracker.Remove(loc.VehicleID)
	return nil
}

// TestHandlePostLocation_DeactivationDuringReportKeepsVehicleOut is the race
// a review found: authorization passes, the vehicle is deactivated, and the
// report must not then put the vehicle back in the feed.
func TestHandlePostLocation_DeactivationDuringReportKeepsVehicleOut(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	store := &raceStore{tracker: tracker}
	handler := handlePostLocation(store, tracker, NewVehicleRateLimiter())

	loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "42"})

	assert.Equal(t, http.StatusCreated, w.Code, "the report is still stored")
	assert.True(t, store.saved)
	assert.Empty(t, tracker.ActiveVehicles(), "but the deactivated vehicle stays out of the feed")
}
