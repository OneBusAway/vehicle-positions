package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// noticesBrowserSite is the admin site as a browser needs it to draw the
// notice form: its static files, its pages over the fixture schedule, and the
// schedule API the form's map asks for a route's line.
func noticesBrowserSite(t *testing.T, st *fakeNoticeStore, open ...notices.Notice) (*httptest.Server, *notices.Board) {
	t.Helper()
	return noticesBrowserSiteOver(t, ridertest.PlainFixtureIndex(t), st, open...)
}

// noticesBrowserSiteOver is noticesBrowserSite over the schedule ix.
func noticesBrowserSiteOver(t *testing.T, ix *rider.Index, st *fakeNoticeStore, open ...notices.Notice) (*httptest.Server, *notices.Board) {
	t.Helper()
	board := notices.NewBoard(open, func() *rider.Index { return ix })
	st.kept = append(st.kept, open...)
	ui := newTestAdminUI(t)
	ui.noticeStore = st
	ui.SetNotices(board)
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	api.RegisterGTFSRoutes(mux, func(next http.Handler) http.Handler { return next }, api.NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds()))
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)
	return site, board
}

// What the tests ask the notice form in the page.
const noticeFormProbe = `
	window.nf = {
		by: (id) => document.getElementById(id),
		text: (id) => document.getElementById(id).textContent,
		lines: () => { let n = 0; maps[0].eachLayer((l) => { if (l instanceof L.Polyline) n++; }); return n; },
		dot: (lat, lon) => { let found; maps[0].eachLayer((l) => { if (l instanceof L.CircleMarker && l.getLatLng().lat === lat && l.getLatLng().lng === lon) found = l; }); return found; },
		chosen: () => Array.from(document.querySelectorAll(".nt-chosen li .nm")).map((e) => e.textContent),
		picked: () => Array.from(document.getElementById("stops").selectedOptions).map((o) => o.value),
		edit: (id, value, how) => { const e = document.getElementById(id); e.value = value; e.dispatchEvent(new InputEvent("input", { bubbles: true, inputType: how })); },
		type: (id, value) => nf.edit(id, value, "insertText"),
		shows: (places) => places.every((p) => maps[0].getBounds().contains(p)),
	};`

