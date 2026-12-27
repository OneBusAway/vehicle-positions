package admin

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// sharedStopIndex is the fixture schedule with the loop, route R2, starting
// at stop ST1 as well, so two routes call there.
func sharedStopIndex(t *testing.T) *rider.Index {
	t.Helper()
	return ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name != "stop_times.txt" {
			return body
		}
		return []byte(strings.Replace(string(body), "T3,25:00:00,25:00:00,LP1,1,", "T3,25:00:00,25:00:00,ST1,1,", 1))
	})
}

// printedStops is the page's stops by group: each group's title, then its
// stops as "name [routes] chosen".
func printedStops(p noticePrint) []string {
	out := make([]string, 0)
	for _, g := range p.Groups {
		title := g.Title
		if g.Badge.Name != "" {
			title = g.Badge.Name + " " + title
		}
		out = append(out, "# "+title)
		for _, s := range g.Stops {
			routes := make([]string, len(s.Routes))
			for i, r := range s.Routes {
				routes[i] = r.Name
			}
			line := s.Name + " [" + strings.Join(routes, " ") + "]"
			if s.Chosen {
				line += " chosen"
			}
			out = append(out, line)
		}
	}
	return out
}

// TestNewNoticePrint_TheStopsEachTargetReaches: the stops a notice names are
// listed first and chosen; a route it covers lists its stops one way at a
// time in the order the route calls at them, none chosen, since a detour
// rarely reaches every stop of a route. A stop is listed once, and its sheet
// names the routes the notice covers there and no other.
func TestNewNoticePrint_TheStopsEachTargetReaches(t *testing.T) {
	ix := sharedStopIndex(t)
	start, end := noticeAt(7, 6, 0), noticeAt(9, 18, 0)
	cases := []struct {
		name    string
		targets []notices.Target
		want    []string
	}{
		{"a stop: every route there", []notices.Target{{StopID: "ST1"}}, []string{"# Named in the notice", "Stop ST1 [2 1] chosen"}},
		{"a route at a stop: that route", []notices.Target{{RouteID: "R1", StopID: "ST1"}}, []string{"# Named in the notice", "Stop ST1 [1] chosen"}},
		{"a route: its stops in its order, the loop's first stop once", []notices.Target{{RouteID: "R2"}}, []string{
			"# 2 towards Loop", "Stop ST1 [2]", "Stop LP2 [2]", "Stop LP3 [2]", "Stop LP1 [2]",
		}},
		{"a route with a trip that runs with no direction: each way once", []notices.Target{{RouteID: "R1"}}, []string{
			"# 1 towards North", "Stop ST1 [1]", "Stop ST2 [1]", "Stop ST3 [1]",
		}},
		{"a stop the route also reaches is listed with what names it", []notices.Target{{RouteID: "R1"}, {StopID: "ST2"}}, []string{
			"# Named in the notice", "Stop ST2 [1] chosen", "# 1 towards North", "Stop ST1 [1]", "Stop ST3 [1]",
		}},
		{"a stop elsewhere adds no route to the route's stops", []notices.Target{{StopID: "LP2"}, {RouteID: "R1"}}, []string{
			"# Named in the notice", "Stop LP2 [2] chosen", "# 1 towards North", "Stop ST1 [1]", "Stop ST2 [1]", "Stop ST3 [1]",
		}},
		{"a route at a stop the route then reaches", []notices.Target{{RouteID: "R2", StopID: "ST1"}, {RouteID: "R1"}}, []string{
			"# Named in the notice", "Stop ST1 [2 1] chosen", "# 1 towards North", "Stop ST2 [1]", "Stop ST3 [1]",
		}},
		{"the whole network: one general sheet, no list", []notices.Target{{}}, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := newNoticePrint(aNotice(4, "DETOUR", "Diverted", start, &end, c.targets...), nil, ix, nil, "", noticeNow)
			assert.Equal(t, c.want, printedStops(p))
			assert.Equal(t, len(c.targets) == 1 && c.targets[0].Network(), p.General)
			assert.False(t, p.Ended)
			assert.Zero(t, p.Capped)
		})
	}
}

// TestNewNoticePrint_TheAdminsChoice: once the form is sent, the stops it
// names are the chosen ones, a route's included and the notice's own left
// out when untouched, and a stop the page does not offer is no sheet.
func TestNewNoticePrint_TheAdminsChoice(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	n := aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R2"})

	p := newNoticePrint(n, nil, ix, noticePrintChoice(url.Values{"pick": {"1"}, "stop": {"LP2", "ST9"}}), "", noticeNow)
	assert.Equal(t, []string{"# Named in the notice", "Stop ST2 [1]", "# 2 towards Loop", "Stop LP1 [2]", "Stop LP2 [2] chosen", "Stop LP3 [2]"}, printedStops(p))

	p = newNoticePrint(n, nil, ix, noticePrintChoice(url.Values{"pick": {"1"}}), "", noticeNow)
	assert.NotContains(t, strings.Join(printedStops(p), "\n"), "chosen", "the form sent with nothing ticked chooses nothing")

	assert.Nil(t, noticePrintChoice(url.Values{"stop": {"LP2"}}), "a stop without the form's pick is not a choice")
}

