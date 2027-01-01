package admin

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"slices"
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

// fakeNoticeStore is the notices the page reads from the database: the ones
// that have ended, latest first.
type fakeNoticeStore struct {
	ended []notices.Notice
	// kept is the notices that have not ended, for a read by id.
	kept []notices.Notice
	err  error
	// limit and offset are what the page last asked for.
	limit, offset int
	searchCalls   int

	// created, updated and endedIDs are the writes that were asked for, and
	// writeErr what each of them answers when it is set.
	created  []notices.Draft
	updated  map[int64]notices.Draft
	endedIDs []int64
	writeErr error
}

func (f *fakeNoticeStore) GetNotice(_ context.Context, id int64) (*notices.Notice, error) {
	if f.err != nil {
		return nil, f.err
	}
	for _, n := range slices.Concat(f.ended, f.kept) {
		if n.ID == id {
			return &n, nil
		}
	}
	return nil, store.ErrNoticeNotFound
}

func (f *fakeNoticeStore) CreateNotice(_ context.Context, d notices.Draft) (*notices.Notice, error) {
	if f.writeErr != nil {
		return nil, f.writeErr
	}
	f.created = append(f.created, d)
	return &notices.Notice{ID: int64(100 + len(f.created)), Draft: d}, nil
}

func (f *fakeNoticeStore) UpdateNotice(_ context.Context, id int64, d notices.Draft, _ time.Time) (*notices.Notice, error) {
	if f.writeErr != nil {
		return nil, f.writeErr
	}
	if f.updated == nil {
		f.updated = make(map[int64]notices.Draft)
	}
	f.updated[id] = d
	return &notices.Notice{ID: id, Draft: d}, nil
}

func (f *fakeNoticeStore) EndNotice(ctx context.Context, id int64, now time.Time) (*notices.Notice, error) {
	if f.writeErr != nil {
		return nil, f.writeErr
	}
	n, err := f.GetNotice(ctx, id)
	if err != nil {
		return nil, err
	}
	f.endedIDs = append(f.endedIDs, id)
	n.EndedAt = &now
	return n, nil
}

func (f *fakeNoticeStore) SearchEndedNotices(_ context.Context, _ time.Time, search string, limit, offset int) ([]notices.Notice, error) {
	f.searchCalls++
	f.limit, f.offset = limit, offset
	if f.err != nil {
		return nil, f.err
	}
	var matched []notices.Notice
	search = strings.ToLower(search)
	for _, notice := range f.ended {
		if strings.Contains(strings.ToLower(notice.Header), search) ||
			strings.Contains(strings.ToLower(notice.Description), search) {
			matched = append(matched, notice)
		}
	}
	return matched[min(offset, len(matched)):min(offset+limit, len(matched))], nil
}

// noticesSite is the admin site over a board of open notices and a store of
// ended ones, read against the fixture schedule.
func noticesSite(t *testing.T, st *fakeNoticeStore, open ...notices.Notice) (*http.ServeMux, *notices.Board) {
	t.Helper()
	ix := ridertest.PlainFixtureIndex(t)
	board := notices.NewBoard(open, func() *rider.Index { return ix })
	st.kept = append(st.kept, open...)
	ui := newTestAdminUI(t)
	ui.noticeStore = st
	ui.SetNotices(board)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	return mux, board
}

// aNotice is a notice of the effect that covers targets from start, until
// end when one is given.
func aNotice(id int64, effect, header string, start time.Time, end *time.Time, targets ...notices.Target) notices.Notice {
	return notices.Notice{ID: id, Draft: notices.Draft{
		Effect: effect, Cause: notices.UnknownCause, Header: header, Description: "What to do instead.",
		StartsAt: start, EndsAt: end, Targets: targets,
	}}
}

var (
	// noticeLoc is the fixture schedule's clock, and noticeNow a Monday
	// afternoon on it.
	noticeLoc = mustLoadLocation("America/Los_Angeles")
	noticeNow = time.Date(2026, 12, 7, 14, 20, 0, 0, noticeLoc)
)