// TestNoticeForm_InABrowser writes a notice the way an admin does: a route
// from its chip, a stop by name and one on the map, with the map, the
// preview and the reach following along, and then publishes it.
func TestNoticeForm_InABrowser(t *testing.T) {
	b := admintest.OpenBrowser(t)
	st := &fakeNoticeStore{}
	site, board := noticesBrowserSite(t, st)
	b.Open(site, "/admin/notices/new", admintest.MapProbe)
	b.Eval(noticeFormProbe, nil)

	b.Until("the picker has taken the list's place", `nf.by("stop-find") && nf.by("stops").hidden && window.maps && maps[0]`)
	assert.Equal(t, "Nothing is covered yet. Choose a route above, or a stop here on the map.", evalString(b, `nf.text("notice-covers")`))
	assert.Equal(t, "Nothing is covered yet.", evalString(b, `nf.text("notice-reach")`))
	b.Until("the map shows the whole network while nothing is chosen", `nf.shows([[47.6, -122.33], [47.609, -122.33], [47.6045, -122.3234]])`)

	// A route, from its chip: its line is drawn and the reach is counted.
	b.Eval(`document.querySelector('input[data-route="R1"]').click()`, nil)
	b.Until("the route's line is on the map", `nf.lines() === 1 && nf.text("notice-covers") === "Covers 1 route."`)
	b.Until("the reach has been counted", `/^1 route, 3 stops and (about \d+ scheduled trips?|no scheduled trip) a day\.$/.test(nf.text("notice-reach"))`)

	// A stop by name. Typing a name that could go on does not add it; Enter does.
	b.Eval(`nf.type("stop-find", "Stop LP1")`, nil)
	assert.Empty(t, evalStrings(b, `nf.chosen()`), "a typed name waits for Enter")
	b.Eval(`nf.by("stop-find").dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }))`, nil)
	b.Until("the stop is listed as chosen", `nf.chosen().join() === "Stop LP1" && nf.by("stop-find").value === ""`)
	assert.Equal(t, []string{`{"stop_id":"LP1"}`}, evalStrings(b, `nf.picked()`), "the form's own list holds what was chosen")
	b.Until("the note counts both", `nf.text("notice-covers") === "Covers 1 route and 1 stop."`)
	b.Until("the reach has both", `/^2 routes, 4 stops and /.test(nf.text("notice-reach"))`)

	// What deleting leaves waits as a typed name does: it may be the start of the name being corrected. A name
	// picked from the ones offered is added at once.
	b.Eval(`nf.type("stop-find", "Stop ST3x")`, nil)
	b.Eval(`nf.edit("stop-find", "Stop ST3", "deleteContentBackward")`, nil)
	assert.Equal(t, []string{"Stop LP1"}, evalStrings(b, `nf.chosen()`), "what deleting leaves waits for Enter")
	assert.Equal(t, "Stop ST3", evalString(b, `nf.by("stop-find").value`))
	b.Eval(`nf.edit("stop-find", "Stop ST3", "insertReplacementText")`, nil)
	b.Until("a picked name is added at once", `nf.chosen().sort().join() === "Stop LP1,Stop ST3" && nf.by("stop-find").value === ""`)
	b.Eval(`document.querySelector('.nt-chosen button[aria-label="Remove Stop ST3"]').click()`, nil)
	b.Until("and taken off again", `nf.chosen().join() === "Stop LP1"`)

	// A stop on the map: a click chooses it, and another lets it go.
	b.Eval(`void nf.dot(47.6045, -122.33).fire("click")`, nil)
	b.Until("the stop clicked on the map is chosen", `nf.chosen().sort().join() === "Stop LP1,Stop ST2" && nf.dot(47.6045, -122.33).getRadius() === 7`)
	b.Eval(`void nf.dot(47.6045, -122.33).fire("click")`, nil)
	b.Until("a second click lets it go", `nf.chosen().join() === "Stop LP1" && nf.dot(47.6045, -122.33).getRadius() === 4`)

	// The preview is the fields as they are typed.
	b.Eval(`document.querySelector('input[name="effect"][value="DETOUR"]').click()`, nil)
	b.Eval(`nf.type("header", "Route 1: diverted off Main Street")`, nil)
	b.Eval(`nf.type("description", "Board at Stop ST3.")`, nil)
	b.Until("the preview has the words", `nf.text("pv-effect") === "Detour" && nf.text("pv-header") === "Route 1: diverted off Main Street" && nf.text("pv-text") === "Board at Stop ST3."`)
	assert.Equal(t, "87 characters left.", evalString(b, `nf.text("header-left")`))
	b.Until("the preview says it has no end yet, as publishing it now would", `/^From \d\d:\d\d today\. No end yet: set Until, or tick Until further notice$/.test(nf.text("pv-period"))`)

	// "No service" for the whole network is said plainly, and asks before it goes out.
	b.Eval(`document.querySelector('input[name="effect"][value="NO_SERVICE"]').click()`, nil)
	b.Eval(`document.querySelector('input[name="covers"][value="network"]').click()`, nil)
	b.Until("the hint is shown", `nf.text("notice-hints") === "This tells riders that nothing runs anywhere on the network."`)
	form := `document.querySelector("[data-notice-form]")`
	assert.Equal(t, "Tell riders that nothing is running?", evalString(b, form+`.dataset.confirm`))
	assert.Equal(t, "The whole network: every route and stop.", evalString(b, `nf.text("notice-covers")`))
	assert.Equal(t, "none", evalString(b, `getComputedStyle(document.querySelector(".nt-targets")).display`), "the routes and stops step aside")
	b.Eval(`document.querySelector('input[name="covers"][value="targets"]').click()`, nil)
	b.Eval(`document.querySelector('input[name="effect"][value="DETOUR"]').click()`, nil)
	b.Until("the hint is gone with what caused it", `nf.text("notice-hints") === "" && !`+form+`.dataset.confirm`)

	// Publish. The list comes back with the new notice marked, and the board has what the form showed.
	b.Eval(`nf.by("open") || document.querySelector('input[name="open"]').click()`, nil)
	b.Until("the preview says until further notice once the box is ticked", `/^From \d\d:\d\d today, until further notice$/.test(nf.text("pv-period"))`)
	b.Eval(form+`.requestSubmit()`, nil)
	b.Until("the list is back, with the new notice marked", `location.pathname === "/admin/notices" && location.search === "?written=101" && document.querySelector('a.nt-row.tone-in[data-notice="101"]')`)
	p, onBoard := board.Snapshot(time.Now()).Posting(101)
	require.True(t, onBoard)
	assert.Equal(t, "DETOUR", p.Notice.Effect)
	assert.Equal(t, "Route 1: diverted off Main Street", p.Notice.Header)
	assert.ElementsMatch(t, []notices.Target{{RouteID: "R1"}, {StopID: "LP1"}}, p.Notice.Targets)
	assert.Nil(t, p.Notice.EndsAt)
}

