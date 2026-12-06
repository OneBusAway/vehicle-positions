package app

import (
	"regexp"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMaps_AVehicleIsItsOwnLayerWhileTheMapZooms: a wheel or a flight moves
// every marker on every frame. Each is promoted to a layer of its own so the
// browser moves it without painting it again, and that must hold while the map
// zooms, when it matters most: with two hundred vehicles, losing it there cost
// 39 slow frames in one zoom out.
func TestMaps_AVehicleIsItsOwnLayerWhileTheMapZooms(t *testing.T) {
	css := admintest.BuiltStylesheet(t)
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
	css := admintest.BuiltStylesheet(t)
	wanted, always := admintest.WhereMotionIsWanted(t, css)

	var fades []string
	for _, rule := range regexp.MustCompile(`([^{}]*\.veh-marker[^{}]*)\{[^{}]*transition:([^;}]*)`).FindAllStringSubmatch(wanted, -1) {
		if strings.Contains(rule[1], " svg") {
			continue // the arrow's turn, which is the arrow's own
		}
		assert.True(t, strings.HasPrefix(rule[1], ".veh-icon "), "%s fades a mark that is not on a map", rule[1])
		for _, one := range admintest.SplitOutsideBrackets(rule[2]) {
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
