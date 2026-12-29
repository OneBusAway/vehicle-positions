package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockTripStarter implements TripStarter for tests, keeping the ids it was given.
type mockTripStarter struct {
	trip       *store.TripResponse
	err        error
	routeID    string
	gtfsTripID string
}

func (m *mockTripStarter) StartTrip(ctx context.Context, userID int64, vehicleID, routeID, gtfsTripID string) (*store.TripResponse, error) {
	m.routeID, m.gtfsTripID = routeID, gtfsTripID
	if m.err != nil {
		return nil, m.err
	}
	return m.trip, nil
}

// mockTripEnder implements TripEnder for tests, keeping the end time it was given.
type mockTripEnder struct {
	vehicleID string
	err       error
	calls     int
	endTime   *time.Time
}

func (m *mockTripEnder) EndTrip(ctx context.Context, tripID, userID int64, endTime *time.Time) (string, error) {
	m.calls++
	m.endTime = endTime
	return m.vehicleID, m.err
}

// tripRequest sends a JSON request with JWT claims to the handler.
func tripRequest(t *testing.T, handler http.HandlerFunc, userID string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	require.NoError(t, err)
	return tripRawRequest(t, handler, userID, data)
}

// tripRawRequest sends a raw byte body with JWT claims to the handler.
func tripRawRequest(t *testing.T, handler http.HandlerFunc, userID string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	claims := jwt.MapClaims{"sub": userID}
	ctx := context.WithValue(req.Context(), auth.ClaimsKey, claims)
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func TestHandleStartTrip_Success(t *testing.T) {
	st := &mockTripStarter{trip: &store.TripResponse{
		ID:        1,
		UserID:    42,
		VehicleID: "bus-1",
		RouteID:   "route-5",
		Status:    "active",
	}}

	handler := HandleStartTrip(st, nil, apitest.NewTestTracker(t))
	w := tripRequest(t, handler, "42", StartTripRequest{
		VehicleID: "bus-1",
		RouteID:   "route-5",
	})

	assert.Equal(t, http.StatusCreated, w.Code)

	var resp store.TripResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, int64(1), resp.ID)
	assert.Equal(t, "bus-1", resp.VehicleID)
	assert.Equal(t, "active", resp.Status)
}

func TestHandleStartTrip_TrimsIDs(t *testing.T) {
	st := &mockTripStarter{trip: &store.TripResponse{ID: 1, UserID: 42, VehicleID: "bus-1", Status: "active"}}

	handler := HandleStartTrip(st, nil, apitest.NewTestTracker(t))
	w := tripRequest(t, handler, "42", StartTripRequest{VehicleID: "bus-1", RouteID: " R1", GtfsTripID: "T1 "})

	require.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, "R1", st.routeID)
	assert.Equal(t, "T1", st.gtfsTripID)
}

func TestHandleStartTrip_NotAssigned(t *testing.T) {
	store := &mockTripStarter{err: store.ErrNotAssigned}

	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))
	w := tripRequest(t, handler, "42", StartTripRequest{VehicleID: "bus-1"})

	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "not assigned")
}

func TestHandleStartTrip_AlreadyActive(t *testing.T) {
	store := &mockTripStarter{err: store.ErrActiveTripExists}

	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))
	w := tripRequest(t, handler, "42", StartTripRequest{VehicleID: "bus-1"})

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "already has an active trip")
}

func TestHandleStartTrip_Validation(t *testing.T) {
	store := &mockTripStarter{}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))

	tests := []struct {
		name        string
		body        any
		raw         bool
		code        int
		errContains string
	}{
		{"missing vehicle_id", StartTripRequest{VehicleID: ""}, false, http.StatusBadRequest, "vehicle_id is required"},
		{"invalid JSON", nil, true, http.StatusBadRequest, "invalid JSON"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var w *httptest.ResponseRecorder
			if tc.raw {
				w = tripRawRequest(t, handler, "42", []byte("{bad"))
			} else {
				w = tripRequest(t, handler, "42", tc.body)
			}
			assert.Equal(t, tc.code, w.Code)
			assert.Contains(t, apitest.DecodeError(t, w), tc.errContains)
		})
	}
}

func TestHandleStartTrip_MissingClaims(t *testing.T) {
	store := &mockTripStarter{}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))

	body, _ := json.Marshal(StartTripRequest{VehicleID: "bus-1"})
	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "internal server error")
}