// TestNoticeForm_OnAPhoneInTheDark: on a phone the map, the preview and the
// reach follow the fields and come before the button, nothing is wider than
// the screen, and the map opens on the whole of what the notice covers.
func TestNoticeForm_OnAPhoneInTheDark(t *testing.T) {
	b := admintest.OpenBrowser(t)
	b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true}, nil)
	b.Call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-color-scheme", "value": "dark"}}}, nil)
	end := time.Now().Add(48 * time.Hour)
	live := aNotice(1, "DETOUR", "Route 1: diverted off Main Street while the bridge is rebuilt", time.Now().Add(-time.Hour), &end,
		notices.Target{RouteID: "R1"}, notices.Target{RouteID: "R2", StopID: "LP2"})
	site, _ := noticesBrowserSite(t, &fakeNoticeStore{}, live)

	b.Open(site, "/admin/notices/1/edit", admintest.MapProbe)
	b.Eval(noticeFormProbe, nil)
	b.Until("the route's line is drawn and the map has gone to it", `window.maps && maps[0] && nf.lines() === 1 && maps[0].getZoom() > 2`)
	b.Until("the map shows the whole route and the stop on the other one", `nf.shows([[47.6, -122.33], [47.609, -122.33], [47.6045, -122.3234]])`)
	assert.Equal(t, []string{"Stop LP2"}, evalStrings(b, `nf.chosen()`))
	assert.Equal(t, "Only route 2", evalString(b, `document.querySelector(".nt-chosen select").selectedOptions[0].textContent`), "a stop for one route says which")

	var layout struct {
		Wide                  bool
		Fields, Side, Buttons struct{ Top, Bottom float64 }
		MapWidth, MapHeight   float64
	}
	b.Eval(`(() => { const box = (sel) => { const r = document.querySelector(sel).getBoundingClientRect(); return { Top: r.top + scrollY, Bottom: r.bottom + scrollY }; };
		const m = document.getElementById("notice-map").getBoundingClientRect();
		return { Wide: document.documentElement.scrollWidth > innerWidth, Fields: box(".nt-cols > .form-card"), Side: box(".nt-side"), Buttons: box(".form-actions"),
			MapWidth: m.width, MapHeight: m.height }; })()`, &layout)
	var fit struct{ SizeX, SizeY, BoxX, BoxY, SpanX, SpanY float64 }
	b.Eval(`(() => { const m = maps[0], el = m.getContainer(), a = m.latLngToContainerPoint([47.6, -122.33]), c = m.latLngToContainerPoint([47.609, -122.3234]);
		return { SizeX: m.getSize().x, SizeY: m.getSize().y, BoxX: el.clientWidth, BoxY: el.clientHeight, SpanX: Math.abs(c.x - a.x), SpanY: Math.abs(c.y - a.y) }; })()`, &fit)
	assert.Equal(t, [2]float64{fit.BoxX, fit.BoxY}, [2]float64{fit.SizeX, fit.SizeY}, "the map knows the size it is drawn at")
	assert.Greater(t, max(fit.SpanX/fit.BoxX, fit.SpanY/fit.BoxY), 0.4, "what is covered fills the map: %+v", fit)
	assert.False(t, layout.Wide, "nothing is wider than the screen")
	assert.Greater(t, layout.Side.Top, layout.Fields.Bottom, "the map and preview follow the fields")
	assert.Greater(t, layout.Buttons.Top, layout.Side.Bottom, "and come before the button")
	assert.Greater(t, layout.MapWidth, 300.0)
	assert.GreaterOrEqual(t, layout.MapHeight, 260.0)

	b.Open(site, "/admin/notices", "")
	var list struct {
		Wide bool
		Rows int
		Bar  float64
	}
	b.Eval(`(() => ({ Wide: document.documentElement.scrollWidth > innerWidth, Rows: document.querySelectorAll("a.nt-row").length,
		Bar: document.querySelector(".nt-bar").getBoundingClientRect().width }))()`, &list)
	assert.False(t, list.Wide, "the list is no wider than the screen")
	assert.Equal(t, 1, list.Rows)
	assert.Greater(t, list.Bar, 0.0, "the notice's bar is drawn on a phone too")
}

// TestNoticeForm_AnEndedNoticeIsOnlyShown: the page of an ended notice draws
// what it covered and takes no change, by the list or by the map.
func TestNoticeForm_AnEndedNoticeIsOnlyShown(t *testing.T) {
	b := admintest.OpenBrowser(t)
	end := time.Now().Add(-time.Hour)
	over := aNotice(4, "STOP_MOVED", "Stop ST1 has moved", time.Now().Add(-48*time.Hour), &end, notices.Target{StopID: "ST1"})
	site, _ := noticesBrowserSite(t, &fakeNoticeStore{ended: []notices.Notice{over}})

	b.Open(site, "/admin/notices/4/edit", admintest.MapProbe)
	b.Eval(noticeFormProbe, nil)
	b.Until("the stop is drawn as chosen", `window.maps && maps[0] && nf.dot(47.6, -122.33) && nf.dot(47.6, -122.33).getRadius() === 7`)
	assert.Equal(t, []string{"Stop ST1, every route"}, evalStrings(b, `nf.chosen()`))
	var has struct{ Find, Remove bool }
	b.Eval(`({ Find: !!nf.by("stop-find"), Remove: !!document.querySelector(".nt-chosen button") })`, &has)
	assert.False(t, has.Find, "there is no box to add a stop")
	assert.False(t, has.Remove, "and nothing to take one off")
	b.Eval(`void nf.dot(47.6045, -122.33).fire("click")`, nil)
	assert.Equal(t, []string{"Stop ST1, every route"}, evalStrings(b, `nf.chosen()`), "a click on the map changes nothing")
	assert.Equal(t, "Covers 1 stop.", evalString(b, `nf.text("notice-covers")`))
}

func evalString(b *admintest.Browser, expression string) string {
	b.T.Helper()
	var s string
	b.Eval(expression, &s)
	return s
}

func evalStrings(b *admintest.Browser, expression string) []string {
	b.T.Helper()
	var s []string
	b.Eval(expression, &s)
	return s
}