func mustLoadLocation(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

func noticeAt(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, noticeLoc)
}

func TestNoticeAxis(t *testing.T) {
	axis := newNoticeAxis(noticeNow, noticeLoc)
	assert.Equal(t, noticeAt(6, 0, 0), axis.start, "yesterday's midnight")
	assert.Equal(t, noticeAt(14, 0, 0), axis.end, "eight days on")

	days := axis.days(noticeNow)
	require.Len(t, days, noticeAxisDays)
	assert.Equal(t, noticeAxisDay{Text: "Sun 6"}, days[0])
	assert.Equal(t, noticeAxisDay{Text: "Mon 7", Today: true}, days[1])
	assert.Equal(t, noticeAxisDay{Text: "Sun 13"}, days[7])

	assert.InDelta(t, 0, axis.at(noticeAt(1, 0, 0)), 0.001, "kept within the axis")
	assert.InDelta(t, 12.5, axis.at(noticeAt(7, 0, 0)), 0.001)
	assert.InDelta(t, 100, axis.at(noticeAt(20, 0, 0)), 0.001)

	end := noticeAt(9, 0, 0)
	cases := []struct {
		name  string
		start time.Time
		end   *time.Time
		class string
		want  noticeBar
	}{
		{"within the axis", noticeAt(7, 0, 0), &end, "", noticeBar{Show: true, Left: "12.50", Width: "25.00"}},
		{"no end runs to the edge", noticeAt(7, 0, 0), nil, "coming", noticeBar{Show: true, Left: "12.50", Width: "87.50", Class: "coming open"}},
		{"began before the axis", noticeAt(1, 0, 0), &end, "", noticeBar{Show: true, Left: "0.00", Width: "37.50", Class: "from-before"}},
		{"began before it and has no end", noticeAt(1, 0, 0), nil, "held", noticeBar{Show: true, Left: "0.00", Width: "100.00", Class: "held from-before open"}},
		{"starts after the axis ends", noticeAt(14, 0, 0), nil, "coming", noticeBar{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, axis.bar(aNotice(1, "DETOUR", "x", tc.start, tc.end), tc.class))
		})
	}
}

// TestNoticeAxis_DaysAreTheClocksDays holds the axis to whole days on the
// page's clock on the night the clocks change, when a day is 25 hours.
func TestNoticeAxis_DaysAreTheClocksDays(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, noticeLoc)
	axis := newNoticeAxis(now, noticeLoc)
	assert.Equal(t, time.Date(2026, 10, 31, 0, 0, 0, 0, noticeLoc), axis.start)
	assert.Equal(t, time.Date(2026, 11, 8, 0, 0, 0, 0, noticeLoc), axis.end)
	assert.Equal(t, 8*24*time.Hour+time.Hour, axis.end.Sub(axis.start))
	assert.True(t, axis.days(now)[1].Today)
}

// TestNoticeAxis_DaysAcrossASkippedMidnight holds the axis's labels and
// Today to the civil dates when the page's zone skips a day's midnight:
// America/Santiago moves the clocks from 00:00 to 01:00 on 5 September 2027,
// so time.Date on that day lands on the 4th at 23:00 and stepping the axis
// from its start would label it Sat 4 twice and lose the 5th.
func TestNoticeAxis_DaysAcrossASkippedMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	require.NoError(t, err)
	open := func(day int) time.Time { return time.Date(2027, 9, day, 12, 0, 0, 0, loc) }
	labels := func(texts ...string) []noticeAxisDay {
		days := make([]noticeAxisDay, len(texts))
		for i, text := range texts {
			days[i] = noticeAxisDay{Text: text, Today: i == 1}
		}
		return days
	}
	cases := []struct {
		name string
		now  time.Time
		want []noticeAxisDay
	}{
		{"opened on 3 Sep", open(3), labels("Thu 2", "Fri 3", "Sat 4", "Sun 5", "Mon 6", "Tue 7", "Wed 8", "Thu 9")},
		{"opened on 4 Sep", open(4), labels("Fri 3", "Sat 4", "Sun 5", "Mon 6", "Tue 7", "Wed 8", "Thu 9", "Fri 10")},
		{"opened on 5 Sep", open(5), labels("Sat 4", "Sun 5", "Mon 6", "Tue 7", "Wed 8", "Thu 9", "Fri 10", "Sat 11")},
		{"opened on 6 Sep", open(6), labels("Sun 5", "Mon 6", "Tue 7", "Wed 8", "Thu 9", "Fri 10", "Sat 11", "Sun 12")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			axis := newNoticeAxis(tc.now, loc)
			assert.Equal(t, tc.want, axis.days(tc.now))
		})
	}

	// The day whose midnight the clocks skip starts when the new offset does.
	axis := newNoticeAxis(open(6), loc)
	assert.Equal(t, time.Date(2027, 9, 5, 1, 0, 0, 0, loc), axis.start)
	assert.Equal(t, time.Date(2027, 9, 13, 0, 0, 0, 0, loc), axis.end)
}