// TestNewNoticePrint_WhatHasNoSheet: an ended notice has nothing to post; a
// target the board found gone is named and has no sheet; with no schedule
// only a network notice's general sheet can be printed.
func TestNewNoticePrint_WhatHasNoSheet(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	past := noticeAt(6, 18, 0)

	ended := newNoticePrint(aNotice(4, "DETOUR", "Diverted", noticeAt(5, 6, 0), &past, notices.Target{StopID: "ST2"}), nil, ix, nil, "", noticeNow)
	assert.True(t, ended.Ended)
	assert.Empty(t, ended.Groups)
	byHand := aNotice(4, "DETOUR", "Diverted", noticeAt(5, 6, 0), nil, notices.Target{StopID: "ST2"})
	byHand.EndedAt = &past
	assert.True(t, newNoticePrint(byHand, nil, ix, nil, "", noticeNow).Ended, "ended by an admin")

	gone := []notices.Target{{StopID: "ST9"}, {RouteID: "R7"}}
	p := newNoticePrint(aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, notices.Target{StopID: "ST2"}, gone[0], gone[1]), gone, ix, nil, "", noticeNow)
	assert.Equal(t, []string{"# Named in the notice", "Stop ST2 [1] chosen"}, printedStops(p))
	assert.Equal(t, "Stop ST9 and route R7 are not in the schedule loaded now, so they have no sheet.", p.Gone)
	p = newNoticePrint(aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, gone[0]), gone[:1], ix, nil, "", noticeNow)
	assert.Equal(t, "Stop ST9 is not in the schedule loaded now, so it has no sheet.", p.Gone)
	assert.Empty(t, p.Groups)
	moved := notices.Target{RouteID: "R1", StopID: "LP2"}
	p = newNoticePrint(aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, moved), []notices.Target{moved}, ix, nil, "", noticeNow)
	assert.Empty(t, p.Groups, "a stop still there that the route no longer calls at")

	none := newNoticePrint(aNotice(4, "NO_SERVICE", "Nothing runs", noticeAt(7, 6, 0), nil, notices.Target{}), nil, nil, nil, "", noticeNow)
	assert.True(t, none.NoSchedule)
	assert.True(t, none.General, "the general sheet needs no schedule")
	assert.Empty(t, none.Groups)
	none = newNoticePrint(aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, gone[0], gone[1]), gone, nil, nil, "", noticeNow)
	assert.True(t, none.NoSchedule)
	assert.Empty(t, none.Gone, "with no schedule every target is gone, which NoSchedule already says")
}

// TestNewNoticePrint_WhatTheScheduleLeavesOut: a stop with no name is listed
// by its ID, a way with no headsign goes towards its last stop, and a stop
// only a shorter trip calls at, as on a branch, is listed after the ways.
func TestNewNoticePrint_WhatTheScheduleLeavesOut(t *testing.T) {
	edited := func(lastName string) *rider.Index {
		return ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
			text := string(body)
			switch name {
			case "trips.txt":
				text = strings.ReplaceAll(text, ",North,", ",,")
			case "stops.txt":
				text = strings.Replace(text, "ST3,Stop ST3,", "ST3,"+lastName+",", 1) + "ST4,Pine St,47.612000,-122.330000\n"
			case "stop_times.txt":
				text = strings.Replace(text, "T4,10:10:00,10:10:00,ST3,2,", "T4,10:10:00,10:10:00,ST4,2,", 1)
			}
			return []byte(text)
		})
	}
	n := aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, notices.Target{RouteID: "R1"})
	assert.Equal(t, []string{"# 1 towards Depot", "Stop ST1 [1]", "Stop ST2 [1]", "Depot [1]", "# 1 other stops", "Pine St [1]"},
		printedStops(newNoticePrint(n, nil, edited("Depot"), nil, "", noticeNow)))
	assert.Equal(t, []string{"# 1 towards Stop ST3", "Stop ST1 [1]", "Stop ST2 [1]", "Stop ST3 [1]", "# 1 other stops", "Pine St [1]"},
		printedStops(newNoticePrint(n, nil, edited(""), nil, "", noticeNow)))
}

// TestNewNoticeSheet_LongerWordsSetSmaller: the header and the description
// each take a smaller size a step at a time as they grow, so the longest
// still fits the sheet.
func TestNewNoticeSheet_LongerWordsSetSmaller(t *testing.T) {
	cases := []struct{ header, description, headerSize, textSize int }{
		{40, 300, 1, 1},
		{41, 301, 2, 2},
		{80, 600, 2, 2},
		{81, 601, 3, 3},
		{notices.MaxHeaderLength, 900, 3, 3},
		{notices.MaxHeaderLength, 901, 3, 4},
		{notices.MaxHeaderLength, notices.MaxDescriptionLength, 3, 4},
	}
	for _, c := range cases {
		n := aNotice(4, "DETOUR", strings.Repeat("a", c.header), noticeAt(7, 6, 0), nil)
		n.Description = strings.Repeat("b", c.description)
		sheet := newNoticeSheet(n, nil, noticeNow)
		assert.Equal(t, []int{c.headerSize, c.textSize}, []int{sheet.HeaderSize, sheet.TextSize}, "%d and %d letters", c.header, c.description)
	}
}

