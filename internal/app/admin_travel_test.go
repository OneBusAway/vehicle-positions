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

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What a list's row and the page it opens share travels from one to the other
// when the page changes: a vehicle's or a driver's name, a trip's route. The
// browser pairs the two by a name, so the row and the page have to agree on
// it. These tests render the real pages and read what they mark.

var (
	tableRow = regexp.MustCompile(`(?s)<tr[\s>].*?</tr>`)
	anyTag   = regexp.MustCompile(`<[^>]*>`)
)

// markedWith returns, by mark, the text of each element in the HTML that
// carries the attribute: data-travel="subject" around "Bus One" gives
// {"subject": "Bus One"}. A mark used twice fails the test, since the browser
// drops the whole page change when two elements have one name.
func markedWith(t *testing.T, markup, attribute string) map[string]string {
	t.Helper()
	found := map[string]string{}
	element := regexp.MustCompile(`(?s)<([a-z0-9]+)\b[^>]*\s` + attribute + `="([a-z]+)"[^>]*>(.*?)</([a-z0-9]+)>`)
	for _, m := range element.FindAllStringSubmatch(markup, -1) {
		_, twice := found[m[2]]
		require.False(t, twice, "%s=%q is on two elements", attribute, m[2])
		found[m[2]] = strings.TrimSpace(html.UnescapeString(anyTag.ReplaceAllString(m[3], "")))
	}
	return found
}

// rowLinkingTo is the table row whose main link opens the page at path.
func rowLinkingTo(t *testing.T, page, path string) string {
	t.Helper()
	link := regexp.MustCompile(`<a class="row-link[^"]*" href="` + regexp.QuoteMeta(path) + `"`)
	for _, row := range tableRow.FindAllString(page, -1) {
		if link.MatchString(row) {
			return row
		}
	}
	require.Fail(t, "no row links to "+path)
	return ""
}

// TestTravel_ARowAndItsPageMarkTheSameThing: for a vehicle, a driver and a
// trip, the row in the list and the page it opens mark one thing each, under
// the same name and with the same words, and the stylesheet gives the page's
// mark that name for the page change.
func TestTravel_ARowAndItsPageMarkTheSameThing(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeVehicleStore(ui, newFakeVehicleStore(
		store.VehicleResponse{ID: "bus-1", Label: "Bus <One>", Active: true},
		store.VehicleResponse{ID: "bus-2", Label: "Bus Two", Active: true},
	))
	wireFakeUserStore(ui, newFakeUserStore(
		store.UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: model.RoleAdmin, Active: true},
		store.UserResponse{ID: 2, Name: "Dana Driver", Email: "dana@test.com", Role: model.RoleDriver, Active: true},
	), newFakeAssignmentStore())
	reporter, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	ui.reports = reporter
	ui.trips = &apitest.FakeTripLister{Trips: []model.TripSummary{
		{ID: trip.ID, VehicleLabel: "Bus 8", RouteID: trip.RouteID, GtfsTripID: trip.GtfsTripID, StartTime: trip.StartTime, Status: "active"},
		{ID: trip.ID + 1, VehicleLabel: "Bus 9", RouteID: trip.RouteID, GtfsTripID: trip.GtfsTripID, StartTime: trip.StartTime.Add(time.Hour), Status: "active"},
	}}
	lists := http.NewServeMux()
	registerAdminUI(lists, ui)
	tripPage := newTripDetailMux(t, &apitest.FakeTripTrailStore{Trip: &trip, Points: points}, reporter)

	wanted, _ := whereMotionIsWanted(t, builtStylesheet(t))
	tripPath := "/admin/trips/" + strconv.FormatInt(trip.ID, 10)
	for _, tc := range []struct {
		what, list, page string
		pages            *http.ServeMux
		mark, words      string
	}{
		{"a vehicle", "/admin/vehicles", "/admin/vehicles/bus-1/edit", lists, "subject", "Bus <One>"},
		{"a driver", "/admin/users", "/admin/users/2/edit", lists, "subject", "Dana Driver"},
		{"a trip", "/admin/trips", tripPath, tripPage, "mark", "1"},
	} {
		list := getAdminPage(t, lists, tc.list)
		row := markedWith(t, rowLinkingTo(t, list, tc.page), "data-travel")
		landing := markedWith(t, getAdminPage(t, tc.pages, tc.page), "data-landing")

		assert.Equal(t, map[string]string{tc.mark: tc.words}, row, "%s's row", tc.what)
		assert.Equal(t, row, landing, "%s's page marks what its row marks", tc.what)
		assert.Len(t, regexp.MustCompile(`\sdata-travel="`).FindAllString(list, -1), 2, "one mark for each of the two rows on %s, and none outside them", tc.list)
		assert.Contains(t, wanted, `[data-landing=`+tc.mark+`]{view-transition-name:`+tc.mark+`}`, "the stylesheet names %s's mark for the page change", tc.what)
	}
}