func TestNoticeTimesInWords(t *testing.T) {
	end := noticeAt(9, 18, 0)
	sameDay := noticeAt(12, 14, 0)
	nextYear := time.Date(2027, 1, 2, 4, 0, 0, 0, noticeLoc)

	assert.Equal(t, "06:00 today", noticeMoment(noticeAt(7, 6, 0), noticeLoc, noticeNow))
	assert.Equal(t, "Wed 9 Dec 18:00", noticeMoment(end, noticeLoc, noticeNow))
	assert.Equal(t, "Sat 2 Jan 2027 04:00", noticeMoment(nextYear, noticeLoc, noticeNow))
	assert.Equal(t, "14:00 today", noticeMoment(time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC), noticeLoc, noticeNow), "on the page's clock, whatever the time's own")
	assert.Equal(t, "Tue 8 Dec 23:00", noticeMoment(time.Date(2026, 12, 9, 7, 0, 0, 0, time.UTC), noticeLoc, noticeNow))

	assert.Equal(t, "06:00 today to Wed 9 Dec 18:00", noticePeriod(noticeAt(7, 6, 0), &end, noticeLoc, noticeNow))
	assert.Equal(t, "Sat 12 Dec, 05:00 to 14:00", noticePeriod(noticeAt(12, 5, 0), &sameDay, noticeLoc, noticeNow))
	assert.Equal(t, "from Fri 4 Dec 09:00, until further notice", noticePeriod(noticeAt(4, 9, 0), nil, noticeLoc, noticeNow))

	assert.Equal(t, "until Wed 9 Dec 18:00", noticeUntil(&end, noticeLoc, noticeNow))
	assert.Equal(t, "until further notice", noticeUntil(nil, noticeLoc, noticeNow))
}