func TestHandleEndTrip_Success(t *testing.T) {
	store := &mockTripEnder{}

	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))
	w := tripRequest(t, handler, "42", EndTripRequest{TripID: 1})

	assert.Equal(t, http.StatusOK, w.Code)

	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, "trip ended", resp["status"])
}

func TestHandleEndTrip_NotFound(t *testing.T) {
	store := &mockTripEnder{err: store.ErrTripNotFound}

	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))
	w := tripRequest(t, handler, "42", EndTripRequest{TripID: 999})

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "active trip not found")
}

func TestHandleEndTrip_Validation(t *testing.T) {
	store := &mockTripEnder{}
	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))

	tests := []struct {
		name        string
		body        any
		raw         bool
		code        int
		errContains string
	}{
		{"missing trip_id", EndTripRequest{TripID: 0}, false, http.StatusBadRequest, "trip_id is required"},
		{"negative trip_id", EndTripRequest{TripID: -1}, false, http.StatusBadRequest, "trip_id is required"},
		{"invalid JSON", nil, true, http.StatusBadRequest, "invalid JSON"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var w *httptest.ResponseRecorder
			if tc.raw {
				w = tripRawRequest(t, handler, "42", []byte("{bad"))
			} else {
				w = tripRequest(t, handler, "42", tc.body)
			}
			assert.Equal(t, tc.code, w.Code)
			assert.Contains(t, apitest.DecodeError(t, w), tc.errContains)
		})
	}
}

// The phone sends the time the driver ended the trip, so an end sent later
// still says when the trip ended.
func TestHandleEndTrip_PassesTheEndTimeToTheStore(t *testing.T) {
	tests := []struct {
		name string
		body string
		want *time.Time
	}{
		{"a time with an offset", `{"trip_id":1,"end_time":"2026-11-28T21:30:00+03:00"}`, ptrTo(time.Date(2026, 11, 28, 18, 30, 0, 0, time.UTC))},
		{"a time with fractional seconds", `{"trip_id":1,"end_time":"2026-11-28T18:30:00.25Z"}`, ptrTo(time.Date(2026, 11, 28, 18, 30, 0, 250_000_000, time.UTC))},
		{"no end_time", `{"trip_id":1}`, nil},
		{"a null end_time", `{"trip_id":1,"end_time":null}`, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &mockTripEnder{}
			handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))

			w := tripRawRequest(t, handler, "42", []byte(tc.body))

			require.Equal(t, http.StatusOK, w.Code)
			require.Equal(t, 1, store.calls)
			if tc.want == nil {
				assert.Nil(t, store.endTime)
				return
			}
			require.NotNil(t, store.endTime)
			assert.True(t, tc.want.Equal(*store.endTime), "got %s, want %s", store.endTime, tc.want)
		})
	}
}

func TestHandleEndTrip_RejectsAnEndTimeItCannotRead(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		errContains string
	}{
		{"words", `{"trip_id":1,"end_time":"yesterday"}`, "end_time must be an RFC 3339 time"},
		{"a space for the T", `{"trip_id":1,"end_time":"2026-11-28 18:30:00Z"}`, "end_time must be an RFC 3339 time"},
		{"no offset", `{"trip_id":1,"end_time":"2026-11-28T18:30:00"}`, "end_time must be an RFC 3339 time"},
		{"empty", `{"trip_id":1,"end_time":""}`, "end_time must be an RFC 3339 time"},
		{"unix seconds", `{"trip_id":1,"end_time":1764354600}`, `field "end_time" has invalid type`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &mockTripEnder{}
			handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))

			w := tripRawRequest(t, handler, "42", []byte(tc.body))

			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, apitest.DecodeError(t, w), tc.errContains)
			assert.Zero(t, store.calls, "a trip is not ended with a time that could not be read")
		})
	}
}

func TestHandleEndTrip_MissingClaims(t *testing.T) {
	store := &mockTripEnder{}
	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))

	body, _ := json.Marshal(EndTripRequest{TripID: 1})
	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "internal server error")
}

func TestHandleStartTrip_TrailingJSON(t *testing.T) {
	store := &mockTripStarter{}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))

	w := tripRawRequest(t, handler, "42", []byte(`{"vehicle_id":"bus-1"}{"extra":true}`))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "trailing data")
}

