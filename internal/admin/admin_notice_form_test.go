package admin

import (
	"bytes"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// aNoticeForm is a form the rules accept: a detour on route R1 and at stop
// LP1, from now until further notice.
func aNoticeForm() url.Values {
	return url.Values{
		"effect":      {"DETOUR"},
		"cause":       {"CONSTRUCTION"},
		"header":      {"Route 1: diverted off Main Street"},
		"description": {"Board at Stop ST3.\nAllow 10 more minutes."},
		"url":         {"https://example.org/detour"},
		"covers":      {"targets"},
		"target":      {`{"route_id":"R1"}`, `{"stop_id":"LP1"}`},
		"open":        {"1"},
	}
}

// with returns the form with one field set to the values.
func with(form url.Values, field string, values ...string) url.Values {
	form[field] = values
	return form
}

func postNoticeForm(t *testing.T, mux *http.ServeMux, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return postAdminForm(t, mux, path, form.Encode())
}

// flashOf is the message code the response leaves for the next page.
func flashOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == flashCookieName {
			return c.Value
		}
	}
	return ""
}

// targetControl is the value attribute of the control that posts the target.
func targetControl(t notices.Target) string {
	return `value="` + html.EscapeString(noticeTargetValue(t)) + `"`
}

func TestNoticeFormMessage(t *testing.T) {
	cases := []struct {
		field, message, want string
	}{
		{"effect", "effect must be one of the effects a notice can have", "Choose what is happening."},
		{"header", "header is required", "The header is required."},
		{"description", "description must be at most 4000 characters", "The description must be at most 4000 characters."},
		{"url", "url must be an http or https link", "The link must be an http or https link."},
		{"cause", "cause must be one of the causes a notice can give", "The cause must be one of the causes a notice can give."},
		{"ends_at", "ends_at must be after starts_at", "The end must be after the start."},
		{"ends_at", "ends_at has already passed", "The end has already passed."},
		{"starts_at", "starts_at must not be before 1970-01-01", "The start must not be before 1970-01-01."},
		{"starts_at", "starts_at is not a date and time", "The start is not a date and time."},
		{"starts_at", "starts_at does not occur on that date", "The start does not occur on that date."},
		{"ends_at", "ends_at does not occur on that date", "The end does not occur on that date."},
		{"targets", "route R9 is not in the schedule", "Route R9 is not in the schedule."},
		{"targets", "a notice covers the whole network, or at least one route or stop", "A notice covers the whole network, or at least one route or stop."},
	}
	for _, tc := range cases {
		t.Run(tc.message, func(t *testing.T) {
			assert.Equal(t, tc.want, noticeFormMessage(&notices.FieldError{Field: tc.field, Message: tc.message}))
		})
	}
}

func TestNoticeFormData_Draft(t *testing.T) {
	now := noticeAt(7, 14, 20)
	base := noticeFormData{Effect: "DETOUR", Cause: "CONSTRUCTION", Header: "h", Description: "d", URL: "https://example.org"}

	t.Run("times are on the schedule's clock", func(t *testing.T) {
		form := base
		form.StartsAt, form.EndsAt = "2026-12-08T06:30", "2026-12-09T18:00"
		form.Targets = []notices.Target{{RouteID: "R1"}, {RouteID: "R2", StopID: "LP1"}}
		d, err := form.draft(noticeLoc, now)
		require.NoError(t, err)
		assert.True(t, noticeAt(8, 6, 30).Equal(d.StartsAt), d.StartsAt)
		require.NotNil(t, d.EndsAt)
		assert.True(t, noticeAt(9, 18, 0).Equal(*d.EndsAt), d.EndsAt)
		assert.Equal(t, form.Targets, d.Targets)
		assert.Equal(t, "DETOUR", d.Effect)
		assert.Equal(t, "CONSTRUCTION", d.Cause)
		assert.Equal(t, "https://example.org", d.URL)
	})

	t.Run("no start is now, and open has no end whatever the end field holds", func(t *testing.T) {
		form := base
		form.Open, form.EndsAt = true, "2026-12-09T18:00"
		form.Targets = []notices.Target{{StopID: "ST1"}}
		d, err := form.draft(noticeLoc, now)
		require.NoError(t, err)
		assert.Equal(t, now, d.StartsAt)
		assert.Nil(t, d.EndsAt)
	})

	t.Run("the whole network leaves out the routes and stops still ticked under it", func(t *testing.T) {
		form := base
		form.Open, form.Network = true, true
		form.Targets = []notices.Target{{RouteID: "R1"}}
		d, err := form.draft(noticeLoc, now)
		require.NoError(t, err)
		assert.Equal(t, []notices.Target{{}}, d.Targets)
	})

	refusals := []struct {
		name   string
		change func(*noticeFormData)
		field  string
	}{
		{"an end is needed unless the notice is open", func(f *noticeFormData) { f.EndsAt = "" }, "ends_at"},
		{"an end that is not a time", func(f *noticeFormData) { f.EndsAt = "tomorrow" }, "ends_at"},
		{"a start that is not a time", func(f *noticeFormData) { f.StartsAt = "2026-12-08 06:30" }, "starts_at"},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			form := base
			form.StartsAt, form.EndsAt = "2026-12-08T06:30", "2026-12-09T18:00"
			form.Targets = []notices.Target{{RouteID: "R1"}}
			tc.change(&form)
			_, err := form.draft(noticeLoc, now)
			var refused *notices.FieldError
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, tc.field, refused.Field)
		})
	}

	t.Run("spring-forward DST gap rejects nonexistent times and keeps adjacent valid hours", func(t *testing.T) {
		la, err := time.LoadLocation("America/Los_Angeles")
		require.NoError(t, err)
		march1 := time.Date(2026, 3, 1, 12, 0, 0, 0, la)

		gapStart := base
		gapStart.Network, gapStart.Open, gapStart.StartsAt = true, true, "2026-03-08T02:30"
		_, err = gapStart.draft(la, march1)
		var refused *notices.FieldError
		require.ErrorAs(t, err, &refused)
		assert.Equal(t, "starts_at", refused.Field)

		gapEnd := base
		gapEnd.Network, gapEnd.StartsAt, gapEnd.EndsAt = true, "2026-03-08T01:30", "2026-03-08T02:30"
		_, err = gapEnd.draft(la, march1)
		require.ErrorAs(t, err, &refused)
		assert.Equal(t, "ends_at", refused.Field)

		valid := base
		valid.Network, valid.StartsAt, valid.EndsAt = true, "2026-03-08T01:30", "2026-03-08T03:30"
		d, err := valid.draft(la, march1)
		require.NoError(t, err)
		assert.True(t, time.Date(2026, 3, 8, 1, 30, 0, 0, la).Equal(d.StartsAt), d.StartsAt)
		require.NotNil(t, d.EndsAt)
		assert.True(t, time.Date(2026, 3, 8, 3, 30, 0, 0, la).Equal(*d.EndsAt), d.EndsAt)
	})
}

