package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth/feedhealthtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newHealthTestHandler builds the full handler, admin UI and /metrics
// included, around a feedhealth.FeedHealth the test fills in.
func newHealthTestHandler(t *testing.T, health *feedhealth.FeedHealth) http.Handler {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	h, err := newHandler(&admintest.NoopStore{}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, apitest.TestMetricsToken, nil, nil, nil,
		alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, health, nil)
	require.NoError(t, err)
	return h
}

func TestHealthPage_ServedPageAgreesWithTheAPI(t *testing.T) {
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	health := feedhealth.NewFeedHealth(clock.Now)
	for range 7 {
		feedhealthtest.Record(health, feedhealth.HealthReports, http.StatusCreated)
	}
	feedhealthtest.Record(health, feedhealth.HealthReports, http.StatusConflict)
	feedhealthtest.Record(health, feedhealth.HealthReports, http.StatusInternalServerError)
	feedhealthtest.Record(health, feedhealth.HealthFeed, http.StatusUnauthorized)
	h := newHealthTestHandler(t, health)

	req := httptest.NewRequest(http.MethodGet, "/admin/health", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, w.Header().Get("Refresh"))
	page := w.Body.String()
	assert.Contains(t, page, `data-reload="60"`)
	assert.Contains(t, page, `<noscript><meta http-equiv="refresh" content="60; url=/admin/health"></noscript>`)
	assert.Contains(t, page, "<title>Feed health")

	adminToken, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/health", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var api feedhealth.FeedHealthResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &api))

	p := api.LastHour
	want := []string{
		admintest.HealthCountText(p.Reports.Accepted), admintest.HealthCountText(p.Reports.Ignored),
		admintest.HealthCountText(p.Reports.Invalid), admintest.HealthCountText(p.Reports.Unauthorized),
		admintest.HealthCountText(p.Reports.RateLimited), admintest.HealthCountText(p.Reports.ServerError),
		admintest.HealthCountText(p.Feed.Served), admintest.HealthCountText(p.Feed.Refused), admintest.HealthCountText(p.Feed.Invalid), admintest.HealthCountText(p.Feed.ServerError),
	}
	require.Equal(t, []string{"7", "0", "1", "0", "0", "1", "0", "1", "0", "0"}, want)
	assert.Equal(t, want, admintest.HealthColumn(admintest.HealthTableRows(t, page, "health-summary"), 0))
	assert.Contains(t, page, "22.2% of reports, mostly invalid")
	assert.Contains(t, page, `<h1 class="topbar-title">Feed health</h1>`)
	assert.Contains(t, page, `<h2 class="h1">The server failed 1 request in the last hour</h2>`)
	assert.Contains(t, page, `<div class="tip" id="tip" aria-hidden="true"></div>`)
}

func TestHealthPage_SignedOutIsRefused(t *testing.T) {
	health := feedhealth.NewFeedHealth(feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart).Now)
	h := newHealthTestHandler(t, health)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/health", nil))
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, admintest.LoginLocation(http.MethodGet, "/admin/health"), w.Header().Get("Location"))

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/health", nil))
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.NotContains(t, w.Body.String(), "last_hour")
}

func TestHealthPage_DaysFromTheQuery(t *testing.T) {
	health := feedhealth.NewFeedHealth(feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart).Now)
	h := newHealthTestHandler(t, health)

	for query, want := range map[string]string{
		"?days=7":  "Last 7 days",
		"?days=30": "Last 24 hours",
		"":         "Last 24 hours",
	} {
		req := httptest.NewRequest(http.MethodGet, "/admin/health"+query, nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, query)
		assert.Contains(t, w.Body.String(), `<h3 id="health-hours" class="h2" style="flex:1;margin:0">`+want+`</h3>`, query)
	}
}
