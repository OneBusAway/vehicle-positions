package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeHistorySaver struct {
	err       error
	userID    int64
	vehicleID string
	saved     []*model.LocationReport
}

func (f *fakeHistorySaver) SaveLocationHistory(_ context.Context, userID int64, vehicleID string, points []*model.LocationReport) (int, error) {
	if f.err != nil {
		return 0, f.err
	}
	f.userID, f.vehicleID, f.saved = userID, vehicleID, points
	return len(points), nil
}

func postHistory(t *testing.T, store LocationHistorySaver, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations/history", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "42"}))
	w := httptest.NewRecorder()
	HandlePostLocationHistory(store, auth.NewKeyedRateLimiter(HistoryUploadInterval, HistoryUploadBurst, false))(w, req)
	return w
}

// An upload past the driver's budget is told when the next one will be taken.
func TestHandlePostLocationHistory_RateLimitedSaysWhenToRetry(t *testing.T) {
	handler := HandlePostLocationHistory(&fakeHistorySaver{}, auth.NewKeyedRateLimiter(HistoryUploadInterval, 1, false))
	post := func() *httptest.ResponseRecorder {
		data, err := json.Marshal(LocationHistoryRequest{VehicleID: "bus-1", Points: []HistoryPoint{historyPoint(time.Hour)}})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/locations/history", bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "42"}))
		w := httptest.NewRecorder()
		handler(w, req)
		return w
	}

	require.Equal(t, http.StatusCreated, post().Code)
	w := post()
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "5", w.Header().Get("Retry-After"))
}

func historyPoint(age time.Duration) HistoryPoint {
	return HistoryPoint{TripID: "T1", RouteID: "R1", Latitude: 47.6, Longitude: -122.33, Timestamp: time.Now().Add(-age).Unix()}
}

// TestHandlePostLocationHistory_StoresOldFixes: a fix from an hour ago, which
// the realtime endpoint refuses, is exactly what this endpoint is for.
func TestHandlePostLocationHistory_StoresOldFixes(t *testing.T) {
	store := &fakeHistorySaver{}
	w := postHistory(t, store, LocationHistoryRequest{VehicleID: "bus-1", Points: []HistoryPoint{historyPoint(time.Hour), historyPoint(59 * time.Minute)}})

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.JSONEq(t, `{"saved":2,"invalid":0,"ignored":0}`, w.Body.String())
	assert.Equal(t, int64(42), store.userID)
	assert.Equal(t, "bus-1", store.vehicleID)
	require.Len(t, store.saved, 2)
	assert.Equal(t, "42", store.saved[0].DriverID)
	assert.Equal(t, "bus-1", store.saved[0].VehicleID)

	loc := model.LocationReport{VehicleID: "bus-1", Latitude: 47.6, Longitude: -122.33, Timestamp: historyPoint(time.Hour).Timestamp}
	assert.Error(t, loc.Validate(), "the realtime endpoint still refuses the same fix")
}

func TestHandlePostLocationHistory_Rejects(t *testing.T) {
	tooMany := make([]HistoryPoint, maxHistoryBatch+1)
	for i := range tooMany {
		tooMany[i] = historyPoint(time.Minute)
	}
	tests := []struct {
		name    string
		body    LocationHistoryRequest
		message string
	}{
		{"empty batch", LocationHistoryRequest{VehicleID: "bus-1"}, "points must hold 1 to 500 fixes"},
		{"oversized batch", LocationHistoryRequest{VehicleID: "bus-1", Points: tooMany}, "points must hold 1 to 500 fixes"},
		{"no vehicle", LocationHistoryRequest{Points: []HistoryPoint{historyPoint(time.Minute)}}, "vehicle id is required"},
		{"bad vehicle", LocationHistoryRequest{VehicleID: "bus 1", Points: []HistoryPoint{historyPoint(time.Minute)}}, "vehicle id must contain only"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeHistorySaver{}
			w := postHistory(t, store, tc.body)
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, w.Body.String(), tc.message)
			assert.Nil(t, store.saved)
		})
	}
}