// TestNoticeFormTargets: a stop one route calls at is one choice, and a stop
// two routes call at is also offered for each route alone. A chosen target
// the schedule lacks is listed apart.
func TestNoticeFormTargets(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name == "stop_times.txt" {
			return append(bytes.TrimRight(body, "\n"), []byte("\nT3,25:25:00,25:25:00,ST1,5,\n")...)
		}
		return body
	})
	chosen := []notices.Target{{RouteID: "R2"}, {RouteID: "R2", StopID: "ST1"}, {StopID: "GONE"}, {RouteID: "R9", StopID: "ST2"}, {RouteID: "R1", StopID: "ST3"}}
	routes, stops, gone := noticeFormTargets(ix, chosen)

	require.Len(t, routes, 2)
	assert.Equal(t, []string{`{"route_id":"R2"}`, `{"route_id":"R1"}`}, []string{routes[0].Value, routes[1].Value}, "in the schedule's order")
	assert.True(t, routes[0].Chosen)
	assert.False(t, routes[1].Chosen)
	assert.Equal(t, "Loop", routes[0].Label)
	assert.Equal(t, "2", routes[0].Badge.Name)

	byName := make(map[string]noticeFormStop, len(stops))
	for _, s := range stops {
		byName[s.Name] = s
	}
	require.Len(t, byName, 6)
	require.Len(t, byName["Stop LP1"].Choices, 1)
	assert.Equal(t, noticeFormTarget{
		Value: `{"stop_id":"LP1"}`, Label: "Stop LP1, every route", StopID: "LP1", Name: "Stop LP1", Lat: 47.6, Lon: -122.33,
	}, byName["Stop LP1"].Choices[0])
	assert.Equal(t, "R2", routes[0].RouteID)
	assert.Equal(t, "T3", routes[0].TripID, "the trip whose shape draws the route's line")
	assert.Equal(t, "T1", routes[1].TripID, "the longest, and the first of two as long")

	shared := byName["Stop ST1"].Choices
	require.Len(t, shared, 3)
	assert.Equal(t, `{"stop_id":"ST1"}`, shared[0].Value)
	assert.False(t, shared[0].Chosen)
	labels := map[string]bool{}
	for _, c := range shared[1:] {
		labels[c.Label] = c.Chosen
	}
	assert.Equal(t, map[string]bool{"Stop ST1, only route 1": false, "Stop ST1, only route 2": true}, labels)

	only := byName["Stop ST3"].Choices
	require.Len(t, only, 2, "a chosen route at a stop only it calls at is still a choice, so the form shows it")
	assert.Equal(t, `{"stop_id":"ST3"}`, only[0].Value)
	assert.Equal(t, `{"route_id":"R1","stop_id":"ST3"}`, only[1].Value)
	assert.Equal(t, [2]string{"R1", "ST3"}, [2]string{only[1].RouteID, only[1].StopID})
	assert.Equal(t, "Stop ST3", only[1].Name)
	assert.InDelta(t, 47.609, only[1].Lat, 1e-9)
	assert.True(t, only[1].Chosen)
	require.Len(t, byName["Stop ST2"].Choices, 1, "a route that does not call there adds no choice")

	require.Len(t, gone, 2)
	assert.Equal(t, noticeFormTarget{Value: `{"stop_id":"GONE"}`, Label: "Stop GONE", Chosen: true}, gone[0])
	assert.Equal(t, `{"route_id":"R9","stop_id":"ST2"}`, gone[1].Value)
	assert.True(t, gone[1].Chosen)

	routes, stops, gone = noticeFormTargets(nil, []notices.Target{{RouteID: "R1"}})
	assert.Empty(t, routes)
	assert.Empty(t, stops)
	require.Len(t, gone, 1, "with no schedule a chosen target is still shown")
	assert.NotNil(t, routes)
	assert.NotNil(t, stops)
}

// TestNoticeLineBetter: a route's line is its longest shape, and a shape
// the schedule gives before one drawn through the stops however long.
func TestNoticeLineBetter(t *testing.T) {
	trip := func(length float64, fromStops bool) *rider.TripInfo {
		return &rider.TripInfo{Shape: &rider.ShapeGeom{Length: length}, ShapeFromStops: fromStops}
	}
	assert.True(t, noticeLineBetter(trip(900, false), trip(800, false)), "the longer")
	assert.False(t, noticeLineBetter(trip(800, false), trip(900, false)))
	assert.False(t, noticeLineBetter(trip(800, false), trip(800, false)), "the first of two as long is kept")
	assert.True(t, noticeLineBetter(trip(100, false), trip(900, true)), "a real shape before one through the stops")
	assert.False(t, noticeLineBetter(trip(900, true), trip(100, false)))
}