// capIndex is the fixture schedule with route R1's T1 calling at count more
// stops after its own three.
func capIndex(t *testing.T, count int) *rider.Index {
	t.Helper()
	return ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		switch name {
		case "stops.txt":
			for i := range count {
				body = fmt.Appendf(body, "C%03d,Stop C%03d,%.6f,-122.330000\n", i, i, 47.609+float64(i)*0.00001)
			}
		case "stop_times.txt":
			for i := range count {
				at := 8*3600 + 11*60 + i*5
				body = fmt.Appendf(body, "T1,%02d:%02d:%02d,%02d:%02d:%02d,C%03d,%d,\n", at/3600, at/60%60, at%60, at/3600, at/60%60, at%60, i, 4+i)
			}
		}
		return body
	})
}

// TestNewNoticePrint_ListsAtMost200Stops: a notice that reaches more stops
// than the page draws sheets for lists the first, in the order it lists
// them, and says so.
func TestNewNoticePrint_ListsAtMost200Stops(t *testing.T) {
	n := aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, notices.Target{StopID: "LP2"}, notices.Target{RouteID: "R1"})

	p := newNoticePrint(n, nil, capIndex(t, noticePrintMaxStops-4), nil, "", noticeNow)
	stops := 0
	for _, g := range p.Groups {
		stops += len(g.Stops)
	}
	assert.Equal(t, noticePrintMaxStops, stops, "LP2, ST1 to ST3 and the rest")
	assert.Zero(t, p.Capped)

	p = newNoticePrint(n, nil, capIndex(t, noticePrintMaxStops), nil, "", noticeNow)
	listed := printedStops(p)
	assert.Equal(t, noticePrintMaxStops+2, len(listed), "two headings and 200 stops")
	assert.Equal(t, "Stop LP2 [2] chosen", listed[1], "the named stop first")
	assert.Equal(t, fmt.Sprintf("Stop C%03d [1]", noticePrintMaxStops-5), listed[len(listed)-1], "the route's, in its order, up to the cap")
	assert.Equal(t, noticePrintMaxStops, p.Capped)
}

// noticePrintSite is the admin site over the fixture schedule with these
// notices open.
func noticePrintSite(t *testing.T, st *fakeNoticeStore, open ...notices.Notice) *http.ServeMux {
	t.Helper()
	return noticePrintSiteOver(t, ridertest.PlainFixtureIndex(t), st, open...)
}

// noticePrintSiteOver is the admin site over the schedule ix with these
// notices open.
func noticePrintSiteOver(t *testing.T, ix *rider.Index, st *fakeNoticeStore, open ...notices.Notice) *http.ServeMux {
	t.Helper()
	st.kept = append(st.kept, open...)
	ui := newTestAdminUI(t)
	ui.noticeStore = st
	ui.SetNotices(notices.NewBoard(open, func() *rider.Index { return ix }))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	return mux
}

