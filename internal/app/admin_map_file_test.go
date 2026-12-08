package app

import (
	"html"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// siteWith is the server's whole handler, as main builds it, for an agency
// with the driver app settings app.
func siteWith(t *testing.T, app *api.DriverAppConfig) http.Handler {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(&admintest.NoopStore{}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(), admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, app, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)
	return h
}

// TestMapFile_TheServerGivesThePagesTheFileItGivesThePhones: one setting,
// MAP_PMTILES_URL, is both what GET /api/v1/map hands a driver's phone and
// what the admin's maps draw.
func TestMapFile_TheServerGivesThePagesTheFileItGivesThePhones(t *testing.T) {
	fileURL := "https://maps.example.org/agency.pmtiles"
	with := getPage(t, siteWith(t, &api.DriverAppConfig{MapPMTilesURL: &fileURL}), "/admin/map")
	require.Equal(t, http.StatusOK, with.Code)
	attr := admintest.MapFileAttr.FindStringSubmatch(with.Body.String())
	require.NotNil(t, attr)
	assert.Equal(t, fileURL, html.UnescapeString(attr[1]))

	for name, app := range map[string]*api.DriverAppConfig{"no settings": nil, "no file": {}} {
		without := getPage(t, siteWith(t, app), "/admin/map")
		require.Equal(t, http.StatusOK, without.Code, name)
		assert.NotContains(t, without.Body.String(), "data-map-file", name)
	}
}

// TestMapFile_AFirstVisitWithOne: what the live map downloads the first time
// when there is a map file, as sent to a browser that accepts gzip: the page
// and the thirteen files it names, three more than without one. The budget is
// the 140 KB of the map without a file and the budgets of those three.
func TestMapFile_AFirstVisitWithOne(t *testing.T) {
	fileURL := "https://maps.example.org/agency.pmtiles"
	h := siteWith(t, &api.DriverAppConfig{MapPMTilesURL: &fileURL})
	get := func(path string) string {
		w := getPage(t, h, path, "Accept-Encoding", "gzip")
		require.Equal(t, http.StatusOK, w.Code, path)
		require.Equal(t, "gzip", w.Header().Get("Content-Encoding"), path)
		return w.Body.String()
	}
	plain := getPage(t, h, "/admin/map")
	require.Equal(t, http.StatusOK, plain.Code)
	total := len(get("/admin/map"))
	named := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:href|src)="(/static/[^"#]+)`).FindAllStringSubmatch(plain.Body.String(), -1) {
		if !named[m[1]] {
			named[m[1]] = true
			w := getPage(t, h, m[1], "Accept-Encoding", "gzip")
			require.Equal(t, http.StatusOK, w.Code, m[1])
			total += w.Body.Len()
		}
	}
	assert.Len(t, named, 13, "the static files the live map names when there is a map file")
	assert.LessOrEqual(t, total, 193_000, "a first visit to the live map when there is a map file")
}