func TestNoticeNewPage(t *testing.T) {
	mux, _ := noticesSite(t, &fakeNoticeStore{})
	body := getAdminPage(t, mux, "/admin/notices/new")

	assert.Contains(t, body, "<title>New notice · Vehicle Tracker</title>")
	assert.Contains(t, body, `<form class="nt-cols" data-notice-form method="post" action="/admin/notices">`)
	assert.Contains(t, body, "Publish notice")
	for _, effect := range notices.Effects {
		assert.Contains(t, body, `<input type="radio" name="effect" value="`+effect.Value+`" required>`+effect.Label)
	}
	assert.NotContains(t, body, `name="effect" value="DETOUR" checked`, "no effect is chosen for the admin")
	assert.Contains(t, body, `<option value="UNKNOWN_CAUSE" selected>`, "the cause starts as not given")
	assert.Contains(t, body, `name="covers" value="targets" checked`)
	assert.Contains(t, body, `<input type="checkbox" name="target" `+targetControl(notices.Target{RouteID: "R1"})+` data-route="R1" data-trip="T1" data-color="#0077C0">`)
	assert.Contains(t, body, `<option `+targetControl(notices.Target{StopID: "LP1"})+` data-stop="LP1" data-route="" data-name="Stop LP1" data-lat="47.6" data-lon="-122.33">Stop LP1, every route</option>`)
	assert.NotContains(t, body, "<optgroup", "no stop of the fixture has two routes")
	assert.Contains(t, body, `maxlength="`+strconv.Itoa(notices.MaxHeaderLength)+`"`)
	assert.Contains(t, body, `maxlength="`+strconv.Itoa(notices.MaxDescriptionLength)+`"`)
	assert.Contains(t, body, "Times are America/Los_Angeles time.")
	assert.NotContains(t, body, "End now")
	assert.NotContains(t, body, "History")
	assert.Equal(t, admintest.RailOpen, admintest.RailLink(body, "/admin/notices"), "the menu stays on Rider notices")
}

// TestNoticeForm_ItsMapAndScript: the form names the map's scripts and its
// own after the shell's, each deferred, and has a map to draw on. They are
// the form's extras: the fields above are whole without them.
func TestNoticeForm_ItsMapAndScript(t *testing.T) {
	mux, _ := noticesSite(t, &fakeNoticeStore{})
	body := getAdminPage(t, mux, "/admin/notices/new")
	assert.Equal(t, []string{"js/app.js", "vendor/leaflet/leaflet.js", "js/maps.js", "js/notices.js"}, deferredScripts(body))
	assert.Contains(t, body, "vendor/leaflet/leaflet.css")
	assert.Contains(t, body, `<aside class="nt-side js-only"`)
	assert.Contains(t, body, `<div id="notice-map" class="map" data-gtfs-url="/api/v1/gtfs"></div>`)
	assert.Contains(t, body, `<select class="select nt-stops" id="stops" name="target" multiple`, "the list the script reads is the form's own")
}

func TestNoticeNewPage_WithNoScheduleLoaded(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.noticeStore = &fakeNoticeStore{}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	body := getAdminPage(t, mux, "/admin/notices/new")
	assert.Contains(t, body, "No schedule is loaded, so there is no route or stop for a notice to cover.")
	assert.NotContains(t, body, `name="target"`)
	assert.Contains(t, body, "Times are UTC time.")
	assert.Equal(t, []string{"js/app.js"}, deferredScripts(body), "with nothing to draw there is no map")
	assert.NotContains(t, body, `id="notice-map"`)
}

// TestNoticeNewPage_UseAgain: ?from= fills the form from a notice, ended or
// not, and leaves its times out, so a new notice is never published with an
// old one's dates.
func TestNoticeNewPage_UseAgain(t *testing.T) {
	end := noticeAt(2, 18, 0)
	ended := aNotice(7, "STOP_MOVED", "Stop ST1 has moved", noticeAt(1, 6, 0), &end, notices.Target{StopID: "ST1"}, notices.Target{RouteID: "R2"})
	ended.Cause, ended.URL = "CONSTRUCTION", "https://example.org/st1"
	mux, _ := noticesSite(t, &fakeNoticeStore{ended: []notices.Notice{ended}})

	body := getAdminPage(t, mux, "/admin/notices/new?from=7")
	assert.Contains(t, body, `action="/admin/notices"`, "it posts a new notice")
	assert.NotContains(t, body, `action="/admin/notices/7"`)
	assert.Contains(t, body, `name="effect" value="STOP_MOVED" checked required>`)
	assert.Contains(t, body, `id="header" name="header" type="text" value="Stop ST1 has moved"`)
	assert.Contains(t, body, ">What to do instead.</textarea>")
	assert.Contains(t, body, `<option value="CONSTRUCTION" selected>`)
	assert.Contains(t, body, `value="https://example.org/st1"`)
	assert.Regexp(t, `<option `+regexp.QuoteMeta(targetControl(notices.Target{StopID: "ST1"}))+` [^>]* selected>`, body)
	assert.Regexp(t, `name="target" `+regexp.QuoteMeta(targetControl(notices.Target{RouteID: "R2"}))+` [^>]* checked>`, body)
	assert.Contains(t, body, `id="starts_at" name="starts_at" type="datetime-local" value=""`)
	assert.Contains(t, body, `id="ends_at" name="ends_at" type="datetime-local" value=""`)
	assert.NotContains(t, body, `name="open" value="1" checked`)
	assert.Contains(t, body, "<title>New notice · Vehicle Tracker</title>")

	for _, path := range []string{"/admin/notices/new?from=8", "/admin/notices/new?from=abc", "/admin/notices/new?from=0"} {
		assert.Equal(t, http.StatusNotFound, requestAdminPage(t, mux, path).Code, path)
	}
}