func TestNoticePrintPage(t *testing.T) {
	now := time.Now()
	mux := noticePrintSite(t, &fakeNoticeStore{},
		aNotice(4, "NO_SERVICE", "Stop ST2 <b>closed</b>", now.Add(-time.Hour), nil, notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R2"}, notices.Target{StopID: "ST9"}))

	for _, role := range []string{model.RoleAdmin, model.RoleViewer} {
		t.Run(role, func(t *testing.T) {
			w := admintest.ServeAs(t, mux, role, http.MethodGet, "/admin/notices/4/print")
			require.Equal(t, http.StatusOK, w.Code)
			body := w.Body.String()
			assert.Contains(t, body, "<title>Print for stops · Vehicle Tracker</title>")
			assert.Equal(t, admintest.RailOpen, admintest.RailLink(body, "/admin/notices"))
			assert.Contains(t, body, `href="/admin/notices/4/edit"`, "the way back to the notice")
			assert.Contains(t, body, "Stop ST2 &lt;b&gt;closed&lt;/b&gt;", "the notice's words are written as words")
			assert.Contains(t, body, `<span class="pill pill-warn">No service</span>`)
			assert.Contains(t, body, "Stop ST9 is not in the schedule loaded now, so it has no sheet.")

			form, _, found := strings.Cut(body[strings.Index(body, `<form class="card np-pick"`):], "</form>")
			require.True(t, found)
			assert.Contains(t, form, `method="get" action="/admin/notices/4/print"`)
			assert.Contains(t, form, `<input type="hidden" name="pick" value="1">`)
			assert.Contains(t, form, `<input type="checkbox" name="stop" value="ST2" checked>`)
			assert.Contains(t, form, `<input type="checkbox" name="stop" value="LP1">`)
			assert.Equal(t, 4, strings.Count(form, `name="stop"`), "ST2, then the loop's three")
			assert.Contains(t, form, "<noscript>", "without a script the form is sent to choose")
		})
	}

	picked := getAdminPage(t, mux, "/admin/notices/4/print?pick=1&stop=LP1")
	assert.Contains(t, picked, `<input type="checkbox" name="stop" value="LP1" checked>`)
	assert.Contains(t, picked, `<input type="checkbox" name="stop" value="ST2">`)
}

func TestNoticePrintPage_UsesTheSelectedNoticeLanguage(t *testing.T) {
	n := aNotice(4, "DETOUR", "Detour at the library", time.Now().Add(-time.Hour), nil, notices.Target{RouteID: "R2"})
	n.Language = "en"
	n.Translations = []notices.Translation{
		{Language: "es-MX", Header: "Desvío en la biblioteca", Description: "Usa la parada <Provisional>."},
	}
	mux := noticePrintSiteOver(t, sheetIndex(t), &fakeNoticeStore{}, n)

	primary := getAdminPage(t, mux, "/admin/notices/4/print")
	assert.Contains(t, sheetFor(primary, "LP1"), `lang="en" dir="auto">Detour at the library</p>`)

	localized := getAdminPage(t, mux, "/admin/notices/4/print?language=es-mx&pick=1&stop=LP1")
	assert.Contains(t, localized, `<option value="es-MX" selected>es-MX</option>`)
	assert.Contains(t, localized, `name="stop" value="LP1" checked`)
	assert.Contains(t, localized, `name="stop" value="LP2">`)
	sheet := sheetFor(localized, "LP1")
	assert.Contains(t, sheet, `lang="es-MX" dir="auto">Desvío en la biblioteca</p>`)
	assert.Contains(t, sheet, `lang="es-MX" dir="auto">Usa la parada &lt;Provisional&gt;.</p>`)
	assert.NotContains(t, sheet, "Detour at the library")

	unknown := getAdminPage(t, mux, "/admin/notices/4/print?language=fr")
	assert.Contains(t, sheetFor(unknown, "LP1"), `lang="en" dir="auto">Detour at the library</p>`)
}

// TestNoticePrintPage_PrintCountsTheSheets: the Print button says how many
// sheets it prints, and with none chosen it cannot be pressed. A way along a
// route of more than one stop can be chosen whole.
func TestNoticePrintPage_PrintCountsTheSheets(t *testing.T) {
	mux := noticePrintSite(t, &fakeNoticeStore{},
		aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R2"}))
	printButton := regexp.MustCompile(`<button class="btn btn-primary" type="button" data-print( disabled)?>.*?<span>([^<]*)</span></button>`)
	for _, c := range []struct {
		query, label string
		disabled     bool
	}{
		{"", "Print 1 sheet", false},
		{"?pick=1&stop=LP1&stop=LP2", "Print 2 sheets", false},
		{"?pick=1", "Print sheets", true},
	} {
		body := getAdminPage(t, mux, "/admin/notices/4/print"+c.query)
		m := printButton.FindStringSubmatch(body)
		require.NotNil(t, m, c.query)
		assert.Equal(t, c.label, m[2], c.query)
		assert.Equal(t, c.disabled, m[1] != "", c.query)
		assert.Contains(t, body, assetURL(t, "js/notice_print.js"), c.query)
		assert.Equal(t, 1, strings.Count(body, `data-choose="all"`), "the loop's way; one named stop needs no Choose all")
	}
}

func TestNoticePrintPage_AnEndedNotice(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	mux := noticePrintSite(t, &fakeNoticeStore{ended: []notices.Notice{
		aNotice(5, "DETOUR", "Diverted", past.Add(-48*time.Hour), &past, notices.Target{StopID: "ST2"}),
	}})
	body := getAdminPage(t, mux, "/admin/notices/5/print")
	assert.Contains(t, body, "This notice has ended, so there is nothing to post.")
	assert.NotContains(t, body, `name="stop"`)
	assert.NotContains(t, body, "data-print", "nothing to print")
	assert.NotContains(t, body, "notice_print.js")
}

func TestNoticePrintPage_WithNoScheduleLoaded(t *testing.T) {
	open := aNotice(1, "NO_SERVICE", "Nothing runs today", time.Now().Add(-time.Hour), nil, notices.Target{})
	mux := noticePrintSiteOver(t, nil, &fakeNoticeStore{}, open)

	body := getAdminPage(t, mux, "/admin/notices/1/print")
	assert.Contains(t, body, "No schedule is loaded, so this page cannot tell which stops the notice reaches. Its sheet for the whole network can still be printed.")
	assert.Contains(t, body, "Whole network")

	// The board finds every stop and route gone with no schedule: the page
	// says so once, not again target by target.
	detour := aNotice(2, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R1"})
	mux = noticePrintSiteOver(t, nil, &fakeNoticeStore{}, detour)
	body = getAdminPage(t, mux, "/admin/notices/2/print")
	assert.Contains(t, body, "No schedule is loaded, so this page cannot tell which stops the notice reaches.")
	assert.NotContains(t, body, "not in the schedule loaded now")
	assert.Equal(t, 1, strings.Count(body, `class="banner banner-warn"`))
}

func TestNoticePrintPage_AskedForWhatIsNoNotice(t *testing.T) {
	mux := noticePrintSite(t, &fakeNoticeStore{})
	for _, id := range []string{"7", "0", "-1", "seven", "1.5"} {
		assert.Equal(t, http.StatusNotFound, requestAdminPage(t, mux, "/admin/notices/"+id+"/print").Code, id)
	}

	logs := captureLogs(t)
	mux = noticePrintSite(t, &fakeNoticeStore{err: errors.New("the database is away")})
	w := requestAdminPage(t, mux, "/admin/notices/4/print")
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "the database is away")
	assert.Contains(t, logs.String(), "notice print: get notice")
}

func TestNoticePrintPage_OnlyForTheSignedIn(t *testing.T) {
	mux := noticePrintSite(t, &fakeNoticeStore{}, aNotice(4, "DETOUR", "Diverted", time.Now(), nil, notices.Target{StopID: "ST2"}))
	for _, role := range []string{"", model.RoleDriver} {
		var cookie *http.Cookie
		if role != "" {
			cookie = admintest.CookieFor(t, role)
		}
		w := admintest.Serve(mux, "/admin/notices/4/print", cookie)
		assert.Equal(t, http.StatusSeeOther, w.Code, role)
		assert.Equal(t, admintest.LoginLocation(http.MethodGet, "/admin/notices/4/print"), w.Header().Get("Location"), role)
	}
}

// TestSheetEffects_EveryEffectHasOne: every effect a notice can have has a
// word, a tone and an icon the sprite holds, so no sheet prints a blank.
func TestSheetEffects_EveryEffectHasOne(t *testing.T) {
	sprite := string(admintest.EmbeddedStaticFiles(t)["icons.svg"])
	for _, c := range notices.Effects {
		e, ok := sheetEffects[c.Value]
		require.True(t, ok, c.Value)
		assert.NotEmpty(t, e.Word, c.Value)
		assert.Contains(t, []string{"stop", "warn", "info"}, e.Tone, c.Value)
		assert.Contains(t, sprite, `id="`+e.Icon+`"`, c.Value)
	}
	assert.Len(t, sheetEffects, len(notices.Effects), "no word for an effect a notice cannot have")
}

// TestSheetSize: a longer text is set a step smaller, a line break counting
// as the rest of a line, and a letter of any script counting once.
func TestSheetSize(t *testing.T) {
	cases := []struct {
		text string
		want int
	}{
		{"", 1},
		{strings.Repeat("a", 24), 1},
		{strings.Repeat("a", 25), 2},
		{strings.Repeat("é", 24), 1},
		{strings.Repeat("a", 40), 2},
		{strings.Repeat("a", 41), 3},
		{"a\nb", 3},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, sheetSize(c.text, 24, 40), "%q", c.text)
	}
}

// TestSheetPeriod: a sheet says its dates in full on the agency's clock, as
// it is read for days after it is printed, and says when it can come down.
func TestSheetPeriod(t *testing.T) {
	loc := noticeLoc
	sameDay, later, nextYear := noticeAt(7, 18, 0), noticeAt(9, 18, 30), time.Date(2027, 1, 4, 6, 0, 0, 0, loc)
	cases := []struct {
		name           string
		start          time.Time
		end            *time.Time
		period, remove string
	}{
		{"until further notice", noticeAt(7, 6, 0), nil, "From Mon 7 Dec 06:00 until further notice", "Take this down when the notice ends"},
		{"within a day", noticeAt(7, 6, 0), &sameDay, "Mon 7 Dec, 06:00 to 18:00", "Take this down after Mon 7 Dec 18:00"},
		{"over days", noticeAt(7, 6, 0), &later, "From Mon 7 Dec 06:00 to Wed 9 Dec 18:30", "Take this down after Wed 9 Dec 18:30"},
		{"into next year", noticeAt(28, 6, 0), &nextYear, "From Mon 28 Dec 06:00 to Mon 4 Jan 2027 06:00", "Take this down after Mon 4 Jan 2027 06:00"},
		{"on the agency's clock", noticeAt(7, 6, 0).UTC(), nil, "From Mon 7 Dec 06:00 until further notice", "Take this down when the notice ends"},
	}
	words := strings.NewReplacer("\u00a0", " ")
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.period, words.Replace(sheetPeriod(c.start, c.end, loc, noticeNow)))
			assert.Equal(t, c.remove, words.Replace(sheetTakeDown(c.end, loc, noticeNow)))
		})
	}
	assert.Equal(t, "From Mon\u00a07\u00a0Dec\u00a006:00 to Mon\u00a04\u00a0Jan\u00a02027\u00a006:00", sheetPeriod(noticeAt(7, 6, 0), &nextYear, loc, noticeNow),
		"a date never breaks across two lines")
}

