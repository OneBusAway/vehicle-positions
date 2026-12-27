package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNoticeReachWords(t *testing.T) {
	cases := []struct {
		name    string
		reach   notices.Reach
		targets int
		want    string
	}{
		{"nothing chosen", notices.Reach{}, 0, "Nothing is covered yet."},
		{"nothing the schedule has", notices.Reach{}, 2, "Nothing in the schedule loaded now is covered."},
		{"until an end", notices.Reach{Routes: 3, Stops: 41, Trips: 212}, 3, "3 routes, 41 stops and about 212 scheduled trips before it ends."},
		{"one of each", notices.Reach{Routes: 1, Stops: 1, Trips: 1}, 1, "1 route, 1 stop and about 1 scheduled trip before it ends."},
		{"with no end", notices.Reach{Routes: 1, Stops: 9, Trips: 60, Open: true}, 1, "1 route, 9 stops and about 60 scheduled trips a day."},
		{"a long notice", notices.Reach{Routes: 2, Stops: 20, Trips: 700, Capped: true}, 1, "2 routes, 20 stops and about 700 scheduled trips in the next 7 days."},
		{"no trip", notices.Reach{Routes: 1, Stops: 1}, 1, "1 route, 1 stop and no scheduled trip before it ends."},
		{"trips by headway beside timed ones", notices.Reach{Routes: 1, Stops: 9, Trips: 12, Headway: true}, 1, "1 route, 9 stops and about 12 scheduled trips before it ends. Trips that run by headway are not counted."},
		{"only trips by headway", notices.Reach{Routes: 1, Stops: 9, Headway: true, Open: true}, 1, "1 route, 9 stops and trips that run by headway a day."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, noticeReachWords(tc.reach, tc.targets))
		})
	}
}

// TestNoticeFormData_Outlook reads the fixture schedule on its own clock:
// route R1 runs at 08:00 and 10:00 on a weekday.
func TestNoticeFormData_Outlook(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name == "stop_times.txt" {
			return append(bytes.TrimRight(body, "\n"), []byte("\nT3,25:25:00,25:25:00,ST1,5,\n")...)
		}
		return body
	})
	now := noticeAt(7, 6, 0)
	form := noticeFormData{
		Effect: "DETOUR", StartsAt: "2026-12-07T06:00", EndsAt: "2026-12-07T12:00",
		Targets: []notices.Target{{RouteID: "R1"}},
	}

	t.Run("a route for a morning", func(t *testing.T) {
		got := form.outlook(ix, now)
		assert.Equal(t, noticeOutlook{
			Period: "Today, 06:00 to 12:00",
			Reach:  "1 route, 3 stops and about 2 scheduled trips before it ends.",
			Hints:  []string{},
		}, got)
	})

	// Publishing a form with no end and the box unticked is refused, so the
	// preview does not say it runs until further notice.
	t.Run("with no end written yet it is counted as open, and says the end is missing", func(t *testing.T) {
		f := form
		f.StartsAt, f.EndsAt = "", ""
		got := f.outlook(ix, now)
		assert.Equal(t, "From 06:00 today. No end yet: set Until, or tick Until further notice", got.Period)
		assert.Equal(t, "1 route, 3 stops and about 2 scheduled trips a day.", got.Reach)
		_, err := f.draft(noticeLoc, now)
		assert.Error(t, err, "as publishing it would")
	})

	t.Run("until further notice, once the box is ticked", func(t *testing.T) {
		f := form
		f.StartsAt, f.EndsAt, f.Open = "", "", true
		got := f.outlook(ix, now)
		assert.Equal(t, "From 06:00 today, until further notice", got.Period)
		assert.Equal(t, "1 route, 3 stops and about 2 scheduled trips a day.", got.Reach)
	})

	t.Run("a notice an admin ended says so in place of its period", func(t *testing.T) {
		f := form
		f.EndedHow = "Ended by an admin, 09:30 today"
		assert.Equal(t, "Ended by an admin, 09:30 today", f.outlook(ix, now).Period)
	})

	t.Run("a notice that ended during a trip has no remaining trips", func(t *testing.T) {
		f := form
		f.EndsAt = "2026-12-07T08:05"
		got := f.outlook(ix, noticeAt(7, 8, 7))
		assert.Equal(t, "1 route, 3 stops and no scheduled trip before it ends.", got.Reach)
		got = f.outlook(ix, noticeAt(7, 8, 5))
		assert.Equal(t, "1 route, 3 stops and no scheduled trip before it ends.", got.Reach)
	})

	t.Run("nothing chosen yet", func(t *testing.T) {
		f := form
		f.Targets = nil
		assert.Equal(t, "Nothing is covered yet.", f.outlook(ix, now).Reach)
	})

	t.Run("times that cannot be read give no outlook", func(t *testing.T) {
		f := form
		f.StartsAt = "soon"
		got := f.outlook(ix, now)
		assert.Equal(t, noticeOutlook{Hints: []string{}}, got)
		assert.NotNil(t, got.Hints, "the script reads a list")
	})

	t.Run("more than 31 days belongs in the schedule", func(t *testing.T) {
		f := form
		f.EndsAt = "2027-01-07T06:01"
		assert.Equal(t, []string{"This notice runs for more than 31 days. A change that long belongs in the schedule itself."}, f.outlook(ix, now).Hints)
		f.EndsAt = "2027-01-07T06:00"
		assert.Empty(t, f.outlook(ix, now).Hints, "31 days to the minute is not more")
	})

	t.Run("no service at a stop several routes call at", func(t *testing.T) {
		f := form
		f.Effect = notices.NoService
		f.Targets = []notices.Target{{StopID: "ST1"}, {StopID: "ST2"}, {RouteID: "R1", StopID: "ST1"}}
		assert.Equal(t, []string{"2 routes call at Stop ST1. Apps may show it closed for all of them: choose the route if only one is affected."}, f.outlook(ix, now).Hints)
		f.Effect = "DETOUR"
		assert.Empty(t, f.outlook(ix, now).Hints, "only No service closes a stop")
	})

	t.Run("no service on the whole network", func(t *testing.T) {
		f := form
		f.Effect, f.Network = notices.NoService, true
		got := f.outlook(ix, now)
		assert.Equal(t, []string{"This tells riders that nothing runs anywhere on the network."}, got.Hints)
		assert.Equal(t, "2 routes, 6 stops and about 2 scheduled trips before it ends.", got.Reach)
	})

	t.Run("with no schedule loaded", func(t *testing.T) {
		f := form
		f.Effect = notices.NoService
		got := f.outlook(nil, now.UTC())
		assert.Equal(t, "Nothing in the schedule loaded now is covered.", got.Reach)
		assert.Empty(t, got.Hints)
	})
}