func TestNoticeCreate(t *testing.T) {
	st := &fakeNoticeStore{}
	mux, board := noticesSite(t, st)
	logs := captureLogs(t)
	before := time.Now()

	w := postNoticeForm(t, mux, "/admin/notices", aNoticeForm())

	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Equal(t, "/admin/notices?written=101", w.Header().Get("Location"), "back to the list, which marks the new notice")
	assert.Equal(t, "notice_published", flashOf(t, w))
	require.Len(t, st.created, 1)
	d := st.created[0]
	assert.Equal(t, "DETOUR", d.Effect)
	assert.Equal(t, "CONSTRUCTION", d.Cause)
	assert.Equal(t, "Route 1: diverted off Main Street", d.Header)
	assert.Equal(t, "Board at Stop ST3.\nAllow 10 more minutes.", d.Description)
	assert.Equal(t, "https://example.org/detour", d.URL)
	assert.Equal(t, []notices.Target{{RouteID: "R1"}, {StopID: "LP1"}}, d.Targets)
	assert.Nil(t, d.EndsAt)
	assert.WithinDuration(t, before, d.StartsAt, 5*time.Second, "no start is now")

	p, onBoard := board.Snapshot(time.Now()).Posting(101)
	require.True(t, onBoard, "the feed has it from its next fetch")
	assert.True(t, p.InFeed())
	assert.Contains(t, logs.String(), `msg="rider notice published" notice_id=101 effect=DETOUR targets=2 admin_sub=9`)
}

func TestNoticeCreate_TimesAndTheWholeNetwork(t *testing.T) {
	st := &fakeNoticeStore{}
	mux, _ := noticesSite(t, st)
	form := aNoticeForm()
	form.Del("open")
	form.Set("covers", "network")
	form.Set("starts_at", "2099-01-02T08:30")
	form.Set("ends_at", "2099-01-03T09:00")

	w := postNoticeForm(t, mux, "/admin/notices", form)

	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	require.Len(t, st.created, 1)
	d := st.created[0]
	assert.True(t, time.Date(2099, 1, 2, 8, 30, 0, 0, noticeLoc).Equal(d.StartsAt), "the times are on the schedule's clock: %s", d.StartsAt)
	require.NotNil(t, d.EndsAt)
	assert.True(t, time.Date(2099, 1, 3, 9, 0, 0, 0, noticeLoc).Equal(*d.EndsAt), d.EndsAt)
	assert.Equal(t, []notices.Target{{}}, d.Targets, "the routes and stops still ticked under the whole network are left out")
}