// TestNewSheetQR: a link gets a code only while its modules stay coarse enough
// to scan from where a rider stands; a longer one gets its host in words.
func TestNewSheetQR(t *testing.T) {
	assert.Zero(t, newSheetQR(""), "no link, no code")
	assert.Zero(t, newSheetQR("://no scheme"), "no code for what is no link")

	link := func(n int) string {
		head := "https://metro.example.org/a/"
		return head + strings.Repeat("x", n-len(head))
	}
	fits := newSheetQR(link(84))
	require.NotNil(t, fits.Code, "84 bytes fit a code of 45 modules")
	assert.Equal(t, 45, fits.Code.Size)
	assert.Equal(t, link(84), fits.Link)
	assert.Equal(t, "metro.example.org", fits.Host)

	long := newSheetQR(link(85))
	assert.Nil(t, long.Code, "a code of 49 modules would be finer than 1.4 mm")
	assert.Equal(t, "metro.example.org", long.Host)
}

// sheetIndex is the fixture schedule with an agency of a name to escape that
// writes in Spanish, and stop ST2 with a code.
func sheetIndex(t *testing.T) *rider.Index {
	t.Helper()
	return ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		switch name {
		case "agency.txt":
			return []byte("agency_id,agency_name,agency_url,agency_timezone,agency_lang\nA,Metro <Test>,http://example.com,America/Los_Angeles,es\n")
		case "stops.txt":
			lines := strings.Split(string(body), "\n")
			for i, line := range lines {
				id, rest, ok := strings.Cut(line, ",")
				switch {
				case !ok:
				case i == 0:
					lines[i] = id + ",stop_code," + rest
				case id == "ST2":
					lines[i] = id + ",1202," + rest
				default:
					lines[i] = id + ",," + rest
				}
			}
			return []byte(strings.Join(lines, "\n"))
		}
		return body
	})
}