func TestNewNoticeRow(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	axis := newNoticeAxis(noticeNow, noticeLoc)
	end := noticeAt(9, 18, 0)
	post := func(n notices.Notice) *notices.Posting {
		t.Helper()
		board := notices.NewBoard([]notices.Notice{n}, func() *rider.Index { return ix })
		snap := board.Snapshot(noticeNow)
		require.Len(t, snap.Postings, 1)
		return &snap.Postings[0]
	}

	t.Run("live", func(t *testing.T) {
		row := newNoticeRow(post(aNotice(1, "DETOUR", "Route 1: diverted", noticeAt(7, 6, 0), &end,
			notices.Target{RouteID: "R1"}, notices.Target{RouteID: "R1", StopID: "ST2"}, notices.Target{StopID: "LP1"})), ix, axis, noticeNow)
		assert.Equal(t, "Detour", row.Effect)
		assert.False(t, row.Severe)
		assert.Equal(t, "Live", row.State)
		assert.Equal(t, "since 06:00 today, until Wed 9 Dec 18:00", row.When)
		assert.Empty(t, row.Why)
		require.Len(t, row.Covers, 3)
		assert.Equal(t, "1", row.Covers[0].Badge.Name)
		assert.Equal(t, "Straight", row.Covers[0].Text, "a route by its badge and long name")
		assert.Equal(t, "1", row.Covers[1].Badge.Name)
		assert.Equal(t, "at Stop ST2", row.Covers[1].Text)
		assert.Empty(t, row.Covers[2].Badge.Name)
		assert.Equal(t, "Stop LP1", row.Covers[2].Text)
		assert.Zero(t, row.More)
		assert.Equal(t, noticeBar{Show: true, Left: "15.62", Width: "31.25"}, row.Bar, "from 30 to 90 of the axis's 192 hours")
	})

	t.Run("coming, for the whole network", func(t *testing.T) {
		row := newNoticeRow(post(aNotice(2, "NO_SERVICE", "No service", noticeAt(12, 5, 0), nil, notices.Target{})), ix, axis, noticeNow)
		assert.True(t, row.Severe)
		assert.Equal(t, "Coming", row.State)
		assert.Equal(t, "from Sat 12 Dec 05:00, until further notice", row.When)
		assert.Equal(t, []noticeCover{{Text: "Whole network"}}, row.Covers)
		assert.Equal(t, "coming open", row.Bar.Class)
	})

	t.Run("more targets than a row names", func(t *testing.T) {
		row := newNoticeRow(post(aNotice(3, "STOP_MOVED", "Stops moved", noticeAt(7, 6, 0), nil,
			notices.Target{StopID: "ST1"}, notices.Target{StopID: "ST2"}, notices.Target{StopID: "ST3"},
			notices.Target{StopID: "LP1"}, notices.Target{StopID: "LP2"}, notices.Target{StopID: "LP3"})), ix, axis, noticeNow)
		assert.Len(t, row.Covers, maxNoticeCovers)
		assert.Equal(t, 2, row.More)
	})

	t.Run("nothing it covers is in the schedule", func(t *testing.T) {
		row := newNoticeRow(post(aNotice(4, "REDUCED_SERVICE", "Route 6: every 30 minutes", noticeAt(7, 0, 0), &end, notices.Target{RouteID: "R6"})), ix, axis, noticeNow)
		assert.Equal(t, "Not in the feed", row.State)
		assert.Equal(t, "00:00 today to Wed 9 Dec 18:00", row.When)
		assert.Equal(t, "Route R6 is not in the schedule loaded now, so apps could not place this notice. It goes out again if it comes back.", row.Why)
		assert.Equal(t, "held", row.Bar.Class)
		require.Len(t, row.Covers, 1)
		assert.Equal(t, "R6", row.Covers[0].Badge.Name, "named by its id")
	})

	t.Run("some of what it covers is not in the schedule", func(t *testing.T) {
		row := newNoticeRow(post(aNotice(5, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil,
			notices.Target{RouteID: "R1"}, notices.Target{StopID: "S9"}, notices.Target{RouteID: "R2", StopID: "ST1"})), ix, axis, noticeNow)
		assert.Equal(t, "Live", row.State)
		assert.Equal(t, "Stop S9 and route R2 at stop ST1 are not in the schedule loaded now, so the feed leaves them out of this notice.", row.Why)
		assert.Equal(t, "Stop S9", row.Covers[1].Text)
	})

	t.Run("no schedule is loaded", func(t *testing.T) {
		board := notices.NewBoard([]notices.Notice{aNotice(6, "DETOUR", "Diverted", noticeAt(7, 6, 0), nil, notices.Target{RouteID: "R1"})}, func() *rider.Index { return nil })
		p := board.Snapshot(noticeNow).Postings[0]
		row := newNoticeRow(&p, nil, newNoticeAxis(noticeNow, time.UTC), noticeNow)
		assert.Equal(t, "Not in the feed", row.State)
		assert.Equal(t, "No schedule is loaded, so apps could not place this notice. It goes out again once one is.", row.Why)
		assert.Equal(t, "R1", row.Covers[0].Badge.Name)
	})
}

