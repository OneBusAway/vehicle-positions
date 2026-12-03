package app

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTravel_AMarkAloneComesAndGoesAsThePageDoes: a page can be reached
// without its row, from the menu or the search, and then only one side has
// the mark. It must not come in some way of its own: alone, it leaves exactly
// as the page that leaves does, and comes exactly as the page that comes.
func TestTravel_AMarkAloneComesAndGoesAsThePageDoes(t *testing.T) {
	css := admintest.BuiltStylesheet(t)
	for _, side := range []string{"old", "new"} {
		page := ruleBody(t, css, "::view-transition-"+side+"(page)")
		require.Contains(t, page, "animation:")
		for _, mark := range []string{"subject", "mark"} {
			assert.Equal(t, page, ruleBody(t, css, "::view-transition-"+side+"("+mark+"):only-child"), "%s, alone, on the %s page", mark, side)
		}
	}
	// Travelling, both take the page change's time and its curve.
	for _, mark := range []string{"subject", "mark"} {
		travels := ruleBody(t, css, "::view-transition-group("+mark+")")
		assert.Contains(t, travels, "animation-duration:var(--t-page)", mark)
		assert.Contains(t, travels, "animation-timing-function:var(--ease-enter)", mark)
	}
}

// TestTravel_AThemeChangeKeepsNoNames: light to dark cross-fades the window as
// one picture. Whatever has a name of its own for a page change would be cut
// out of that picture and faded separately, so for a theme change every one
// of them gives its name up. A part named later must be added to that rule.
func TestTravel_AThemeChangeKeepsNoNames(t *testing.T) {
	wanted, always := admintest.WhereMotionIsWanted(t, admintest.BuiltStylesheet(t))
	named := admintest.SelectorsThatSet(wanted, regexp.MustCompile(`view-transition-name:[a-z]`))
	require.GreaterOrEqual(t, len(named), 6, "the rail, the two bars, the page and the two marks")
	assert.NotContains(t, always, "view-transition-name")

	gaveUp := admintest.IsList(t, wanted, "html.theming ")
	assert.Regexp(t, `html\.theming :is\([^{}]*\)\{view-transition-name:none\}`, wanted)
	for _, selector := range named {
		if strings.HasPrefix(selector, "html.theming ") {
			continue
		}
		// [data-landing] covers each of [data-landing=subject] and [data-landing=mark].
		covered := slices.Contains(gaveUp, selector) || (strings.HasPrefix(selector, "[data-landing=") && slices.Contains(gaveUp, "[data-landing]"))
		assert.True(t, covered, "%s keeps its name through a theme change", selector)
	}
}

// TestTravel_TheBarsShadowFollowsTheScroll: the bar on top gains its shadow as
// the page scrolls under it. The shadow is tied to the scroll position, not to
// a clock, so it is only there for a browser that can tie it, and it changes
// opacity alone.
func TestTravel_TheBarsShadowFollowsTheScroll(t *testing.T) {
	css := admintest.BuiltStylesheet(t)
	tied := regexp.MustCompile(`@supports \(animation-timeline:scroll\(\)\)\{((?:[^{}]*\{[^{}]*\})*)\}`).FindStringSubmatch(css)
	require.NotNil(t, tied)
	shadow := ruleBody(t, "}"+tied[1], ".topbar:after")
	assert.Contains(t, shadow, "animation-timeline:scroll(root)")
	assert.Contains(t, shadow, "opacity:0", "no shadow until the page has scrolled")
	assert.Contains(t, shadow, "pointer-events:none")
	assert.Regexp(t, `animation:[^;}]*\bbar-shadow\b`, shadow)
	assert.Contains(t, css, "@keyframes bar-shadow{to{opacity:1}}")
	assert.NotContains(t, strings.Replace(css, tied[0], "", 1), "animation-timeline", "nothing outside the check asks for a scroll timeline")
	// Drawn with a tint that is set for light and for both ways to dark.
	assert.Contains(t, shadow, "var(--bar-shade)")
	assert.Len(t, regexp.MustCompile(`--bar-shade:#[0-9a-f]{4,8}`).FindAllString(css, -1), 3)
}