// sheetFor is the sheet of the stop in body, or "" when there is none.
func sheetFor(body, stopID string) string {
	_, sheet, found := strings.Cut(body, `data-stop="`+stopID+`"`)
	if !found {
		return ""
	}
	sheet, _, _ = strings.Cut(sheet, "</article>")
	return sheet
}

// TestNoticePrintPage_DrawsASheetPerStop: each listed stop has its sheet, shown
// while it is chosen, with the notice's words as words in the agency's
// language, the stop's code and the routes the notice covers there, and what
// whoever takes it down needs to know.
func TestNoticePrintPage_DrawsASheetPerStop(t *testing.T) {
	now := time.Now()
	n := aNotice(4, "DETOUR", "Diverted <b>here</b>", now.Add(-time.Hour), nil, notices.Target{StopID: "ST2"}, notices.Target{RouteID: "R2"})
	n.Description = "Board at <i>the library</i>.\nTrips run as usual."
	n.URL = "https://metro.example.org/alerts/4"
	mux := noticePrintSiteOver(t, sheetIndex(t), &fakeNoticeStore{}, n)

	body := getAdminPage(t, mux, "/admin/notices/4/print")
	assert.Equal(t, 4, strings.Count(body, `<article class="ss"`), "ST2, then the loop's three")
	st2 := sheetFor(body, "ST2")
	require.NotEmpty(t, st2)
	assert.True(t, strings.HasPrefix(st2, ` aria-label="Sheet for Stop ST2">`), "a chosen stop's sheet is shown")
	assert.Contains(t, st2, "Detour</span>")
	assert.Contains(t, st2, "Stop code 1202")
	assert.Contains(t, st2, `lang="es" dir="auto">Diverted &lt;b&gt;here&lt;/b&gt;</p>`)
	assert.Contains(t, st2, "Board at &lt;i&gt;the library&lt;/i&gt;.\nTrips run as usual.")
	code, err := drawQR(n.URL)
	require.NoError(t, err)
	viewBox := fmt.Sprintf(`viewBox="0 0 %d %d"`, code.Size, code.Size)
	assert.Contains(t, st2, `<svg `+viewBox+` shape-rendering="crispEdges" role="img" aria-label="QR code of the notice&#39;s link"><use href="#np-code"/></svg>`)
	assert.Contains(t, st2, "<b>metro.example.org</b>")
	assert.Contains(t, st2, "<span>Metro &lt;Test&gt;</span><span>Notice 4</span><span>Stop ID ST2</span>")
	assert.Contains(t, st2, "Take this down when the notice ends")
	assert.Equal(t, 1, strings.Count(st2, `class="route`), "only route 1 calls at ST2")

	assert.Equal(t, 1, strings.Count(body, `<symbol id="np-code" `+viewBox+`>`), "the code is drawn once for every sheet")
	assert.Contains(t, body, `d="`+code.Path+`"`)
	assert.Equal(t, 4, strings.Count(body, `<use href="#np-code"/>`))

	lp1 := sheetFor(body, "LP1")
	assert.Contains(t, lp1, ` hidden>`, "a stop not chosen keeps its sheet hidden")
	assert.NotContains(t, lp1, "Stop code", "no code, no line for it")
	assert.Contains(t, body, `<div class="np-none" hidden>`, "a sheet is chosen")

	none := getAdminPage(t, mux, "/admin/notices/4/print?pick=1")
	assert.Contains(t, none, `<div class="np-none">`, "with nothing chosen the paper says how to choose")
}