// TestTravel_AMarkAloneComesAndGoesAsThePageDoes: a page can be reached
// without its row, from the menu or the search, and then only one side has
// the mark. It must not come in some way of its own: alone, it leaves exactly
// as the page that leaves does, and comes exactly as the page that comes.
func TestTravel_AMarkAloneComesAndGoesAsThePageDoes(t *testing.T) {
	css := builtStylesheet(t)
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

// TestTravel_NothingLandsOnAPageWithNoRow: the page for a new vehicle or a
// new user has no row behind it, so its heading marks nothing.
func TestTravel_NothingLandsOnAPageWithNoRow(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeVehicleStore(ui, newFakeVehicleStore())
	wireFakeUserStore(ui, newFakeUserStore(), newFakeAssignmentStore())
	mux := http.NewServeMux()
	registerAdminUI(mux, ui)

	for _, path := range []string{"/admin/vehicles/new", "/admin/users/new", "/admin/vehicles", "/admin/more"} {
		assert.Empty(t, markedWith(t, getAdminPage(t, mux, path), "data-landing"), path)
	}
}

// TestTravel_TheHeadScriptRunsBeforeThePageIsDrawn: a page change tells a page
// it is about to be shown before the scripts at its end have run. The script
// that listens for that is in the head, where the browser runs it before it
// draws anything, so it is neither deferred nor async. The sign-in page has no
// rows and no charts, and does without it.
func TestTravel_TheHeadScriptRunsBeforeThePageIsDrawn(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeVehicleStore(ui, newFakeVehicleStore())
	mux := http.NewServeMux()
	registerAdminUI(mux, ui)
	inHead := regexp.MustCompile(`(?s)<head>.*<script([^>]*)src="` + regexp.QuoteMeta(assetURL(t, "js/early.js")) + `"([^>]*)></script>.*</head>`)

	for _, path := range []string{"/admin/more", "/admin/vehicles", "/admin/map"} {
		tag := inHead.FindStringSubmatch(getAdminPage(t, mux, path))
		require.NotNil(t, tag, "%s has the script in its head", path)
		for _, later := range []string{"defer", "async", "module"} {
			assert.NotContains(t, tag[1]+tag[2], later, path)
		}
	}

	signIn := request(mux, http.MethodGet, "/admin/login")
	require.Equal(t, http.StatusOK, signIn.Code)
	assert.NotContains(t, signIn.Body.String(), "early.js")
}

// selectorsThatSet returns every selector whose rule sets the declaration.
func selectorsThatSet(css string, declaration *regexp.Regexp) []string {
	var selectors []string
	for _, rule := range regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		if declaration.MatchString(rule[2]) {
			selectors = append(selectors, splitOutsideBrackets(rule[1])...)
		}
	}
	return selectors
}

// isList is the list inside the :is() of the one rule whose selector starts
// with prefix.
func isList(t *testing.T, css, prefix string) []string {
	t.Helper()
	rule := regexp.MustCompile(regexp.QuoteMeta(prefix)+`:is\(([^{}]*)\)\{`).FindAllStringSubmatch(css, -1)
	require.Len(t, rule, 1, "%s:is(...)", prefix)
	return splitOutsideBrackets(rule[0][1])
}

// TestTravel_AThemeChangeKeepsNoNames: light to dark cross-fades the window as
// one picture. Whatever has a name of its own for a page change would be cut
// out of that picture and faded separately, so for a theme change every one
// of them gives its name up. A part named later must be added to that rule.
func TestTravel_AThemeChangeKeepsNoNames(t *testing.T) {
	wanted, always := whereMotionIsWanted(t, builtStylesheet(t))
	named := selectorsThatSet(wanted, regexp.MustCompile(`view-transition-name:[a-z]`))
	require.GreaterOrEqual(t, len(named), 6, "the rail, the two bars, the page and the two marks")
	assert.NotContains(t, always, "view-transition-name")

	gaveUp := isList(t, wanted, "html.theming ")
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

// TestTravel_APageShownBeforeHasNoEntrances: the rows of a list rise and a
// chart draws the first time a tab shows a page. A page it has shown before,
// which the head script marks, arrives with none of that: Alerts and Feed
// health refresh themselves, and would otherwise play it all again each time.
// A new key's banner and a new row's tint mark something that just happened,
// and still play.
func TestTravel_APageShownBeforeHasNoEntrances(t *testing.T) {
	wanted, always := whereMotionIsWanted(t, builtStylesheet(t))
	assert.NotContains(t, always, "data-seen")
	assert.Regexp(t, `html\[data-seen\] :is\([^{}]*\)\{animation:none\}`, wanted)
	quiet := isList(t, wanted, "html[data-seen] ")

	entrances := map[string]bool{}
	for _, selector := range selectorsThatSet(wanted, regexp.MustCompile(`animation:[^;}]*\b(rise-in|pop-in|draw|grow-y|grow-x)\b`)) {
		entrances[selector] = true
	}
	for _, once := range []string{".float-in", ".pic.play .chip-heard"} {
		require.True(t, entrances[once], "%s is an entrance", once)
		delete(entrances, once)
		assert.False(t, slices.Contains(quiet, once), "%s still plays", once)
	}
	require.Len(t, entrances, 5, "rows, a chart's line, its last point, its bars and a share's bars")
	for selector := range entrances {
		assert.True(t, slices.Contains(quiet, selector), "%s plays again on a page shown before", selector)
	}

	// The pages that refresh themselves are marked for it: app.js reloads them, and a refresh does without
	// scripts (reloadData).
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	registerAdminUI(mux, ui)
	for _, path := range []string{"/admin/alerts", "/admin/health"} {
		page := requestAdminPage(t, mux, path).Body.String()
		assert.Contains(t, page, ` data-reload="`, path)
		assert.Contains(t, page, `<noscript><meta http-equiv="refresh" content="`, path)
	}
}

// TestTravel_TheBarsShadowFollowsTheScroll: the bar on top gains its shadow as
// the page scrolls under it. The shadow is tied to the scroll position, not to
// a clock, so it is only there for a browser that can tie it, and it changes
// opacity alone.
func TestTravel_TheBarsShadowFollowsTheScroll(t *testing.T) {
	css := builtStylesheet(t)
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
