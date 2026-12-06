package admin

import (
	"html"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With a map file (MAP_PMTILES_URL) the admin's two maps draw it, and without
// one they draw OpenStreetMap's tiles as before. The pages decide what a
// browser downloads and what their scripts are told, so these tests render
// the real pages, with a file and without, and read what they load.
var (
	mapElement  = regexp.MustCompile(`<div id="(?:main-map|trip-map)"[^>]*>`)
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
		ui.mapFile = NewMapFile(&fileURL)
	}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	return map[string]string{
		"js/map.js":         getAdminPage(t, mux, "/admin/map"),
		"js/trip_detail.js": getAdminPage(t, mux, "/admin/trips/"+strconv.FormatInt(trip.ID, 10)),
	}
}

func TestNewMapFile(t *testing.T) {
	assert.Equal(t, MapFile{}, NewMapFile(nil), "no file set")
	for _, tc := range []struct{ url, origin string }{
		{"https://maps.example.org/agency.pmtiles", "https://maps.example.org"},
		{"https://storage.example.org:8443/a/b/agency.pmtiles?v=2&x=1", "https://storage.example.org:8443"},
		{"http://127.0.0.1:8092/smoke.pmtiles", "http://127.0.0.1:8092"},
	} {
		url := tc.url
		assert.Equal(t, MapFile{URL: tc.url, Origin: tc.origin}, NewMapFile(&url))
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
		attr := admintest.MapFileAttr.FindStringSubmatch(element)
		require.NotNil(t, attr, "%s: the map's element names the file", own)
		assert.Equal(t, fileURL, html.UnescapeString(attr[1]), own)
		assert.Equal(t, 1, strings.Count(page, "data-map-file"), "%s: and nothing else does", own)

		assert.Equal(t, []string{`<link rel="preconnect" href="https://storage.example.org:8443" crossorigin>`}, preconnects.FindAllString(page, -1), own)
	}
}