// TestNoticePrintPage_TheGeneralSheet: a notice on the whole network has one
// sheet that names no stop, even with no schedule loaded.
func TestNoticePrintPage_TheGeneralSheet(t *testing.T) {
	n := aNotice(4, "NO_SERVICE", "No service today", time.Now().Add(-time.Hour), nil, notices.Target{})
	body := getAdminPage(t, noticePrintSiteOver(t, nil, &fakeNoticeStore{}, n), "/admin/notices/4/print")
	assert.Equal(t, 1, strings.Count(body, `<article class="ss"`))
	general := sheetFor(body, "")
	assert.True(t, strings.HasPrefix(general, ` aria-label="Sheet for every stop">`))
	assert.Contains(t, general, "No service</span>")
	assert.NotContains(t, general, "Stop ID")
	assert.NotContains(t, general, "QR code", "no link, no code")
}

// TestNewNoticePrint_WhereTheCodesGo: the notice's own link goes on every
// sheet, drawn once; a notice with no link gives each stop's sheet the code of
// that stop's page in the rider app, and the sheet with no stop none; with no
// rider app either, no sheet has a code.
func TestNewNoticePrint_WhereTheCodesGo(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	stops := RiderStopURL("https://wayfinder.example.org/stops/1_{stop_id}")
	n := aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, notices.Target{}, notices.Target{StopID: "ST2"}, notices.Target{StopID: "LP2"})
	links := func(p noticePrint) []string {
		out := make([]string, 0)
		for _, s := range p.Sheets {
			out = append(out, s.QR.Link)
		}
		return out
	}

	n.URL = "https://metro.example.org/alerts/4"
	p := newNoticePrint(n, nil, ix, nil, stops, noticeNow)
	assert.Equal(t, []string{n.URL, n.URL, n.URL}, links(p), "the general sheet, ST2 and LP2")
	require.Len(t, p.Codes, 1, "one drawing for every sheet")
	assert.Equal(t, "np-code", p.Codes[0].ID)
	assert.Equal(t, "Scan for the latest", p.Codes[0].Caption)

	n.URL = ""
	p = newNoticePrint(n, nil, ix, nil, stops, noticeNow)
	assert.Equal(t, []string{"", "https://wayfinder.example.org/stops/1_ST2", "https://wayfinder.example.org/stops/1_LP2"}, links(p))
	assert.Nil(t, p.Sheets[0].QR.Code, "the sheet for every stop has no stop page")
	require.Len(t, p.Codes, 2)
	assert.Equal(t, []string{"np-code-1", "np-code-2"}, []string{p.Codes[0].ID, p.Codes[1].ID})
	assert.Same(t, p.Sheets[1].QR, p.Codes[0])
	assert.Equal(t, "Scan for live times", p.Codes[0].Caption)
	assert.Equal(t, "QR code of this stop's page in the rider app", p.Codes[0].Label)

	p = newNoticePrint(n, nil, ix, nil, "", noticeNow)
	assert.Equal(t, []string{"", "", ""}, links(p))
	assert.Empty(t, p.Codes)

	long := RiderStopURL("https://wayfinder.example.org/" + strings.Repeat("x", 60) + "/{stop_id}")
	p = newNoticePrint(n, nil, ix, nil, long, noticeNow)
	assert.Nil(t, p.Sheets[1].QR.Code, "too long for a code a rider can scan")
	assert.Equal(t, "wayfinder.example.org", p.Sheets[1].QR.Host)
	assert.Empty(t, p.Codes)

	sheets := []stopSheet{{StopID: ".."}, {StopID: "ST2"}}
	drawStopCodes(sheets, RiderStopURL("https://wayfinder.example.org/stops/{stop_id}"))
	assert.Nil(t, sheets[0].QR.Code, "no address reaches a stop called ..")
	assert.Empty(t, sheets[0].QR.Host, "so its sheet shows no code and no host")
	assert.NotNil(t, sheets[1].QR.Code)
}

// TestNewNoticePrint_EveryStopsOwnCode: 200 stops' codes, drawn side by side,
// each go to their own stop's page.
func TestNewNoticePrint_EveryStopsOwnCode(t *testing.T) {
	stops := RiderStopURL("https://wayfinder.example.org/stops/1_{stop_id}")
	n := aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, notices.Target{RouteID: "R1"})
	p := newNoticePrint(n, nil, capIndex(t, 250), nil, stops, noticeNow)
	require.Len(t, p.Sheets, noticePrintMaxStops)
	require.Len(t, p.Codes, noticePrintMaxStops)
	ids := make(map[string]bool)
	for _, s := range p.Sheets {
		require.NotNil(t, s.QR.Code, s.StopID)
		assert.Equal(t, stops.For(s.StopID), s.QR.Link)
		want, err := drawQR(stops.For(s.StopID))
		require.NoError(t, err)
		assert.Equal(t, want, *s.QR.Code, s.StopID)
		ids[s.QR.ID] = true
	}
	assert.Len(t, ids, noticePrintMaxStops, "each code has its own name on the page")
}