func TestHandleEndTrip_TrailingJSON(t *testing.T) {
	store := &mockTripEnder{}
	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))

	w := tripRawRequest(t, handler, "42", []byte(`{"trip_id":1}{"extra":true}`))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "trailing data")
}

func TestHandleStartTrip_UnknownFields(t *testing.T) {
	store := &mockTripStarter{}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))

	w := tripRawRequest(t, handler, "42", []byte(`{"vehicle_id":"bus-1","unknown_field":"value"}`))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "unknown field")
}

func TestHandleStartTrip_InvalidSubClaim(t *testing.T) {
	store := &mockTripStarter{}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))

	w := tripRawRequest(t, handler, "not-a-number", []byte(`{"vehicle_id":"bus-1"}`))

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "invalid subject")
}

func TestHandleEndTrip_InvalidSubClaim(t *testing.T) {
	store := &mockTripEnder{}
	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))

	w := tripRawRequest(t, handler, "not-a-number", []byte(`{"trip_id":1}`))

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "invalid subject")
}

func TestHandleStartTrip_EmptySub(t *testing.T) {
	store := &mockTripStarter{}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))

	w := tripRawRequest(t, handler, "", []byte(`{"vehicle_id":"bus-1"}`))

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "missing subject")
}

func TestHandleStartTrip_WrongContentType(t *testing.T) {
	store := &mockTripStarter{}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))

	body, _ := json.Marshal(StartTripRequest{VehicleID: "bus-1"})
	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "Content-Type must be application/json")
}

func TestHandleEndTrip_WrongContentType(t *testing.T) {
	store := &mockTripEnder{}
	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))

	body, _ := json.Marshal(EndTripRequest{TripID: 1})
	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "Content-Type must be application/json")
}

func TestHandleEndTrip_EmptySub(t *testing.T) {
	store := &mockTripEnder{}
	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))

	w := tripRawRequest(t, handler, "", []byte(`{"trip_id":1}`))

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "missing subject")
}

func TestHandleEndTrip_UnknownFields(t *testing.T) {
	store := &mockTripEnder{}
	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))

	w := tripRawRequest(t, handler, "42", []byte(`{"trip_id":1,"unknown_field":"value"}`))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "unknown field")
}

func TestHandleStartTrip_RequestBodyTooLarge(t *testing.T) {
	store := &mockTripStarter{}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))

	largeBody := `{"vehicle_id":"` + strings.Repeat("a", 4<<10) + `"}`
	w := tripRawRequest(t, handler, "42", []byte(largeBody))

	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "request body too large")
}

func TestHandleEndTrip_RequestBodyTooLarge(t *testing.T) {
	store := &mockTripEnder{}
	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))

	largeBody := `{"trip_id":1,"padding":"` + strings.Repeat("x", 2048) + `"}`
	w := tripRawRequest(t, handler, "42", []byte(largeBody))

	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "request body too large")
}

func TestHandleStartTrip_VehicleIDFormat(t *testing.T) {
	store := &mockTripStarter{trip: &store.TripResponse{
		ID:        1,
		VehicleID: strings.Repeat("a", 50),
		Status:    "active",
	}}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))

	tests := []struct {
		name        string
		vehicleID   string
		code        int
		errContains string
	}{
		{"exactly 50 chars", strings.Repeat("a", 50), http.StatusCreated, ""},
		{"too long", strings.Repeat("a", 51), http.StatusBadRequest, "at most 50 characters"},
		{"special chars", "bus@1!", http.StatusBadRequest, "alphanumeric"},
		{"spaces", "bus 1", http.StatusBadRequest, "alphanumeric"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := tripRequest(t, handler, "42", StartTripRequest{VehicleID: tc.vehicleID})
			assert.Equal(t, tc.code, w.Code)
			if tc.errContains != "" {
				assert.Contains(t, apitest.DecodeError(t, w), tc.errContains)
			}
		})
	}
}

func TestHandleStartTrip_RouteIDTooLong(t *testing.T) {
	store := &mockTripStarter{}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))
	w := tripRequest(t, handler, "42", StartTripRequest{VehicleID: "bus-1", RouteID: strings.Repeat("r", 101)})

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "route_id must be at most 100 characters")
}

func TestHandleStartTrip_GtfsTripIDTooLong(t *testing.T) {
	store := &mockTripStarter{}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))
	w := tripRequest(t, handler, "42", StartTripRequest{VehicleID: "bus-1", GtfsTripID: strings.Repeat("g", 101)})

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "gtfs_trip_id must be at most 100 characters")
}