// TestHandlePostLocationHistory_SkipsInvalidPoints: one bad point does not cost
// the rest of the batch, which the phone deletes once it gets 201.
func TestHandlePostLocationHistory_SkipsInvalidPoints(t *testing.T) {
	store := &fakeHistorySaver{}
	tooOld := historyPoint(25 * time.Hour)
	noFix := historyPoint(time.Minute)
	noFix.Latitude, noFix.Longitude = 0, 0
	w := postHistory(t, store, LocationHistoryRequest{VehicleID: "bus-1", Points: []HistoryPoint{tooOld, historyPoint(time.Hour), noFix}})

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.JSONEq(t, `{"saved":1,"invalid":2,"ignored":0}`, w.Body.String())
	require.Len(t, store.saved, 1)
	assert.Equal(t, historyPoint(time.Hour).Timestamp, store.saved[0].Timestamp)

	store = &fakeHistorySaver{}
	w = postHistory(t, store, LocationHistoryRequest{VehicleID: "bus-1", Points: []HistoryPoint{tooOld}})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.JSONEq(t, `{"saved":0,"invalid":1,"ignored":0}`, w.Body.String())
	assert.Nil(t, store.saved, "nothing to store")
}

// TestHandlePostLocationHistory_SkipsCoarsePoints: a fix coarser than
// model.MaxAccuracy is counted apart from the invalid ones and left out, as the
// realtime endpoint leaves it out.
func TestHandlePostLocationHistory_SkipsCoarsePoints(t *testing.T) {
	store := &fakeHistorySaver{}
	coarse := historyPoint(2 * time.Minute)
	coarse.Accuracy = float64ptr(600)
	atTheLimit := historyPoint(time.Minute)
	atTheLimit.Accuracy = float64ptr(model.MaxAccuracy)
	tooOld := historyPoint(25 * time.Hour)
	tooOld.Accuracy = float64ptr(600)
	w := postHistory(t, store, LocationHistoryRequest{VehicleID: "bus-1", Points: []HistoryPoint{coarse, atTheLimit, historyPoint(time.Hour), tooOld}})

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.JSONEq(t, `{"saved":2,"invalid":1,"ignored":1}`, w.Body.String())
	require.Len(t, store.saved, 2)
	assert.Equal(t, atTheLimit.Timestamp, store.saved[0].Timestamp)

	store = &fakeHistorySaver{}
	w = postHistory(t, store, LocationHistoryRequest{VehicleID: "bus-1", Points: []HistoryPoint{coarse}})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.JSONEq(t, `{"saved":0,"invalid":0,"ignored":1}`, w.Body.String())
	assert.Nil(t, store.saved, "nothing to store, and the phone may delete the batch")
}

// TestHandlePostLocationHistory_NullReadings: a phone sends null for a reading
// it did not have, which is stored as unknown, while a real zero (due north,
// standing still) stays a zero.
func TestHandlePostLocationHistory_NullReadings(t *testing.T) {
	ts := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
	body := json.RawMessage(`{"vehicle_id":"bus-1","points":[
		{"latitude":47.6,"longitude":-122.33,"bearing":null,"speed":null,"accuracy":null,"timestamp":` + ts + `},
		{"latitude":47.6,"longitude":-122.33,"bearing":0,"speed":0,"accuracy":0,"timestamp":` + ts + `}]}`)
	store := &fakeHistorySaver{}
	w := postHistory(t, store, body)

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.JSONEq(t, `{"saved":2,"invalid":0,"ignored":0}`, w.Body.String())
	require.Len(t, store.saved, 2)
	assert.Nil(t, store.saved[0].Bearing)
	assert.Nil(t, store.saved[0].Speed)
	assert.Nil(t, store.saved[0].Accuracy)
	for _, v := range []*float64{store.saved[1].Bearing, store.saved[1].Speed, store.saved[1].Accuracy} {
		require.NotNil(t, v)
		assert.Zero(t, *v)
	}
}

