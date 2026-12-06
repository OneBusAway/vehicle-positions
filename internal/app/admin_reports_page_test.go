package app

import (
	"net/http"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newReportsHandler is the server's whole handler, admin UI on, with r as its
// reporter.
func newReportsHandler(t *testing.T, r *reporting.ServiceReporter) http.Handler {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	h, err := newHandler(&admintest.NoopStore{}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), r, feedhealth.NewFeedHealth(time.Now))
	require.NoError(t, err)
	return h
}

func TestReportsPage_SignedOut(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	h := newReportsHandler(t, r)

	page := admintest.Serve(h, "/admin/reports?date=2026-09-02", nil)
	assert.Equal(t, http.StatusSeeOther, page.Code)
	assert.Equal(t, admintest.LoginLocation(http.MethodGet, "/admin/reports?date=2026-09-02"), page.Header().Get("Location"))

	api := admintest.Serve(h, "/api/v1/admin/reports/service?date=2026-09-02&format=csv", nil)
	assert.Equal(t, http.StatusUnauthorized, api.Code)
	assert.Zero(t, store.Reads, "nothing is worked out for a visitor who is not signed in")
}

func TestReportsPage_SignedIn(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	h := newReportsHandler(t, r)
	admin := admintest.CookieFor(t, "admin")

	rec := admintest.Serve(h, "/admin/reports?date=2026-09-02", admin)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "<title>Analytics · Vehicle Tracker</title>")
	assert.Contains(t, body, `<h1 class="topbar-title">Analytics</h1>`)
	assert.Equal(t, admintest.RailOpen, admintest.RailLink(body, "/admin/reports"), "the menu marks Analytics as the page open")
	assert.Contains(t, body, "On time was 78% over the 7 days to Wednesday 2 September")
	assert.Contains(t, body, "Straight</a>")
	assert.Contains(t, body, "64.3%")
	assert.Contains(t, body, `<div class="tip" id="tip" aria-hidden="true"></div>`)

	rec = admintest.Serve(h, "/admin/reports?date=2026-09-02&route_id=R1", admin)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `href="/admin/trips/1"`)

	rec = admintest.Serve(h, "/admin/reports?date=13-11-2026", admin)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "Date must be YYYY-MM-DD.")

	// The page's Download CSV link goes to the API, which takes the same
	// session cookie.
	rec = admintest.Serve(h, "/api/v1/admin/reports/service?date=2026-09-02&format=csv", admin)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/csv", rec.Header().Get("Content-Type"))
}

func TestReportsPage_DriverSession(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	h := newReportsHandler(t, r)

	page := admintest.Serve(h, "/admin/reports", admintest.CookieFor(t, "driver"))
	assert.Equal(t, http.StatusSeeOther, page.Code)
	api := admintest.Serve(h, "/api/v1/admin/reports/service", admintest.CookieFor(t, "driver"))
	assert.Equal(t, http.StatusForbidden, api.Code)
	assert.Zero(t, store.Reads)
}