// TestNoticeReach: the form's script posts the form as it stands and gets
// its outlook back. Nothing is stored, and a viewer is refused as for any
// post.
func TestNoticeReach(t *testing.T) {
	st := &fakeNoticeStore{}
	mux, board := noticesSite(t, st)
	form := aNoticeForm()
	form.Set("effect", notices.NoService)
	form.Set("covers", "network")
	form.Set("header", "")

	w := postNoticeForm(t, mux, "/admin/notices/reach", form)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	var got noticeOutlook
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Regexp(t, `^From \d\d:\d\d today, until further notice$`, got.Period)
	assert.Regexp(t, `^2 routes, 6 stops and (about \d+ scheduled trips?|no scheduled trip) a day\.$`, got.Reach, "a form the rules would still refuse has a reach")
	assert.Equal(t, []string{"This tells riders that nothing runs anywhere on the network."}, got.Hints)
	assert.Empty(t, st.created)
	assert.Empty(t, board.Snapshot(time.Now()).Postings)

	req := httptest.NewRequest(http.MethodPost, "/admin/notices/reach", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(admintest.CookieFor(t, "viewer"))
	refused := httptest.NewRecorder()
	mux.ServeHTTP(refused, req)
	assert.Equal(t, http.StatusForbidden, refused.Code)
}

func TestNoticeEditOutlook_UsesStoredFallBackTimes(t *testing.T) {
	november := time.Date(time.Now().Year()+1, time.November, 1, 0, 0, 0, 0, noticeLoc)
	fallBack := november.AddDate(0, 0, (7-int(november.Weekday()))%7)
	// The second 01:00 hour is UTC−08:00. GTFS trip offsets start an
	// hour before it on this service day, so the trip also runs in that hour.
	secondHour := time.Date(fallBack.Year(), time.November, fallBack.Day(), 9, 0, 0, 0, time.UTC)
	end := secondHour.Add(15*time.Minute + 35*time.Second)
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		switch name {
		case "calendar_dates.txt":
			return append(body, []byte("WEEKDAY,"+fallBack.Format("20060102")+",1\n")...)
		case "trips.txt":
			return append(body, []byte("R1,WEEKDAY,T7,S1,North,0\n")...)
		case "stop_times.txt":
			return append(body, []byte("T7,01:10:00,01:10:00,ST1,1,0\nT7,01:11:00,01:11:00,ST2,2,500\nT7,01:12:00,01:12:00,ST3,3,1001\n")...)
		}
		return body
	})
	cases := []struct {
		name  string
		start time.Time
	}{
		{"both endpoints in the second hour", secondHour.Add(2*time.Minute + 20*time.Second)},
		{"end before start on the wall clock", secondHour.Add(-10 * time.Minute)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			live := aNotice(1, "DETOUR", "A detour when clocks change", tc.start, &end, notices.Target{RouteID: "R1"})
			st := &fakeNoticeStore{kept: []notices.Notice{live}}
			ui := newTestAdminUI(t)
			ui.noticeStore = st
			ui.SetNotices(notices.NewBoard([]notices.Notice{live}, func() *rider.Index { return ix }))
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)

			want := "1 route, 3 stops and about 1 scheduled trip before it ends."
			page := getAdminPage(t, mux, "/admin/notices/1/edit")
			assert.True(t, strings.Contains(page, `<p id="notice-reach">`+want+`</p>`), "initial edit page counts the stored window")
			assert.True(t, strings.Contains(page, `name="notice_id" value="1"`), "the browser can identify the notice when refreshing reach")

			form := aNoticeForm()
			form.Set("notice_id", "1")
			form.Set("starts_at", tc.start.In(noticeLoc).Format(noticeFormTime))
			form.Set("ends_at", end.In(noticeLoc).Format(noticeFormTime))
			form.Set("target", `{"route_id":"R1"}`)
			form.Del("open")
			preview := func() noticeOutlook {
				w := postNoticeForm(t, mux, "/admin/notices/reach", form)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				var outlook noticeOutlook
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &outlook))
				return outlook
			}
			assert.Equal(t, want, preview().Reach)

			saved := postNoticeForm(t, mux, "/admin/notices/1", form)
			require.Equal(t, http.StatusSeeOther, saved.Code)
			updated := st.updated[1]
			require.NotNil(t, updated.EndsAt)
			assert.True(t, tc.start.Equal(updated.StartsAt))
			assert.True(t, end.Equal(*updated.EndsAt))

			form.Set("starts_at", fallBack.Add(3*time.Hour).Format(noticeFormTime))
			assert.Equal(t, "1 route, 3 stops and no scheduled trip before it ends.", preview().Reach, "a changed time uses the submitted value")
		})
	}
}