// TestNoticePrintPage_StopPageCodes: with RIDER_STOP_URL set and no link on
// the notice, each sheet shows the drawing of its own stop's page.
func TestNoticePrintPage_StopPageCodes(t *testing.T) {
	stops := RiderStopURL("https://wayfinder.example.org/stops/1_{stop_id}")
	n := aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"}, notices.Target{StopID: "LP2"})
	ix := ridertest.PlainFixtureIndex(t)
	ui := newTestAdminUI(t)
	ui.cfg.RiderStopURL = stops
	ui.noticeStore = &fakeNoticeStore{kept: []notices.Notice{n}}
	ui.SetNotices(notices.NewBoard([]notices.Notice{n}, func() *rider.Index { return ix }))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	body := getAdminPage(t, mux, "/admin/notices/4/print")

	for _, stop := range []string{"ST2", "LP2"} {
		sheet := sheetFor(body, stop)
		use := regexp.MustCompile(`<use href="#(np-code-\d+)"/>`).FindStringSubmatch(sheet)
		require.Len(t, use, 2, stop)
		code, err := drawQR(stops.For(stop))
		require.NoError(t, err)
		assert.Contains(t, body, `<symbol id="`+use[1]+`" viewBox="0 0 `+strconv.Itoa(code.Size)+` `+strconv.Itoa(code.Size)+`"><rect width="`+strconv.Itoa(code.Size)+`" height="`+strconv.Itoa(code.Size)+`" fill="#fff"/><path fill="#000" d="`+code.Path+`"/></symbol>`, stop)
		assert.Contains(t, sheet, `aria-label="QR code of this stop&#39;s page in the rider app"`)
		assert.Contains(t, sheet, `<figcaption>Scan for live times<b>wayfinder.example.org</b></figcaption>`)
	}
	assert.Equal(t, 2, strings.Count(body, "<symbol "))
}

// TestNoticeEditPage_LinksToPrintForStops: a notice that has not ended, live
// or still to start, offers its sheets to admins and viewers alike; an ended
// one has nothing to post.
func TestNoticeEditPage_LinksToPrintForStops(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	ended := aNotice(5, "DETOUR", "Over", past.Add(-48*time.Hour), &past, notices.Target{StopID: "ST2"})
	mux := noticePrintSite(t, &fakeNoticeStore{ended: []notices.Notice{ended}},
		aNotice(4, "DETOUR", "Diverted", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "ST2"}),
		aNotice(6, "DETOUR", "Diverted next week", time.Now().Add(7*24*time.Hour), nil, notices.Target{StopID: "ST2"}))
	link := func(id string) string { return `<a class="btn btn-outline" href="/admin/notices/` + id + `/print">` }

	for _, role := range []string{model.RoleAdmin, model.RoleViewer} {
		for _, id := range []string{"4", "6"} {
			w := admintest.ServeAs(t, mux, role, http.MethodGet, "/admin/notices/"+id+"/edit")
			require.Equal(t, http.StatusOK, w.Code)
			assert.Contains(t, w.Body.String(), link(id), "%s, notice %s", role, id)
		}
		w := admintest.ServeAs(t, mux, role, http.MethodGet, "/admin/notices/5/edit")
		require.Equal(t, http.StatusOK, w.Code)
		assert.NotContains(t, w.Body.String(), "/print", role)
	}
	assert.NotContains(t, getAdminPage(t, mux, "/admin/notices/new"), "/print", "a notice not yet written")
}

func TestStationNoticeOffersStationAndPrintsPlatformSheets(t *testing.T) {
	ix := ridertest.StationFixtureIndex(t)
	station := notices.Target{StopID: "TERM"}
	_, options, gone := noticeFormTargets(ix, []notices.Target{station})
	require.Empty(t, gone)
	require.NotEmpty(t, options)
	assert.Equal(t, "Union Terminal (station platforms)", options[0].Name)
	assert.True(t, options[0].Choices[0].Chosen)
	assert.Len(t, options[0].Choices, 3)

	start, end := noticeAt(7, 6, 0), noticeAt(9, 18, 0)
	notice := aNotice(4, "STOP_MOVED", "Terminal moved", start, &end, station)
	p := newNoticePrint(notice, nil, ix, nil, "", noticeNow)
	assert.Equal(t, []string{"# Named in the notice", "Stop LP1 [2] chosen", "Stop ST1 [1] chosen"}, printedStops(p))

	notice.Targets = []notices.Target{{RouteID: "R1", StopID: "TERM"}}
	p = newNoticePrint(notice, nil, ix, nil, "", noticeNow)
	assert.Equal(t, []string{"# Named in the notice", "Stop ST1 [1] chosen"}, printedStops(p))
}