func TestHandlePostLocationHistory_NotAssigned(t *testing.T) {
	w := postHistory(t, &fakeHistorySaver{err: store.ErrNotAssigned}, LocationHistoryRequest{VehicleID: "bus-9", Points: []HistoryPoint{historyPoint(time.Minute)}})
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.True(t, strings.Contains(w.Body.String(), "not assigned"))
}

func TestHandlePostLocationHistory_CountsNegativeAccuracyAsInvalid(t *testing.T) {
	store := &fakeHistorySaver{}
	bad := historyPoint(2 * time.Minute)
	bad.Accuracy = float64ptr(-1)
	good := historyPoint(time.Minute)
	good.Accuracy = float64ptr(10)

	w := postHistory(t, store, LocationHistoryRequest{VehicleID: "bus-1", Points: []HistoryPoint{bad, good}})

	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.JSONEq(t, `{"saved":1,"invalid":1,"ignored":0}`, w.Body.String())
	require.Len(t, store.saved, 1)
	assert.Equal(t, good.Timestamp, store.saved[0].Timestamp)
}

type unreadBodyReader struct {
	readCalled bool
}

func (u *unreadBodyReader) Read([]byte) (int, error) {
	u.readCalled = true
	return 0, context.Canceled
}

func TestHandlePostLocationHistory_RateLimitsBeforeDecodingBody(t *testing.T) {
	handler := HandlePostLocationHistory(&fakeHistorySaver{}, auth.NewKeyedRateLimiter(HistoryUploadInterval, 1, false))

	data, err := json.Marshal(LocationHistoryRequest{VehicleID: "bus-1", Points: []HistoryPoint{historyPoint(time.Hour)}})
	require.NoError(t, err)
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/locations/history", bytes.NewReader(data))
	req1.Header.Set("Content-Type", "application/json")
	req1 = req1.WithContext(context.WithValue(req1.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "42"}))
	w1 := httptest.NewRecorder()
	handler(w1, req1)
	require.Equal(t, http.StatusCreated, w1.Code)

	body := &unreadBodyReader{}
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/locations/history", body)
	req2.Header.Set("Content-Type", "application/json")
	req2 = req2.WithContext(context.WithValue(req2.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "42"}))
	w2 := httptest.NewRecorder()
	handler(w2, req2)

	assert.Equal(t, http.StatusTooManyRequests, w2.Code)
	assert.Equal(t, "5", w2.Header().Get("Retry-After"))
	assert.False(t, body.readCalled, "rate-limited upload must not read or decode request body")
}

func TestHandlePostLocationHistory_RejectsNullAndTrailingErrors(t *testing.T) {
	validPrefix := `{"vehicle_id":"bus-1","points":[]}`
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "top-level null",
			body: `null`,
			want: "invalid JSON: request body must contain a single JSON object",
		},
		{
			name: "top-level null with whitespace",
			body: " null \n\t",
			want: "invalid JSON: request body must contain a single JSON object",
		},
		{
			name: "trailing malformed token",
			body: validPrefix + ` x`,
			want: "invalid JSON: invalid character 'x' looking for beginning of value",
		},
		{
			name: "trailing bytes over 1 MiB cap",
			body: validPrefix + strings.Repeat(" ", 1<<20),
			want: "request body too large",
		},
		{
			name: "second JSON object",
			body: validPrefix + validPrefix,
			want: "invalid JSON: request body must contain a single JSON object and no trailing data",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeHistorySaver{}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/locations/history", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "42"}))
			w := httptest.NewRecorder()

			HandlePostLocationHistory(store, auth.NewKeyedRateLimiter(HistoryUploadInterval, HistoryUploadBurst, false))(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			var reply map[string]string
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
			assert.Equal(t, tc.want, reply["error"])
			assert.Nil(t, store.saved)
		})
	}
}
