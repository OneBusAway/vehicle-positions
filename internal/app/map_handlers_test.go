package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMapRoute_Wiring drives the production mux: the route takes a driver or
// admin token, refuses a rider's, and serves the URL newMux was given.
func TestMapRoute_Wiring(t *testing.T) {
	driverToken, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	adminToken, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	riderToken, err := auth.GenerateRiderJWT("rider-1", authtest.TestSecret, time.Hour)
	require.NoError(t, err)
	mapURL := apitest.TestMapURL
	mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, &api.DriverAppConfig{MapPMTilesURL: &mapURL}, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

	tests := []struct {
		name       string
		authHeader string
		wantStatus int
		wantBody   string
	}{
		{"no token", "", http.StatusUnauthorized, `{"error":"missing or invalid authorization header"}`},
		{"rider token", "Bearer " + riderToken, http.StatusForbidden, `{"error":"forbidden"}`},
		{"driver token", "Bearer " + driverToken, http.StatusOK, `{"pmtiles_url":"` + apitest.TestMapURL + `"}`},
		{"admin token", "Bearer " + adminToken, http.StatusOK, `{"pmtiles_url":"` + apitest.TestMapURL + `"}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/map", nil)
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, tc.wantStatus, w.Code)
			assert.JSONEq(t, tc.wantBody, w.Body.String())
		})
	}
}

// TestMapRoute_RegisteredWithoutAMapFile pins the other half of the contract:
// a server with no map file still serves the route, with a null URL, so a 404
// can only mean a server older than the route.
func TestMapRoute_RegisteredWithoutAMapFile(t *testing.T) {
	driverToken, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/map", nil)
	req.Header.Set("Authorization", "Bearer "+driverToken)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"pmtiles_url":null}`, w.Body.String())
}

// TestNewHandler_PassesTheMapURLOn pins the last link before main: newHandler
// hands the URL to the mux it builds.
func TestNewHandler_PassesTheMapURLOn(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	loginLimiter := auth.NewLoginRateLimiter()
	t.Cleanup(loginLimiter.Stop)
	driverToken, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	mapURL := apitest.TestMapURL
	h, err := newHandler(&admintest.NoopStore{}, tracker, nil, loginLimiter, loginLimiter, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, &api.DriverAppConfig{MapPMTilesURL: &mapURL}, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/map", nil)
	req.Header.Set("Authorization", "Bearer "+driverToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"pmtiles_url":"`+apitest.TestMapURL+`"}`, w.Body.String())
}
