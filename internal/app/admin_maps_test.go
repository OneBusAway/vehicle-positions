package app

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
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

// TestMaps_AVehicleFadesInAndOutWithoutDisturbingTheDots: a vehicle fades and
// grows in when it comes onto the map and out when it leaves. With many
// vehicles in a wide view each is drawn as a dot, by a transform that must
// switch at once for two hundred of them. So the fade changes the scale
// property, and never transform, and it is only for a vehicle on a map: the
// same mark stands still on the error page and on the map's empty card.
func TestMaps_AVehicleFadesInAndOutWithoutDisturbingTheDots(t *testing.T) {
	css := builtStylesheet(t)
	wanted, always := whereMotionIsWanted(t, css)

	var fades []string
	for _, rule := range regexp.MustCompile(`([^{}]*\.veh-marker[^{}]*)\{[^{}]*transition:([^;}]*)`).FindAllStringSubmatch(wanted, -1) {
		if strings.Contains(rule[1], " svg") {
			continue // the arrow's turn, which is the arrow's own
		}
		assert.True(t, strings.HasPrefix(rule[1], ".veh-icon "), "%s fades a mark that is not on a map", rule[1])
		for _, one := range splitOutsideBrackets(rule[2]) {
			property := strings.Fields(one)[0]
			assert.Contains(t, []string{"opacity", "scale"}, property, "%s changes %s", rule[1], property)
			fades = append(fades, rule[1]+" "+property)
		}
	}
	assert.ElementsMatch(t, []string{
		".veh-icon .veh-marker opacity", ".veh-icon .veh-marker scale",
		".veh-icon .veh-marker.leaving opacity", ".veh-icon .veh-marker.leaving scale",
	}, fades)
	assert.NotRegexp(t, `\.veh-marker[^{}]*\{[^{}]*transition:[^;}]*(opacity|scale)`, always, "a vehicle comes and goes at once for someone who asked for less motion")

	// The dots are a transform, so the fade leaves them alone.
	dots := regexp.MustCompile(`\.dense \.veh-marker[^{}]*\{([^{}]*)\}`).FindStringSubmatch(css)
	require.NotNil(t, dots)
	assert.Contains(t, dots[1], "transform:scale(")

	// It starts small and clear, and leaves the same way, taking no clicks on its way out.
	assert.Contains(t, wanted, "@starting-style{.veh-icon .veh-marker{opacity:0;scale:.6}}")
	leaving := ruleBody(t, "}"+wanted, ".veh-icon .veh-marker.leaving")
	for _, want := range []string{"opacity:0", "scale:.6", "pointer-events:none", "var(--t-exit)"} {
		assert.Contains(t, leaving, want)
	}
}