// TestHandleStartTrip_IDLengthIsCharacters: both ids are held to 100
// characters, however many bytes each takes, and the longest fit in the body
// even in the longest form JSON has for a character.
func TestHandleStartTrip_IDLengthIsCharacters(t *testing.T) {
	const escaped = `\ud83d\ude8c`
	tests := []struct {
		name  string
		route string
		trip  string
		want  string
	}{
		{"ids as long as they may be in Devanagari", strings.Repeat("ब", 100), strings.Repeat("ब", 100), ""},
		{"ids as long as they may be, escaped", strings.Repeat(escaped, 100), strings.Repeat(escaped, 100), ""},
		{"a route id too long in Devanagari", strings.Repeat("ब", 101), "t1", "route_id must be at most 100 characters"},
		{"a trip id too long in Devanagari", "r1", strings.Repeat("ब", 101), "gtfs_trip_id must be at most 100 characters"},
		{"a trip id too long, escaped", "r1", strings.Repeat(escaped, 101), "gtfs_trip_id must be at most 100 characters"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := HandleStartTrip(&mockTripStarter{trip: &store.TripResponse{ID: 1}}, nil, apitest.NewTestTracker(t))
			body := `{"vehicle_id":"` + strings.Repeat("v", model.MaxVehicleIDLength) + `","route_id":"` + tt.route + `","gtfs_trip_id":"` + tt.trip + `"}`
			w := tripRawRequest(t, handler, "42", []byte(body))

			if tt.want != "" {
				assert.Equal(t, http.StatusBadRequest, w.Code)
				assert.Equal(t, tt.want, apitest.DecodeError(t, w))
				return
			}
			assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		})
	}
}

func TestHandleStartTrip_InternalServerError(t *testing.T) {
	store := &mockTripStarter{err: assert.AnError}
	handler := HandleStartTrip(store, nil, apitest.NewTestTracker(t))
	w := tripRequest(t, handler, "42", StartTripRequest{VehicleID: "bus-1"})

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "failed to start trip")
}

func TestHandleEndTrip_InternalServerError(t *testing.T) {
	store := &mockTripEnder{err: assert.AnError}
	handler := HandleEndTrip(store, tracking.NewTracker(5*time.Minute))
	w := tripRequest(t, handler, "42", EndTripRequest{TripID: 1})

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, apitest.DecodeError(t, w), "failed to end trip")
}

