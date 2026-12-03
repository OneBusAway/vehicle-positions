package app

import (
	"html"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// With a map file (MAP_PMTILES_URL) the admin's two maps draw it, and without
// one they draw OpenStreetMap's tiles as before. The pages decide what a
// browser downloads and what their scripts are told, so these tests render
// the real pages, with a file and without, and read what they load.

var (
	mapElement  = regexp.MustCompile(`<div id="(?:main-map|trip-map)"[^>]*>`)
	mapFileAttr = regexp.MustCompile(`\sdata-map-file="([^"]*)"`)
	preconnects = regexp.MustCompile(`<link rel="preconnect" href="[^"]*"[^>]*>`)
)

// The map file's own scripts, in the order a page has to run them: the reader,
// what draws with it, and the script that puts the two on the map.
var mapFileScripts = []string{"vendor/pmtiles/pmtiles.js", "vendor/protomaps-leaflet/protomaps-leaflet.js", "js/map-file.js"}

// mapPages renders the live map and a trip's page for an agency with the map
// file at fileURL, or with none when it is empty. They come back by the script
// each page ends with.
func mapPages(t *testing.T, fileURL string) map[string]string {
	t.Helper()
	reporter, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	ui := newTestAdminUI(t)
	ui.tripTrails = &apitest.FakeTripTrailStore{Trip: &trip, Points: points}
	ui.reports = reporter
	if fileURL != "" {
		ui.mapFile = newMapFile(&fileURL)
	}
	mux := http.NewServeMux()
	registerAdminUI(mux, ui)
	return map[string]string{
		"js/map.js":         getAdminPage(t, mux, "/admin/map"),
		"js/trip_detail.js": getAdminPage(t, mux, "/admin/trips/"+strconv.FormatInt(trip.ID, 10)),
	}
}

func TestNewMapFile(t *testing.T) {
	assert.Equal(t, mapFile{}, newMapFile(nil), "no file set")
	for _, tc := range []struct{ url, origin string }{
		{"https://maps.example.org/agency.pmtiles", "https://maps.example.org"},
		{"https://storage.example.org:8443/a/b/agency.pmtiles?v=2&x=1", "https://storage.example.org:8443"},
		{"http://127.0.0.1:8092/smoke.pmtiles", "http://127.0.0.1:8092"},
	} {
		url := tc.url
		assert.Equal(t, mapFile{URL: tc.url, Origin: tc.origin}, newMapFile(&url))
	}
}

// TestMapFile_WithoutOneThePagesLoadWhatTheyAlwaysDid: an agency with no map
// file pays nothing for the feature. Its map pages name none of the map
// file's scripts, tell their script of no file, and open their early
// connection to the tile server.
func TestMapFile_WithoutOneThePagesLoadWhatTheyAlwaysDid(t *testing.T) {
	for own, page := range mapPages(t, "") {
		assert.Equal(t, []string{"js/app.js", "vendor/leaflet/leaflet.js", "js/maps.js", own}, deferredScripts(page), own)
		element := mapElement.FindString(page)
		require.NotEmpty(t, element, own)
		assert.NotContains(t, element, "data-map-file", own)
		assert.Equal(t, []string{`<link rel="preconnect" href="https://tile.openstreetmap.org">`}, preconnects.FindAllString(page, -1), own)
	}
}

// TestMapFile_WithOneThePagesLoadWhatDrawsItBeforeTheSharedSetup: maps.js asks
// map-file.js for the map's layer, map-file.js draws with protomaps-leaflet
// and reads with the PMTiles reader, and all of it stands on Leaflet. So with
// a map file both pages run those scripts in that order, between Leaflet and
// maps.js.
func TestMapFile_WithOneThePagesLoadWhatDrawsItBeforeTheSharedSetup(t *testing.T) {
	static, err := embeddedStatic()
	require.NoError(t, err)
	for own, page := range mapPages(t, "https://maps.example.org/agency.pmtiles") {
		want := slices.Concat([]string{"js/app.js", "vendor/leaflet/leaflet.js"}, mapFileScripts, []string{"js/maps.js", own})
		assert.Equal(t, want, deferredScripts(page), own)
	}
	for _, name := range mapFileScripts {
		_, err := static.url(name)
		assert.NoError(t, err, "%s is a file the server has", name)
	}
}

// TestMapFile_ThePagesTellTheirScriptWhereTheFileIs: the address reaches the
// page's script whole, on the map's own element, whatever characters it has.
// The early connection is to the file's host, as a script reads it (without
// credentials), and no longer to the tile server.
func TestMapFile_ThePagesTellTheirScriptWhereTheFileIs(t *testing.T) {
	const fileURL = `https://storage.example.org:8443/maps/agency.pmtiles?v=2&sig=a"b<c`
	for own, page := range mapPages(t, fileURL) {
		element := mapElement.FindString(page)
		require.NotEmpty(t, element, own)
		attr := mapFileAttr.FindStringSubmatch(element)
		require.NotNil(t, attr, "%s: the map's element names the file", own)
		assert.Equal(t, fileURL, html.UnescapeString(attr[1]), own)
		assert.Equal(t, 1, strings.Count(page, "data-map-file"), "%s: and nothing else does", own)

		assert.Equal(t, []string{`<link rel="preconnect" href="https://storage.example.org:8443" crossorigin>`}, preconnects.FindAllString(page, -1), own)
	}
}

// siteWith is the server's whole handler, as main builds it, for an agency
// with the driver app settings app.
func siteWith(t *testing.T, app *api.DriverAppConfig) http.Handler {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(&noopStore{}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(), adminUIConfig{enabled: true, stalenessThreshold: 5 * time.Minute}, false, "", nil, nil, app, alerting.NewAlertWatcher(&noopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now))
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
	attr := mapFileAttr.FindStringSubmatch(with.Body.String())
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
// and the twelve files it names, three more than without one. The budget is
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
	assert.Len(t, named, 12, "the static files the live map names when there is a map file")
	assert.LessOrEqual(t, total, 193_000, "a first visit to the live map when there is a map file")
}