// TestNoticeCreate_Refused: a form the rules refuse is shown again as it was
// sent, with a 422 and the reason beside its field, and nothing is stored.
func TestNoticeCreate_Refused(t *testing.T) {
	cases := []struct {
		name    string
		form    url.Values
		message string
		marked  string
	}{
		{"no effect", with(aNoticeForm(), "effect"), "Choose what is happening.", `aria-describedby="effect-err"`},
		{"an effect that is not one", with(aNoticeForm(), "effect", "PARTY"), "Choose what is happening.", `id="effect-err"`},
		{"nothing covered", with(aNoticeForm(), "target"), "A notice covers the whole network, or at least one route or stop.", `id="targets-err"`},
		{"a route the schedule lacks", with(aNoticeForm(), "target", `{"route_id":"R9"}`), "Route R9 is not in the schedule.", `id="targets-err"`},
		{"a target that is not one", with(aNoticeForm(), "target", `{"route":"R1"}`), "One of the routes or stops could not be read. Choose them again.", `id="targets-err"`},
		{"a target that names nothing", with(aNoticeForm(), "target", `{}`), "Each target names a route, a stop or both.", `id="targets-err"`},
		{"no header", with(aNoticeForm(), "header", " "), "The header is required.", `id="header" name="header" type="text" value=" " maxlength="` + strconv.Itoa(notices.MaxHeaderLength) + `" required aria-invalid="true"`},
		{"a header of two lines", with(aNoticeForm(), "header", "one\ntwo"), "The header must be one line.", `id="header-err"`},
		{"no description", with(aNoticeForm(), "description", ""), "The description is required.", `id="description-err"`},
		{"markup in the description", with(aNoticeForm(), "description", "<b>Closed</b>"), "The description must be plain text: apps show a tag as it is written.", `id="description-err"`},
		{"a link that is not to a web page", with(aNoticeForm(), "url", "ftp://example.org/detour"), "The link must be an http or https link.", `id="url-err"`},
		{"a cause that is not one", with(aNoticeForm(), "cause", "BOREDOM"), "The cause must be one of the causes a notice can give.", `id="cause-err"`},
		{"neither an end nor open", with(aNoticeForm(), "open"), "The end is required, unless the notice runs until further notice.", `id="ends-err"`},
		{"an end before the start", with(with(with(aNoticeForm(), "open"), "starts_at", "2099-01-03T09:00"), "ends_at", "2099-01-02T09:00"), "The end must be after the start.", `id="ends_at" name="ends_at" type="datetime-local" value="2099-01-02T09:00" aria-invalid="true"`},
		{"an end that has passed", with(with(with(aNoticeForm(), "open"), "starts_at", "2001-01-01T09:00"), "ends_at", "2001-01-02T09:00"), "The end has already passed.", `id="ends-err"`},
		{"a start that is not a time", with(aNoticeForm(), "starts_at", "soon"), "The start is not a date and time.", `id="starts-err"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeNoticeStore{}
			mux, board := noticesSite(t, st)

			w := postNoticeForm(t, mux, "/admin/notices", tc.form)

			require.Equal(t, http.StatusUnprocessableEntity, w.Code)
			body := w.Body.String()
			assert.Contains(t, body, html.EscapeString(tc.message))
			assert.Contains(t, body, tc.marked)
			assert.Contains(t, body, "The notice was not published.")
			assert.Contains(t, body, `action="/admin/notices"`)
			if tc.form.Get("description") != "" {
				assert.Contains(t, body, html.EscapeString(tc.form.Get("description"))+"</textarea>", "what was typed is kept")
			}
			if tc.form.Get("effect") == "DETOUR" {
				assert.Contains(t, body, `name="effect" value="DETOUR" checked`)
			}
			assert.Empty(t, st.created)
			assert.Empty(t, board.Snapshot(time.Now()).Postings)
			assert.Empty(t, flashOf(t, w))
		})
	}
}

func TestNoticeCreate_AStoreErrorIsA500(t *testing.T) {
	st := &fakeNoticeStore{writeErr: errors.New("connection refused")}
	mux, board := noticesSite(t, st)
	logs := captureLogs(t)

	w := postNoticeForm(t, mux, "/admin/notices", aNoticeForm())

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "connection refused")
	assert.Contains(t, logs.String(), "notice save: write notice")
	assert.Empty(t, board.Snapshot(time.Now()).Postings)
}

func TestNoticeEditPage(t *testing.T) {
	end := time.Now().Add(48 * time.Hour)
	live := aNotice(1, "DETOUR", "Route 1: diverted", time.Now().Add(-time.Hour), &end, notices.Target{RouteID: "R1"}, notices.Target{StopID: "LP1"})
	open := aNotice(2, "NO_SERVICE", "Everything is off", time.Now().Add(time.Hour), nil, notices.Target{})
	lost := aNotice(3, "STOP_MOVED", "A stop that is gone", time.Now().Add(-time.Hour), nil, notices.Target{StopID: "GONE"})
	past := time.Now().Add(-time.Hour)
	over := aNotice(4, "DETOUR", "Over and done", time.Now().Add(-48*time.Hour), &past, notices.Target{RouteID: "R1"})
	mux, _ := noticesSite(t, &fakeNoticeStore{ended: []notices.Notice{over}}, live, open, lost)

	t.Run("a live notice is a form to change it", func(t *testing.T) {
		body := getAdminPage(t, mux, "/admin/notices/1/edit")
		assert.Contains(t, body, "<title>Edit notice · Vehicle Tracker</title>")
		assert.Contains(t, body, `<h2 class="h1">Route 1: diverted</h2>`)
		assert.Contains(t, body, `<form class="nt-cols" data-notice-form method="post" action="/admin/notices/1">`)
		assert.Contains(t, body, "Save changes")
		assert.Contains(t, body, "In the feed now.")
		assert.Contains(t, body, `name="effect" value="DETOUR" checked required>`)
		assert.Regexp(t, `name="target" `+regexp.QuoteMeta(targetControl(notices.Target{RouteID: "R1"}))+` [^>]* checked>`, body)
		assert.Regexp(t, `<option `+regexp.QuoteMeta(targetControl(notices.Target{StopID: "LP1"}))+` [^>]* selected>`, body)
		assert.Contains(t, body, `name="starts_at" type="datetime-local" value="`+live.StartsAt.In(noticeLoc).Format(noticeFormTime)+`"`)
		assert.Contains(t, body, `name="ends_at" type="datetime-local" value="`+end.In(noticeLoc).Format(noticeFormTime)+`"`)
		assert.NotContains(t, body, `name="open" value="1" checked`)
		assert.Contains(t, body, `<form method="post" action="/admin/notices/1/end" data-confirm="End this notice now?"`)
		assert.Contains(t, body, `href="/admin/notices/new?from=1"`)
		assert.Contains(t, body, `href="/admin/audit?type=notice&amp;id=1"`)
	})

	t.Run("an open notice over the whole network", func(t *testing.T) {
		body := getAdminPage(t, mux, "/admin/notices/2/edit")
		assert.Contains(t, body, `name="covers" value="network" checked`)
		assert.Contains(t, body, `name="open" value="1" checked`)
		assert.Contains(t, body, `name="ends_at" type="datetime-local" value=""`)
		assert.NotRegexp(t, `name="target" `+regexp.QuoteMeta(targetControl(notices.Target{RouteID: "R1"}))+` [^>]* checked`, body)
	})

	t.Run("a target the schedule lost is shown, and why the feed leaves the notice out", func(t *testing.T) {
		body := getAdminPage(t, mux, "/admin/notices/3/edit")
		assert.Contains(t, body, "Not in the feed now.")
		assert.Contains(t, body, "Stop GONE is not in the schedule loaded now, so apps could not place this notice.")
		assert.Contains(t, body, `name="target" `+targetControl(notices.Target{StopID: "GONE"})+` checked> Stop GONE`)
	})

	t.Run("an ended notice is shown as it was", func(t *testing.T) {
		body := getAdminPage(t, mux, "/admin/notices/4/edit")
		assert.Contains(t, body, "This notice has ended and is kept as it was.")
		assert.Contains(t, body, "<title>Rider notice · Vehicle Tracker</title>", "an ended notice is not being edited")
		assert.NotContains(t, body, `method="post"`+` action="/admin/notices/4"`)
		assert.NotContains(t, body, "Save changes")
		assert.NotContains(t, body, "End now")
		assert.Contains(t, body, `id="header" name="header" type="text" value="Over and done" maxlength="`+strconv.Itoa(notices.MaxHeaderLength)+`" readonly`)
		assert.Contains(t, body, `name="effect" value="DETOUR" checked disabled>`)
		assert.Contains(t, body, `href="/admin/notices/new?from=4"`)
	})

	t.Run("a notice ran to its end has no word of an admin", func(t *testing.T) {
		assert.NotContains(t, getAdminPage(t, mux, "/admin/notices/4/edit"), "Ended by an admin")
	})

	t.Run("a viewer sees it read-only", func(t *testing.T) {
		w := admintest.ServeAs(t, mux, "viewer", http.MethodGet, "/admin/notices/1/edit")
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		assert.NotContains(t, body, `action="/admin/notices/1`)
		assert.NotContains(t, body, "Save changes")
		assert.NotContains(t, body, "Use again")
		assert.Contains(t, body, "You are signed in as a viewer, so you can look but not change anything.")
		assert.Contains(t, body, "<title>Rider notice · Vehicle Tracker</title>", "a viewer is not told it is editing")
		assert.Contains(t, body, `value="Route 1: diverted" maxlength="`+strconv.Itoa(notices.MaxHeaderLength)+`" readonly`)
		assert.Contains(t, body, "History")
	})

	for _, path := range []string{"/admin/notices/9/edit", "/admin/notices/abc/edit", "/admin/notices/0/edit"} {
		assert.Equal(t, http.StatusNotFound, requestAdminPage(t, mux, path).Code, path)
	}
}

