package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestViewer_ThroughTheServer is the whole path against the database: a
// viewer signs in to the admin and through the API, reads both, and every
// change it tries, on a page, in the admin API or as a driver, is refused
// with nothing saved and nothing recorded.
func TestViewer_ThroughTheServer(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	_, err := store.CreateUser(ctx, "Vic", "aud-vic@example.org", "a-password", model.RoleViewer)
	require.NoError(t, err)
	_, err = store.CreateVehicle(ctx, "aud-v", "Bus 7", "")
	require.NoError(t, err)

	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(serverStore{store, &admintest.NoopStore{}}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(store, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// The admin's sign-in form.
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader("email=aud-vic%40example.org&password=a-password"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := serve(req)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	require.Len(t, w.Result().Cookies(), 1)
	session := w.Result().Cookies()[0]

	// The JSON API's sign-in.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"aud-vic@example.org","password":"a-password"}`))
	req.Header.Set("Content-Type", "application/json")
	w = serve(req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var login auth.LoginResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&login))
	bearer := "Bearer " + login.AccessToken

	// Signed in, and the sign-ins recorded, so from here nothing should be.
	before := storetest.AuditFixtureState(t, store)

	req = httptest.NewRequest(http.MethodGet, "/admin/vehicles", nil)
	req.AddCookie(session)
	w = serve(req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Bus 7")
	assert.Empty(t, writeControls(w.Body.String()))

	req = httptest.NewRequest(http.MethodPost, "/admin/vehicles", strings.NewReader("id=aud-new&label=New"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(session)
	w = serve(req)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), "Your account can look but not change")

	// The JSON API, with the token its sign-in gave.
	for _, tc := range []struct {
		method, path, body string
		want               int
		wantError          string
	}{
		{http.MethodGet, "/api/v1/admin/vehicles/aud-v", "", http.StatusOK, ""},
		{http.MethodPost, "/api/v1/admin/vehicles", `{"id":"aud-api","label":"API"}`, http.StatusForbidden, "admin access required"},
		{http.MethodDelete, "/api/v1/admin/vehicles/aud-v", "", http.StatusForbidden, "admin access required"},
		{http.MethodPost, "/api/v1/trips/start", `{"vehicle_id":"aud-v","route_id":"R1"}`, http.StatusForbidden, "forbidden"},
		{http.MethodPost, "/api/v1/locations", `{"vehicle_id":"aud-v","latitude":47.6,"longitude":-122.3,"timestamp":1}`, http.StatusForbidden, "forbidden"},
	} {
		req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", bearer)
		w = serve(req)
		assert.Equal(t, tc.want, w.Code, "%s %s: %s", tc.method, tc.path, w.Body.String())
		if tc.wantError != "" {
			assert.Equal(t, tc.wantError, apitest.DecodeError(t, w), "%s %s", tc.method, tc.path)
		}
	}

	assert.Equal(t, before, storetest.AuditFixtureState(t, store), "nothing a viewer tried was saved or recorded")
	exists, err := store.VehicleExists(ctx, "aud-new")
	require.NoError(t, err)
	assert.False(t, exists)
}