// TestNoticeForm_SaysWhatRidersWillSee: the page comes with the preview and
// the reach already filled in, so they are there before the script has run
// and for a viewer, whose page never asks.
func TestNoticeForm_SaysWhatRidersWillSee(t *testing.T) {
	end := time.Now().Add(48 * time.Hour)
	live := aNotice(1, "DETOUR", "Route 1: diverted", time.Now().Add(-time.Hour), &end, notices.Target{RouteID: "R1"})
	live.URL = "https://example.org/detour"
	mux, _ := noticesSite(t, &fakeNoticeStore{}, live)

	for _, role := range []string{"admin", "viewer"} {
		t.Run(role, func(t *testing.T) {
			w := admintest.ServeAs(t, mux, role, http.MethodGet, "/admin/notices/1/edit")
			require.Equal(t, http.StatusOK, w.Code)
			body := w.Body.String()
			assert.Contains(t, body, `<span class="pill" id="pv-effect">Detour</span>`)
			assert.Contains(t, body, `<div class="hd" id="pv-header" data-empty="The header">Route 1: diverted</div>`)
			assert.Contains(t, body, `id="pv-text" data-empty="What riders should do instead">What to do instead.</div>`)
			assert.Regexp(t, `<div class="lk" id="pv-link">.*<span>https://example.org/detour</span></div>`, body)
			assert.Regexp(t, `<div class="when" id="pv-period">[^<]+ to [^<]+</div>`, body)
			assert.Regexp(t, `<p id="notice-reach">1 route, 3 stops and (about \d+ scheduled trips?|no scheduled trip) before it ends\.</p>`, body)
			assert.Equal(t, role == "admin", strings.Contains(body, `id="header-left"`), "only a form that can be typed in counts what is left")
		})
	}

	blank := getAdminPage(t, mux, "/admin/notices/new")
	assert.Contains(t, blank, `<span class="pill" id="pv-effect"></span>`)
	assert.Contains(t, blank, `<div class="hd" id="pv-header" data-empty="The header"></div>`)
	assert.Contains(t, blank, `<div class="lk" id="pv-link" hidden>`)
	assert.Contains(t, blank, `<p id="notice-reach">Nothing is covered yet.</p>`)
	assert.Contains(t, blank, `<ul class="nt-hints" id="notice-hints"></ul>`)
}