// TestNoticeEditPage_EndedByHand: a notice an admin ended shows when it
// ended, not the end it was given. One with no end would read as still open,
// with "Until further notice" ticked and in the preview, and one with a later
// end as having run to it.
func TestNoticeEditPage_EndedByHand(t *testing.T) {
	started := time.Now().Add(-48 * time.Hour)
	stopped := time.Now().Add(-24 * time.Hour)
	later := time.Now().Add(72 * time.Hour)
	open := aNotice(5, "DETOUR", "Open, then ended", started, nil, notices.Target{RouteID: "R1"})
	open.EndedAt = &stopped
	planned := aNotice(6, "DETOUR", "Ended before its end", started, &later, notices.Target{RouteID: "R1"})
	planned.EndedAt = &stopped
	coming := time.Now().Add(96 * time.Hour)
	never := aNotice(7, "DETOUR", "Called off", coming, nil, notices.Target{RouteID: "R1"})
	never.EndedAt = &stopped
	mux, _ := noticesSite(t, &fakeNoticeStore{ended: []notices.Notice{open, planned, never}})
	at := noticeMoment(stopped, noticeLoc, time.Now())
	until := `name="ends_at" type="datetime-local" value="` + stopped.In(noticeLoc).Format(noticeFormTime) + `" readonly`

	for _, id := range []string{"5", "6"} {
		body := getAdminPage(t, mux, "/admin/notices/"+id+"/edit")
		assert.Contains(t, body, "Ended by an admin, "+at+". Until is when it ended, and the rest is kept as it was. Use again starts a new one from it.", id)
		assert.Contains(t, body, until, id)
		assert.NotContains(t, body, `name="open" value="1" checked`, id)
		assert.Contains(t, body, `<div class="when" id="pv-period">Ended by an admin, `+at+`</div>`, id)
		assert.NotContains(t, body, "ntil further notice</div>", id)
		assert.NotContains(t, body, "This notice has ended and is kept as it was.", id)
	}

	body := getAdminPage(t, mux, "/admin/notices/7/edit")
	assert.Contains(t, body, "Ended before it started, "+at+".")
	assert.Contains(t, body, `<div class="when" id="pv-period">Ended before it started, `+at+`</div>`)

	// Used again, it starts with no times, as any notice does.
	body = getAdminPage(t, mux, "/admin/notices/new?from=5")
	assert.Contains(t, body, `name="ends_at" type="datetime-local" value=""`)
	assert.NotContains(t, body, "Ended by an admin")
}

func TestNoticeEditPage_AStoreErrorIsA500(t *testing.T) {
	mux, _ := noticesSite(t, &fakeNoticeStore{err: errors.New("connection refused")})
	logs := captureLogs(t)
	w := requestAdminPage(t, mux, "/admin/notices/1/edit")
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "connection refused")
	assert.Contains(t, logs.String(), "notice edit: get notice")
}