func TestNewEndedNoticeRow(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	end := noticeAt(5, 18, 0)
	ran := aNotice(7, "MODIFIED_SERVICE", "Sunday timetable", noticeAt(5, 6, 0), &end, notices.Target{})
	row := newEndedNoticeRow(ran, ix, noticeLoc, noticeNow)
	assert.Equal(t, "Changed service", row.Effect)
	assert.Equal(t, "Sat 5 Dec, 06:00 to 18:00", row.Ran)
	assert.Equal(t, "Ran to its end", row.How)
	assert.Empty(t, row.At)
	assert.Equal(t, "/admin/audit?type=notice&id=7", row.HistoryURL)

	early := noticeAt(5, 9, 30)
	ran.EndedAt = &early
	row = newEndedNoticeRow(ran, ix, noticeLoc, noticeNow)
	assert.Equal(t, "Ended by an admin", row.How)
	assert.Equal(t, "Sat 5 Dec 09:30", row.At)

	before := noticeAt(4, 9, 30)
	ran.EndedAt = &before
	assert.Equal(t, "Ended before it started", newEndedNoticeRow(ran, ix, noticeLoc, noticeNow).How)
}

func TestNoticesHeadline(t *testing.T) {
	assert.Equal(t, "No notices are in the feed", noticesHeadline(0))
	assert.Equal(t, "1 notice is in the feed", noticesHeadline(1))
	assert.Equal(t, "3 notices are in the feed", noticesHeadline(3))
}

// TestNoticesPage is the page as an admin and as a viewer read it: the open
// notices from the board with what the feed does with each, the ended ones
// from the store, and its place in the menu.
func TestNoticesPage(t *testing.T) {
	now := time.Now()
	hour := time.Hour
	later := now.Add(48 * hour)
	past := now.Add(-24 * hour)
	early := now.Add(-30 * hour)
	st := &fakeNoticeStore{ended: []notices.Notice{
		{ID: 9, EndedAt: &early, Draft: aNotice(9, "STOP_MOVED", "Stop ST3 is back", now.Add(-72*hour), &past, notices.Target{StopID: "ST3"}).Draft},
		aNotice(8, "NO_SERVICE", "No service on the holiday", now.Add(-96*hour), &past, notices.Target{}),
	}}
	mux, _ := noticesSite(t, st,
		aNotice(1, "DETOUR", "Route 1: diverted", now.Add(-hour), &later, notices.Target{RouteID: "R1"}, notices.Target{RouteID: "R1", StopID: "ST2"}),
		aNotice(2, "NO_SERVICE", "Route 2 <b>closed</b>", now.Add(24*hour), nil, notices.Target{RouteID: "R2"}),
		aNotice(3, "REDUCED_SERVICE", "Route 6: every 30 minutes", now.Add(-2*hour), nil, notices.Target{RouteID: "R6"}),
	)

	for _, role := range []string{"admin", "viewer"} {
		t.Run(role, func(t *testing.T) {
			w := admintest.ServeAs(t, mux, role, http.MethodGet, "/admin/notices")
			require.Equal(t, http.StatusOK, w.Code)
			body := w.Body.String()

			assert.Contains(t, body, `<h2 class="h1">2 notices are in the feed</h2>`, "the one the schedule cannot place is not counted")
			assert.Contains(t, body, "Times are America/Los_Angeles time.")
			assert.Equal(t, admintest.RailOpen, admintest.RailLink(body, "/admin/notices"))

			rows := noticeRowsIn(t, body)
			require.Len(t, rows, 3)
			assert.Contains(t, rows[0], "Route 6: every 30 minutes")
			assert.Contains(t, rows[0], "<b>Not in the feed</b>")
			assert.Contains(t, rows[0], "Route R6 is not in the schedule loaded now")
			assert.Contains(t, rows[0], `class="nt-bar held`)
			assert.Contains(t, rows[1], "Route 1: diverted")
			assert.Contains(t, rows[1], "<b>Live</b>")
			assert.Contains(t, rows[1], `<span class="pill">Detour</span>`)
			assert.Contains(t, rows[1], "at Stop ST2")
			assert.NotContains(t, rows[1], `class="why"`)
			assert.Contains(t, rows[2], "<b>Coming</b>")
			assert.Contains(t, rows[2], `<span class="pill pill-warn">No service</span>`)
			assert.Contains(t, rows[2], "Route 2 &lt;b&gt;closed&lt;/b&gt;", "a notice's words are written as words")
			assert.Contains(t, rows[2], `class="nt-bar coming open"`)

			_, ended, found := strings.Cut(body, `id="ended"`)
			require.True(t, found, "the ended notices have their own card")
			assert.Less(t, strings.Index(ended, "Stop ST3 is back"), strings.Index(ended, "No service on the holiday"), "in the store's order")
			assert.Contains(t, ended, "Ended by an admin")
			assert.Contains(t, ended, "Ran to its end")
			assert.Contains(t, ended, `href="/admin/audit?type=notice&amp;id=9"`)
			assert.Contains(t, ended, "2 ended notices shown, page 1")
		})
	}
	assert.Equal(t, adminPageSize+1, st.limit, "one past the page, to know whether there is a next")
	assert.Zero(t, st.offset)
}

