package app

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestHandler(t *testing.T, enabled bool) http.Handler {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	h, err := newHandler(&admintest.NoopStore{}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(), admin.AdminUIConfig{Enabled: enabled, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)
	return h
}

func TestNewHandlerServesAPIAndAdmin(t *testing.T) {
	h := newTestHandler(t, true)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	req = httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code, "admin page redirects to login when unauthenticated")
}

func TestNewHandlerAdminDisabled(t *testing.T) {
	h := newTestHandler(t, false)
	req := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestNewHandlerCSRFRejectsCrossOriginPost(t *testing.T) {
	h := newTestHandler(t, true)
	form := url.Values{"email": {"a@b.c"}, "password": {"x"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code, "cross-site browser POST must be rejected")
}

func TestNewHandlerCSRFAllowsHeaderlessClients(t *testing.T) {
	h := newTestHandler(t, true)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"a@b.c","password":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.NotEqual(t, http.StatusForbidden, w.Code, "non-browser clients (no Sec-Fetch-Site/Origin) pass CSRF")
}

// TestAdminScriptsPutStopNamesInAsText: Leaflet writes a tooltip given as a
// string with innerHTML, so a stop name from the GTFS feed must reach
// bindTooltip as an element that holds it as text, never as a string.
func TestAdminScriptsPutStopNamesInAsText(t *testing.T) {
	h := newTestHandler(t, true)
	// A first argument that is a string literal, or a bare name or property
	// ending at the comma or the closing parenthesis.
	stringArg := regexp.MustCompile(`bindTooltip\(\s*(?:["'\x60]|[\w$.]+\s*[,)])`)
	for _, path := range []string{"/static/js/map.js", "/static/js/trip_detail.js"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, path)
		script := w.Body.String()
		require.Contains(t, script, "bindTooltip(", path)
		assert.Empty(t, stringArg.FindAllString(script, -1), "%s passes bindTooltip a string", path)
	}
}

// TestAdminScriptsNeverSpreadIntoMathMaxOrMin: Math.max(...list) passes every
// item as an argument, and a trail of over about 100,000 reports runs out of
// stack with a RangeError. A reduce has no limit.
func TestAdminScriptsNeverSpreadIntoMathMaxOrMin(t *testing.T) {
	h := newTestHandler(t, true)
	spread := regexp.MustCompile(`Math\.(?:max|min)\([^;]*?\.\.\.`)
	for _, path := range []string{"/static/js/app.js", "/static/js/line.js", "/static/js/map.js", "/static/js/trip_detail.js"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, path)
		assert.Empty(t, spread.FindAllString(w.Body.String(), -1), "%s spreads a list into Math.max or Math.min", path)
	}
}

// TestAdminMapScriptFollowsOSMTilePolicy pins what the maps owe
// OpenStreetMap's tile usage policy
// (https://operations.osmfoundation.org/policies/tiles/), read through the
// production handler so it also covers that the script is served: the one tile
// URL the policy allows, a credit that links to the licence, and a Referer on
// every tile request. maps.js sets up the tiles of both maps.
func TestAdminMapScriptFollowsOSMTilePolicy(t *testing.T) {
	h := newTestHandler(t, true)
	req := httptest.NewRequest(http.MethodGet, "/static/js/maps.js", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	script := w.Body.String()

	for _, want := range []string{
		`var TILES = "https://tile.openstreetmap.org/{z}/{x}/{y}.png"`,
		`L.tileLayer(TILES, {`,
		`<a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>`,
		`REFERRER = "strict-origin-when-cross-origin"`,
		`referrerPolicy: REFERRER,`,
	} {
		// Not assert.Contains: on failure it prints the whole script.
		assert.True(t, strings.Contains(script, want), "maps.js is missing %s", want)
	}
}