func TestNoticeUpdate(t *testing.T) {
	live := aNotice(1, "DETOUR", "Route 1: diverted", time.Now().Add(-time.Hour), nil, notices.Target{RouteID: "R1"})

	t.Run("a change is stored and on the board", func(t *testing.T) {
		st := &fakeNoticeStore{}
		mux, board := noticesSite(t, st, live)
		logs := captureLogs(t)

		w := postNoticeForm(t, mux, "/admin/notices/1", with(aNoticeForm(), "header", "Route 1: back on Main Street from Friday"))

		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		assert.Equal(t, "/admin/notices?written=1", w.Header().Get("Location"))
		assert.Equal(t, "notice_changed", flashOf(t, w))
		assert.Empty(t, st.created)
		require.Contains(t, st.updated, int64(1))
		assert.Equal(t, "Route 1: back on Main Street from Friday", st.updated[1].Header)
		p, onBoard := board.Snapshot(time.Now()).Posting(1)
		require.True(t, onBoard)
		assert.Equal(t, "Route 1: back on Main Street from Friday", p.Notice.Header)
		assert.Contains(t, logs.String(), `msg="rider notice changed" notice_id=1 admin_sub=9`)
	})

	// The inputs hold a time to the minute. A notice starts on the second it
	// was published, so a change that leaves the times alone keeps them to
	// the second, and one that sets a time takes the minute written.
	t.Run("times the form did not change are kept to the second", func(t *testing.T) {
		start := time.Date(2026, 12, 7, 9, 15, 42, 0, noticeLoc)
		end := time.Date(2099, 1, 2, 18, 30, 7, 0, noticeLoc)
		timed := aNotice(1, "DETOUR", "Route 1: diverted", start, &end, notices.Target{RouteID: "R1"})
		form := func() url.Values {
			f := with(aNoticeForm(), "starts_at", start.Format(noticeFormTime))
			delete(f, "open")
			return with(f, "ends_at", end.Format(noticeFormTime))
		}

		st := &fakeNoticeStore{}
		mux, _ := noticesSite(t, st, timed)
		w := postNoticeForm(t, mux, "/admin/notices/1", with(form(), "header", "Route 1: still diverted"))
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		require.Contains(t, st.updated, int64(1))
		assert.True(t, start.Equal(st.updated[1].StartsAt), "the start keeps its seconds: %s", st.updated[1].StartsAt)
		require.NotNil(t, st.updated[1].EndsAt)
		assert.True(t, end.Equal(*st.updated[1].EndsAt), "the end keeps its seconds: %s", st.updated[1].EndsAt)

		st = &fakeNoticeStore{}
		mux, _ = noticesSite(t, st, timed)
		w = postNoticeForm(t, mux, "/admin/notices/1", with(with(form(), "starts_at", "2026-12-07T09:16"), "ends_at", "2099-01-02T18:31"))
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		assert.True(t, time.Date(2026, 12, 7, 9, 16, 0, 0, noticeLoc).Equal(st.updated[1].StartsAt), "a start that was set is the minute written: %s", st.updated[1].StartsAt)
		assert.True(t, time.Date(2099, 1, 2, 18, 31, 0, 0, noticeLoc).Equal(*st.updated[1].EndsAt), "and so is an end: %s", st.updated[1].EndsAt)

		// An end taken off for "until further notice" is not put back.
		st = &fakeNoticeStore{}
		mux, _ = noticesSite(t, st, timed)
		w = postNoticeForm(t, mux, "/admin/notices/1", with(form(), "open", "1"))
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		assert.Nil(t, st.updated[1].EndsAt)
		assert.True(t, start.Equal(st.updated[1].StartsAt))
	})

	t.Run("a refused change is the form again, still this notice's", func(t *testing.T) {
		st := &fakeNoticeStore{}
		mux, board := noticesSite(t, st, live)

		w := postNoticeForm(t, mux, "/admin/notices/1", with(aNoticeForm(), "header", ""))

		require.Equal(t, http.StatusUnprocessableEntity, w.Code)
		body := w.Body.String()
		assert.Contains(t, body, `action="/admin/notices/1">`)
		assert.Contains(t, body, "The notice was not saved.")
		assert.Contains(t, body, "The header is required.")
		assert.Contains(t, body, "Save changes")
		assert.Empty(t, st.updated)
		p, _ := board.Snapshot(time.Now()).Posting(1)
		assert.Equal(t, "Route 1: diverted", p.Notice.Header)
	})

	failures := []struct {
		name   string
		err    error
		status int
		flash  string
	}{
		{"a notice that has ended is not changed", store.ErrNoticeEnded, http.StatusSeeOther, "notice_already_ended"},
		{"no such notice", store.ErrNoticeNotFound, http.StatusNotFound, ""},
		{"a store error", errors.New("connection refused"), http.StatusInternalServerError, ""},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeNoticeStore{writeErr: tc.err}
			mux, board := noticesSite(t, st, live)
			captureLogs(t)

			w := postNoticeForm(t, mux, "/admin/notices/1", with(aNoticeForm(), "header", "Changed"))

			assert.Equal(t, tc.status, w.Code)
			assert.Equal(t, tc.flash, flashOf(t, w))
			if tc.status == http.StatusSeeOther {
				assert.Equal(t, "/admin/notices", w.Header().Get("Location"))
			}
			assert.NotContains(t, w.Body.String(), "connection refused")
			p, _ := board.Snapshot(time.Now()).Posting(1)
			assert.Equal(t, "Route 1: diverted", p.Notice.Header, "the board keeps the notice as it was")
		})
	}

	mux, _ := noticesSite(t, &fakeNoticeStore{}, live)
	for _, path := range []string{"/admin/notices/abc", "/admin/notices/0", "/admin/notices/-1"} {
		assert.Equal(t, http.StatusNotFound, postNoticeForm(t, mux, path, aNoticeForm()).Code, path)
	}
}

func TestNoticeEnd(t *testing.T) {
	live := aNotice(1, "DETOUR", "Route 1: diverted", time.Now().Add(-time.Hour), nil, notices.Target{RouteID: "R1"})

	t.Run("it leaves the board", func(t *testing.T) {
		st := &fakeNoticeStore{}
		mux, board := noticesSite(t, st, live)
		logs := captureLogs(t)
		require.Len(t, board.Snapshot(time.Now()).Postings, 1)

		w := postNoticeForm(t, mux, "/admin/notices/1/end", url.Values{})

		require.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/notices?written=1#ended", w.Header().Get("Location"), "back to the list, at the ended notices")
		assert.Equal(t, "notice_ended", flashOf(t, w))
		assert.Equal(t, []int64{1}, st.endedIDs)
		assert.Empty(t, board.Snapshot(time.Now()).Postings)
		assert.Contains(t, logs.String(), `msg="rider notice ended" notice_id=1 admin_sub=9`)
	})

	failures := []struct {
		name   string
		err    error
		status int
		flash  string
	}{
		{"one that had already ended", store.ErrNoticeEnded, http.StatusSeeOther, "notice_already_ended"},
		{"no such notice", store.ErrNoticeNotFound, http.StatusNotFound, ""},
		{"a store error", errors.New("connection refused"), http.StatusInternalServerError, ""},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			mux, board := noticesSite(t, &fakeNoticeStore{writeErr: tc.err}, live)
			captureLogs(t)

			w := postNoticeForm(t, mux, "/admin/notices/1/end", url.Values{})

			assert.Equal(t, tc.status, w.Code)
			assert.Equal(t, tc.flash, flashOf(t, w))
			assert.NotContains(t, w.Body.String(), "connection refused")
			assert.Len(t, board.Snapshot(time.Now()).Postings, 1, "the board keeps the notice")
		})
	}

	mux, _ := noticesSite(t, &fakeNoticeStore{}, live)
	assert.Equal(t, http.StatusNotFound, postNoticeForm(t, mux, "/admin/notices/abc/end", url.Values{}).Code)
}