// noticeRowsIn is each open notice's row on the page, in order.
func noticeRowsIn(t *testing.T, body string) []string {
	t.Helper()
	parts := strings.Split(body, `<a class="nt-row"`)
	rows := make([]string, 0, len(parts)-1)
	for _, part := range parts[1:] {
		row, _, found := strings.Cut(part, "</li>")
		require.True(t, found)
		rows = append(rows, row)
	}
	return rows
}

func TestNoticesPage_WithNothingToShow(t *testing.T) {
	mux, _ := noticesSite(t, &fakeNoticeStore{})
	body := getAdminPage(t, mux, "/admin/notices")
	assert.Contains(t, body, `<h2 class="h1">No notices are in the feed</h2>`)
	assert.Contains(t, body, "Nothing to tell riders now")
	assert.Empty(t, noticeRowsIn(t, body))
	assert.NotContains(t, body, `id="ended"`, "no card for ended notices when there are none")
	assert.NotContains(t, body, "nt-head")
}

// TestNoticesPage_WithNoScheduleLoaded: the page a server with no schedule
// would draw. Nothing is in the feed, and each notice says why.
func TestNoticesPage_WithNoScheduleLoaded(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.SetNotices(notices.NewBoard([]notices.Notice{
		aNotice(1, "DETOUR", "Route 1: diverted", time.Now().Add(-time.Hour), nil, notices.Target{RouteID: "R1"}),
	}, func() *rider.Index { return nil }))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/notices")
	assert.Contains(t, body, `<h2 class="h1">No notices are in the feed</h2>`)
	assert.Contains(t, body, "Times are UTC time.")
	assert.Contains(t, body, "No schedule is loaded, so apps could not place this notice.")
}

func TestNoticesPage_EndedNoticesArePaged(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Hour)
	st := &fakeNoticeStore{}
	for id := int64(adminPageSize + 5); id >= 1; id-- {
		st.ended = append(st.ended, aNotice(id, "DETOUR", "Ended notice "+string(rune('A'+id%26)), now.Add(-48*time.Hour), &past, notices.Target{}))
	}
	mux, _ := noticesSite(t, st)

	first := getAdminPage(t, mux, "/admin/notices")
	assert.Contains(t, first, "50 ended notices shown, page 1")
	assert.Contains(t, first, `href="/admin/notices?page=2#ended"`)
	assert.Equal(t, adminPageSize, strings.Count(first, `<tr data-notice="`))

	second := getAdminPage(t, mux, "/admin/notices?page=2")
	assert.Equal(t, adminPageSize, st.offset)
	assert.Contains(t, second, "5 ended notices shown, page 2")
	assert.Contains(t, second, `href="/admin/notices?page=1#ended"`)
	assert.NotContains(t, second, "page=3")

	past3 := getAdminPage(t, mux, "/admin/notices?page=3")
	assert.Contains(t, past3, `id="ended"`, "a page past the last still shows the way back")
	assert.Contains(t, past3, `href="/admin/notices?page=2#ended"`)
}

