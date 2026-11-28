package main

import (
	"html"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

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
		VehicleResponse{ID: "bus-1", Label: "Bus <One>", Active: true},
		VehicleResponse{ID: "bus-2", Label: "Bus Two", Active: true},
	))
	wireFakeUserStore(ui, newFakeUserStore(
		UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: roleAdmin, Active: true},
		UserResponse{ID: 2, Name: "Dana Driver", Email: "dana@test.com", Role: roleDriver, Active: true},
	), newFakeAssignmentStore())
	reporter, _, ix := newFixtureReporter(t, reportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	ui.reports = reporter
	ui.trips = &fakeTripLister{trips: []TripSummary{
		{ID: trip.ID, VehicleLabel: "Bus 8", RouteID: trip.RouteID, GtfsTripID: trip.GtfsTripID, StartTime: trip.StartTime, Status: "active"},
		{ID: trip.ID + 1, VehicleLabel: "Bus 9", RouteID: trip.RouteID, GtfsTripID: trip.GtfsTripID, StartTime: trip.StartTime.Add(time.Hour), Status: "active"},
	}}
	lists := http.NewServeMux()
	registerAdminUI(lists, ui)
	tripPage := newTripDetailMux(t, &fakeTripTrailStore{trip: &trip, points: points}, reporter)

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
