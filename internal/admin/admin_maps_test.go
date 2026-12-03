package admin

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/stretchr/testify/assert"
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
	reporter, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	tripPage := newTripDetailMux(t, &apitest.FakeTripTrailStore{Trip: &trip, Points: points}, reporter)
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