func TestNoticesPage_SearchesEndedHistoryBeforePaging(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Hour)
	st := &fakeNoticeStore{}
	for id := int64(adminPageSize + 3); id > 0; id-- {
		match := aNotice(id, "DETOUR", "Past street closure", now.Add(-2*time.Hour), &past, notices.Target{})
		match.Description = "Westbound stop affected by a 20% reduction"
		st.ended = append(st.ended, match)
		st.ended = append(st.ended, aNotice(id+1000, "DETOUR", "Unrelated past notice", now.Add(-2*time.Hour), &past, notices.Target{}))
	}
	active := aNotice(999, "DETOUR", "Current Westbound notice", now.Add(-time.Hour), nil, notices.Target{})
	mux, _ := noticesSite(t, st, active)

	first := getAdminPage(t, mux, "/admin/notices?q=+WESTBOUND+stop+AFFECTED+by+a+20%25+")
	assert.Contains(t, first, "50 ended notices shown, page 1")
	assert.Contains(t, html.UnescapeString(first), `href="/admin/notices?page=2&q=WESTBOUND+stop+AFFECTED+by+a+20%25#ended"`)
	assert.Contains(t, first, "Current Westbound notice")
	assert.NotContains(t, first, "Unrelated past notice")
	second := getAdminPage(t, mux, "/admin/notices?page=2&q=WESTBOUND+stop+AFFECTED+by+a+20%25")
	assert.Contains(t, second, "3 ended notices shown, page 2")
	assert.Contains(t, html.UnescapeString(second), `href="/admin/notices?page=1&q=WESTBOUND+stop+AFFECTED+by+a+20%25#ended"`)
	assert.NotContains(t, second, "Unrelated past notice")
	missing := getAdminPage(t, mux, "/admin/notices?q=no+such+notice")
	assert.Contains(t, missing, "No ended notices match this search.")
	assert.Contains(t, missing, "Current Westbound notice")
}
func TestNoticesPage_QueryTooLong(t *testing.T) {
	st := &fakeNoticeStore{}
	mux, _ := noticesSite(t, st)
	w := requestAdminPage(t, mux, "/admin/notices?q="+strings.Repeat("a", 256))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Zero(t, st.limit)
}

func TestNoticesPage_AStoreErrorIsA500(t *testing.T) {
	logs := captureLogs(t)
	mux, _ := noticesSite(t, &fakeNoticeStore{err: errors.New("the database is away")})
	w := requestAdminPage(t, mux, "/admin/notices")
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "the database is away")
	assert.Contains(t, logs.String(), "rider notices: list ended notices")
}

func TestNoticesPage_SignedOutIsSentToSignIn(t *testing.T) {
	mux, _ := noticesSite(t, &fakeNoticeStore{})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/notices", nil))
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, admintest.LoginLocation(http.MethodGet, "/admin/notices"), w.Header().Get("Location"))
}

// TestNoticesPage_TheMenuNamesIt holds the menu to the plan: Rider notices
// is in the Live group, under Trips, and on the More page the phone opens.
func TestNoticesPage_TheMenuNamesIt(t *testing.T) {
	live := adminNav[0]
	require.Equal(t, "Live", live.Title)
	last := live.Items[len(live.Items)-1]
	assert.Equal(t, navItem{Page: "notices", Label: "Rider notices", Href: "/admin/notices", Icon: "campaign"}, last)
	assert.Equal(t, "trips", live.Items[len(live.Items)-2].Page)

	mux, _ := noticesSite(t, &fakeNoticeStore{})
	more := getAdminPage(t, mux, "/admin/more")
	assert.Contains(t, more, `href="/admin/notices"`)
	assert.Contains(t, string(admintest.EmbeddedStaticFiles(t)["icons.svg"]), `<symbol id="campaign" `)
}
