package main

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The live map and a trip's map are set up by one script, maps.js: their
// tiles, how the wheel zooms them and how they fly. These tests render the two
// pages and read what they load. What the script does on a map is checked in a
// real browser, which a Go test cannot be.

// deferredScripts is the scripts a page loads with defer, in the order it
// names them, which is the order a browser runs them in. The version in each
// address is left out.
func deferredScripts(page string) []string {
	var names []string
	for _, tag := range regexp.MustCompile(`<script src="/static/[0-9a-f]+/([^"]+)"([^>]*)></script>`).FindAllStringSubmatch(page, -1) {
		if strings.Contains(tag[2], "defer") {
			names = append(names, tag[1])
		}
	}
	return names
}

// TestMaps_BothPagesRunTheSharedSetupBeforeTheirOwnScript: a map page's own
// script makes its map with maps.js, and maps.js makes it with Leaflet, so the
// three have to run in that order. The shell's script comes before all of
// them, since the live map asks through it.
func TestMaps_BothPagesRunTheSharedSetupBeforeTheirOwnScript(t *testing.T) {
	reporter, _, ix := newFixtureReporter(t, reportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	tripPage := newTripDetailMux(t, &fakeTripTrailStore{trip: &trip, points: points}, reporter)
	_, shell := newShellMux(t)

	for _, tc := range []struct {
		mux  *http.ServeMux
		path string
		own  string
	}{
		{shell, "/admin/map", "js/map.js"},
		{tripPage, "/admin/trips/" + strconv.FormatInt(trip.ID, 10), "js/trip_detail.js"},
	} {
		assert.Equal(t, []string{"js/app.js", "vendor/leaflet/leaflet.js", "js/maps.js", tc.own}, deferredScripts(getAdminPage(t, tc.mux, tc.path)), tc.path)
	}
	// A page with no map loads none of it.
	assert.Equal(t, []string{"js/app.js"}, deferredScripts(getAdminPage(t, shell, "/admin/more")))
}

// TestMaps_AVehicleIsItsOwnLayerWhileTheMapZooms: a wheel or a flight moves
// every marker on every frame. Each is promoted to a layer of its own so the
// browser moves it without painting it again, and that must hold while the map
// zooms, when it matters most: with two hundred vehicles, losing it there cost
// 39 slow frames in one zoom out.
func TestMaps_AVehicleIsItsOwnLayerWhileTheMapZooms(t *testing.T) {
	css := builtStylesheet(t)
	var promoted []string
	for _, rule := range regexp.MustCompile(`([^{}]+)\{[^{}]*will-change:transform[^{}]*\}`).FindAllStringSubmatch(css, -1) {
		if strings.Contains(rule[1], "veh-icon") {
			promoted = append(promoted, rule[1])
		}
	}
	require.Equal(t, []string{".page-map .leaflet-marker-icon.veh-icon"}, promoted)
	assert.NotContains(t, promoted[0], ":not(", "whatever the map is doing")
}