// TestHandleStartTrip_ChecksIDsAgainstSchedule rejects ids the static feed
// does not have, and a route that is not the trip's, so the feed never
// publishes a vehicle consumers cannot match.
func TestHandleStartTrip_ChecksIDsAgainstSchedule(t *testing.T) {
	catalog := testCatalog(t) // R1 runs T1 and T2; R2 runs T3
	tests := []struct {
		name, routeID, tripID string
		status                int
		message               string
	}{
		{"trip and route agree", "R1", "T1", http.StatusCreated, ""},
		{"spaces around the ids", " R1 ", " T1 ", http.StatusCreated, ""},
		{"route only", "R2", "", http.StatusCreated, ""},
		{"trip only", "", "T3", http.StatusCreated, ""},
		{"unknown route", "NOPE", "", http.StatusBadRequest, `route_id "NOPE" is not in the GTFS schedule`},
		{"unknown trip", "R1", "FAKE", http.StatusBadRequest, `gtfs_trip_id "FAKE" is not in the GTFS schedule`},
		{"trip on another route", "R1", "T3", http.StatusBadRequest, `gtfs_trip_id "T3" runs on route_id "R2", not "R1"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &mockTripStarter{trip: &store.TripResponse{ID: 1, UserID: 42, VehicleID: "bus-1", Status: "active"}}
			w := tripRequest(t, HandleStartTrip(store, catalog, apitest.NewTestTracker(t)), "42",
				StartTripRequest{VehicleID: "bus-1", RouteID: tc.routeID, GtfsTripID: tc.tripID})
			assert.Equal(t, tc.status, w.Code)
			if tc.message != "" {
				assert.Equal(t, tc.message, apitest.DecodeError(t, w))
			}
		})
	}
}

// fixtureWithTripRenamed returns the fixture feed with trip_id "from" renamed
// to "to", as an agency's next feed version often regenerates its trip ids.
func fixtureWithTripRenamed(t *testing.T, from, to string) *rider.Index {
	t.Helper()
	return ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name == "trips.txt" || name == "stop_times.txt" {
			lines := strings.Split(string(body), "\n")
			for i, line := range lines {
				fields := strings.Split(line, ",")
				for j := range fields {
					if fields[j] == from {
						fields[j] = to
					}
				}
				lines[i] = strings.Join(fields, ",")
			}
			body = []byte(strings.Join(lines, "\n"))
		}
		return body
	})
}

// TestScheduleSwapMidTrip_ReportsStillAccepted: the schedule check is made
// once, at trip start. A refresh that renames the trip while a driver is on it
// must not get their reports refused; the vehicle stays in the feed with the
// ids it started with until the trip ends.
func TestScheduleSwapMidTrip_ReportsStillAccepted(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })

	userID := storetest.SetupTripUser(t, store, "Swap Driver", "swap@test.com", "bus-swap", "Bus Swap")
	sub := strconv.FormatInt(userID, 10)
	var current atomic.Pointer[rider.Index]
	current.Store(testCatalog(t).index())
	catalog := NewGTFSCatalog(current.Load, rider.DefaultThresholds())
	catalog.now = func() time.Time { return ridertest.CatalogNow }

	w := tripRequest(t, HandleStartTrip(store, catalog, apitest.NewTestTracker(t)), sub, StartTripRequest{VehicleID: "bus-swap", RouteID: "R1", GtfsTripID: "T1"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	current.Store(fixtureWithTripRenamed(t, "T1", "T1-v2"))
	w = tripRequest(t, HandleStartTrip(store, catalog, apitest.NewTestTracker(t)), sub, StartTripRequest{VehicleID: "bus-swap", RouteID: "R1", GtfsTripID: "T1"})
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, `gtfs_trip_id "T1" is not in the GTFS schedule`, apitest.DecodeError(t, w), "the new schedule no longer has T1")

	tracker := tracking.NewTracker(5 * time.Minute)
	report := model.LocationReport{VehicleID: "bus-swap", TripID: "T1", RouteID: "R1", Latitude: 47.6, Longitude: -122.33, Timestamp: time.Now().Unix()}
	w = postLocationWithClaims(HandlePostLocation(store, tracker, auth.NewVehicleRateLimiter()), report, jwt.MapClaims{"sub": sub})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	vehicles := tracker.ActiveVehicles()
	require.Len(t, vehicles, 1)
	assert.Equal(t, "T1", vehicles[0].TripID)
}

func TestHandleStartTrip_VehicleBusyOrInactive(t *testing.T) {
	for err, message := range map[error]string{
		store.ErrVehicleBusy:     "vehicle already has an active trip",
		store.ErrVehicleInactive: "vehicle is inactive",
	} {
		w := tripRequest(t, HandleStartTrip(&mockTripStarter{err: err}, nil, apitest.NewTestTracker(t)), "42", StartTripRequest{VehicleID: "bus-1"})
		assert.Equal(t, http.StatusConflict, w.Code)
		assert.Equal(t, message, apitest.DecodeError(t, w))
	}
}

// TestHandleEndTrip_RemovesVehicleFromFeed: a bus whose trip has ended is out
// of service, so it must leave the feed now, not when its last report goes
// stale.
func TestHandleEndTrip_RemovesVehicleFromFeed(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	now := time.Now().Unix()
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", TripID: "T1", Latitude: 1, Longitude: 2, Timestamp: now})
	tracker.Update(&model.LocationReport{VehicleID: "bus-2", TripID: "T2", Latitude: 1, Longitude: 2, Timestamp: now})

	handler := HandleEndTrip(&mockTripEnder{vehicleID: "bus-1"}, tracker)
	w := tripRequest(t, handler, "42", EndTripRequest{TripID: 1})

	require.Equal(t, http.StatusOK, w.Code)
	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, "bus-2", active[0].VehicleID)
}

func TestHandleEndTrip_NotFoundLeavesFeedAlone(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})

	handler := HandleEndTrip(&mockTripEnder{err: store.ErrTripNotFound}, tracker)
	w := tripRequest(t, handler, "42", EndTripRequest{TripID: 1})

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Len(t, tracker.ActiveVehicles(), 1)
}

func ptrTo[T any](v T) *T { return &v }
