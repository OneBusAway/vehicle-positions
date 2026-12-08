package admin

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
			p := newNoticePrint(aNotice(4, "DETOUR", "Diverted", start, &end, c.targets...), nil, ix, nil, noticeNow)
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

	p := newNoticePrint(n, nil, ix, noticePrintChoice(url.Values{"pick": {"1"}, "stop": {"LP2", "ST9"}}), noticeNow)
	assert.Equal(t, []string{"# Named in the notice", "Stop ST2 [1]", "# 2 towards Loop", "Stop LP1 [2]", "Stop LP2 [2] chosen", "Stop LP3 [2]"}, printedStops(p))

	p = newNoticePrint(n, nil, ix, noticePrintChoice(url.Values{"pick": {"1"}}), noticeNow)
	assert.NotContains(t, strings.Join(printedStops(p), "\n"), "chosen", "the form sent with nothing ticked chooses nothing")

	assert.Nil(t, noticePrintChoice(url.Values{"stop": {"LP2"}}), "a stop without the form's pick is not a choice")
}

// TestNewNoticePrint_WhatHasNoSheet: an ended notice has nothing to post; a
// target the board found gone is named and has no sheet; with no schedule
// only a network notice's general sheet can be printed.
func TestNewNoticePrint_WhatHasNoSheet(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	past := noticeAt(6, 18, 0)

	ended := newNoticePrint(aNotice(4, "DETOUR", "Diverted", noticeAt(5, 6, 0), &past, notices.Target{StopID: "ST2"}), nil, ix, nil, noticeNow)
	assert.True(t, ended.Ended)
	assert.Empty(t, ended.Groups)
	byHand := aNotice(4, "DETOUR", "Diverted", noticeAt(5, 6, 0), nil, notices.Target{StopID: "ST2"})
	byHand.EndedAt = &past
	assert.True(t, newNoticePrint(byHand, nil, ix, nil, noticeNow).Ended, "ended by an admin")

	gone := []notices.Target{{StopID: "ST9"}, {RouteID: "R7"}}
	p := newNoticePrint(aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, notices.Target{StopID: "ST2"}, gone[0], gone[1]), gone, ix, nil, noticeNow)
	assert.Equal(t, []string{"# Named in the notice", "Stop ST2 [1] chosen"}, printedStops(p))
	assert.Equal(t, "Stop ST9 and route R7 are not in the schedule loaded now, so they have no sheet.", p.Gone)
	p = newNoticePrint(aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, gone[0]), gone[:1], ix, nil, noticeNow)
	assert.Equal(t, "Stop ST9 is not in the schedule loaded now, so it has no sheet.", p.Gone)
	assert.Empty(t, p.Groups)
	moved := notices.Target{RouteID: "R1", StopID: "LP2"}
	p = newNoticePrint(aNotice(4, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, moved), []notices.Target{moved}, ix, nil, noticeNow)
	assert.Empty(t, p.Groups, "a stop still there that the route no longer calls at")

	none := newNoticePrint(aNotice(4, "NO_SERVICE", "Nothing runs", noticeAt(7, 6, 0), nil, notices.Target{}), nil, nil, nil, noticeNow)
	assert.True(t, none.NoSchedule)
	assert.True(t, none.General, "the general sheet needs no schedule")
	assert.Empty(t, none.Groups)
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
		printedStops(newNoticePrint(n, nil, edited("Depot"), nil, noticeNow)))
	assert.Equal(t, []string{"# 1 towards Stop ST3", "Stop ST1 [1]", "Stop ST2 [1]", "Stop ST3 [1]", "# 1 other stops", "Pine St [1]"},
		printedStops(newNoticePrint(n, nil, edited(""), nil, noticeNow)))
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

	p := newNoticePrint(n, nil, capIndex(t, noticePrintMaxStops-4), nil, noticeNow)
	stops := 0
	for _, g := range p.Groups {
		stops += len(g.Stops)
	}
	assert.Equal(t, noticePrintMaxStops, stops, "LP2, ST1 to ST3 and the rest")
	assert.Zero(t, p.Capped)

	p = newNoticePrint(n, nil, capIndex(t, noticePrintMaxStops), nil, noticeNow)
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
	mux, _ := noticesSite(t, st, open...)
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

func TestNoticePrintPage_AnEndedNotice(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	mux := noticePrintSite(t, &fakeNoticeStore{ended: []notices.Notice{
		aNotice(5, "DETOUR", "Diverted", past.Add(-48*time.Hour), &past, notices.Target{StopID: "ST2"}),
	}})
	body := getAdminPage(t, mux, "/admin/notices/5/print")
	assert.Contains(t, body, "This notice has ended, so there is nothing to post.")
	assert.NotContains(t, body, `name="stop"`)
}

func TestNoticePrintPage_WithNoScheduleLoaded(t *testing.T) {
	ui := newTestAdminUI(t)
	open := aNotice(1, "NO_SERVICE", "Nothing runs today", time.Now().Add(-time.Hour), nil, notices.Target{})
	ui.noticeStore = &fakeNoticeStore{kept: []notices.Notice{open}}
	ui.SetNotices(notices.NewBoard([]notices.Notice{open}, func() *rider.Index { return nil }))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/notices/1/print")
	assert.Contains(t, body, "No schedule is loaded, so this page cannot tell which stops the notice reaches. Its sheet for the whole network can still be printed.")
	assert.Contains(t, body, "Whole network")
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