// TestNoticeWrites_AViewerIsRefused: the guard refuses every post of the
// form to a viewer, and nothing is written.
func TestNoticeWrites_AViewerIsRefused(t *testing.T) {
	live := aNotice(1, "DETOUR", "Route 1: diverted", time.Now().Add(-time.Hour), nil, notices.Target{RouteID: "R1"})
	st := &fakeNoticeStore{}
	mux, board := noticesSite(t, st, live)
	captureLogs(t)

	for _, path := range []string{"/admin/notices", "/admin/notices/1", "/admin/notices/1/end"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(aNoticeForm().Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(admintest.CookieFor(t, "viewer"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusForbidden, w.Code, path)
	}
	assert.Empty(t, st.created)
	assert.Empty(t, st.updated)
	assert.Empty(t, st.endedIDs)
	assert.Len(t, board.Snapshot(time.Now()).Postings, 1)
}

// TestNoticesPage_LinksToTheForm: a row opens its notice, an ended one can be
// used again, and a viewer is offered neither a new notice nor that.
func TestNoticesPage_LinksToTheForm(t *testing.T) {
	end := time.Now().Add(-time.Hour)
	over := aNotice(4, "DETOUR", "Over and done", time.Now().Add(-48*time.Hour), &end, notices.Target{RouteID: "R1"})
	live := aNotice(1, "DETOUR", "Route 1: diverted", time.Now().Add(-time.Hour), nil, notices.Target{RouteID: "R1"})
	mux, _ := noticesSite(t, &fakeNoticeStore{ended: []notices.Notice{over}}, live)

	admin := getAdminPage(t, mux, "/admin/notices")
	assert.Contains(t, admin, `<a class="btn btn-primary" href="/admin/notices/new">`)
	assert.Contains(t, admin, `<a class="nt-row" href="/admin/notices/1/edit" data-notice="1">`)
	assert.Contains(t, admin, `<a class="nt-link" href="/admin/notices/4/edit">Over and done</a>`)
	assert.Contains(t, admin, `href="/admin/notices/new?from=4">Use again</a>`)

	w := admintest.ServeAs(t, mux, "viewer", http.MethodGet, "/admin/notices")
	require.Equal(t, http.StatusOK, w.Code)
	viewer := w.Body.String()
	assert.NotContains(t, viewer, "/admin/notices/new")
	assert.NotContains(t, viewer, "Use again")
	assert.Contains(t, viewer, `href="/admin/notices/1/edit"`, "a viewer can still open a notice")
	assert.Contains(t, viewer, `href="/admin/notices/4/edit"`)
}

// TestNoticesPage_MarksTheNoticeJustWritten: the list a write comes back to
// marks that notice's row, live or ended, and no other.
func TestNoticesPage_MarksTheNoticeJustWritten(t *testing.T) {
	end := time.Now().Add(-time.Hour)
	over := aNotice(4, "DETOUR", "Over and done", time.Now().Add(-48*time.Hour), &end, notices.Target{RouteID: "R1"})
	live := aNotice(1, "DETOUR", "Route 1: diverted", time.Now().Add(-time.Hour), nil, notices.Target{RouteID: "R1"})
	other := aNotice(2, "DETOUR", "Route 2: diverted", time.Now().Add(-time.Hour), nil, notices.Target{RouteID: "R2"})
	mux, _ := noticesSite(t, &fakeNoticeStore{ended: []notices.Notice{over}}, live, other)

	body := getAdminPage(t, mux, "/admin/notices?written=1")
	assert.Contains(t, body, `<a class="nt-row tone-in" href="/admin/notices/1/edit" data-notice="1">`)
	assert.Contains(t, body, `<a class="nt-row" href="/admin/notices/2/edit" data-notice="2">`)
	assert.Contains(t, body, `<tr data-notice="4">`)

	body = getAdminPage(t, mux, "/admin/notices?written=4")
	assert.Contains(t, body, `<tr data-notice="4" class="tone-in">`)
	assert.Equal(t, 1, strings.Count(body, "tone-in"))

	for _, path := range []string{"/admin/notices", "/admin/notices?written=abc", "/admin/notices?written=9"} {
		assert.NotContains(t, getAdminPage(t, mux, path), "tone-in", path)
	}
}

func TestNoticeForm_PostsAndReusesLocalizedText(t *testing.T) {
	st := &fakeNoticeStore{}
	mux, board := noticesSite(t, st)
	form := aNoticeForm()
	form.Set("language", "en")
	form["translation_language"] = []string{"", "es-mx", ""}
	form["translation_header"] = []string{"", "Desvío de la ruta 1", ""}
	form["translation_description"] = []string{"", "Suba en la parada ST1.", ""}

	newPage := getAdminPage(t, mux, "/admin/notices/new")
	assert.Contains(t, newPage, "Notice languages")
	assert.Contains(t, newPage, `name="translation_language"`)
	resp := postNoticeForm(t, mux, "/admin/notices", form)
	require.Equal(t, http.StatusSeeOther, resp.Code, resp.Body.String())
	posted := board.Snapshot(time.Now()).Postings
	require.Len(t, posted, 1)
	created := posted[0].Notice
	st.kept = append(st.kept, created)
	id := strconv.FormatInt(created.ID, 10)
	for _, path := range []string{"/admin/notices/" + id + "/edit", "/admin/notices/new?from=" + id} {
		page := getAdminPage(t, mux, path)
		assert.Contains(t, page, `name="language" value="en"`)
		assert.Contains(t, page, `name="translation_language" value="es-MX"`)
		assert.Contains(t, page, `name="translation_header" value="Desvío de la ruta 1"`)
		assert.Contains(t, page, "Suba en la parada ST1.")
	}

	form["translation_language"][1] = "en"
	refusal := postNoticeForm(t, mux, "/admin/notices", form)
	assert.Equal(t, http.StatusUnprocessableEntity, refusal.Code)
	assert.Contains(t, refusal.Body.String(), "The language en is already used.")
}
