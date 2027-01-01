package admin

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// noticePageStore is the database behind the Rider notices page.
type noticePageStore interface {
	GetNotice(ctx context.Context, id int64) (*notices.Notice, error)
	store.EndedNoticeSearcher
	notices.Writer
}

// SetNotices gives the Rider notices page the board the service alerts feed
// is served from, so the page and the feed read the same notices. NewAdminUI
// starts from a board of its own with nothing on it.
func (ui *AdminUI) SetNotices(board *notices.Board) { ui.notices = board }

// noticeAxisDays is how many days the list's time axis covers: yesterday,
// today and the six days after.
const noticeAxisDays = 8

// maxNoticeCovers is how many of a notice's targets a row names before it
// counts the rest.
const maxNoticeCovers = 4

// noticeCover is one thing a notice covers, as a row names it: a route's
// badge, words, or both.
type noticeCover struct {
	Badge tripRoute
	Text  string
}

// noticeBar is a notice's period drawn on the list's axis.
type noticeBar struct {
	// Show is false for a period that starts after the axis ends.
	Show bool
	// Left and Width are percentages of the axis.
	Left  string
	Width string
	// Class says how the bar is drawn: coming or held, open for a period with
	// no end, from-before for one that began before the axis does.
	Class string
}

// noticeRow is a notice that has not ended, as the list shows it.
type noticeRow struct {
	ID     int64
	URL    string
	Effect string
	// Severe marks the effect apps act on hardest.
	Severe bool
	// State is Live, Coming, or Not in the feed.
	State  string
	When   string
	Header string
	Covers []noticeCover
	// More counts the targets past the ones Covers names.
	More int
	// Why says what the feed leaves out of the notice and why, or "".
	Why string
	Bar noticeBar
}

// endedNoticeRow is a notice that has ended.
type endedNoticeRow struct {
	ID     int64
	Effect string
	Header string
	Covers []noticeCover
	More   int
	Ran    string
	// How says how it ended, and At when, for one ended by hand.
	How        string
	At         string
	URL        string
	AgainURL   string
	HistoryURL string
}

// noticeAxisDay is one day's label on the list's axis.
type noticeAxisDay struct {
	Text  string
	Today bool
}

// noticeAxis is the list's time axis: whole days on the page's clock, from
// yesterday's midnight.
type noticeAxis struct {
	start, end time.Time
	// first is the civil date of the axis's first day, held at UTC midnight
	// so that adding days lands on dates rather than on the clock's hours,
	// which a zone can skip or repeat.
	first time.Time
	loc   *time.Location
}

func newNoticeAxis(now time.Time, loc *time.Location) noticeAxis {
	y, m, d := now.In(loc).Date()
	return noticeAxis{
		start: civilDayStart(y, m, d-1, loc),
		end:   civilDayStart(y, m, d-1+noticeAxisDays, loc),
		first: time.Date(y, m, d-1, 0, 0, 0, 0, time.UTC),
		loc:   loc,
	}
}

// civilDayStart is the first instant of the civil date y-m-d on loc's clock.
// Where the zone skips that date's midnight (clocks move forward across it),
// time.Date gives the day before, so the day starts when the new offset does.
func civilDayStart(y int, m time.Month, d int, loc *time.Location) time.Time {
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	want := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	if ty, tm, td := t.Date(); ty != want.Year() || tm != want.Month() || td != want.Day() {
		_, end := t.ZoneBounds()
		return end
	}
	return t
}

// at is how far along the axis t falls, a percentage kept within it.
func (a noticeAxis) at(t time.Time) float64 {
	p := float64(t.Sub(a.start)) * 100 / float64(a.end.Sub(a.start))
	return min(max(p, 0), 100)
}

func (a noticeAxis) days(now time.Time) []noticeAxisDay {
	ny, nm, nd := now.In(a.loc).Date()
	days := make([]noticeAxisDay, 0, noticeAxisDays)
	for i := range noticeAxisDays {
		day := a.first.AddDate(0, 0, i)
		y, m, d := day.Date()
		days = append(days, noticeAxisDay{Text: day.Format("Mon 2"), Today: y == ny && m == nm && d == nd})
	}
	return days
}

// bar draws n's period on the axis.
func (a noticeAxis) bar(n notices.Notice, class string) noticeBar {
	if !n.StartsAt.Before(a.end) {
		return noticeBar{}
	}
	left, right := a.at(n.StartsAt), 100.0
	if n.StartsAt.Before(a.start) {
		class += " from-before"
	}
	if n.EndsAt == nil {
		class += " open"
	} else {
		right = a.at(*n.EndsAt)
	}
	return noticeBar{Show: true, Left: percent(left), Width: percent(right - left), Class: strings.TrimSpace(class)}
}

func percent(p float64) string { return strconv.FormatFloat(p, 'f', 2, 64) }

// noticeMoment is t as a notice's times are written: "18:00 today", or
// "Wed 9 Dec 18:00", with the year when it is not now's.
func noticeMoment(t time.Time, loc *time.Location, now time.Time) string {
	if day := noticeDay(t, loc, now); day != "today" {
		return day + " " + t.In(loc).Format("15:04")
	}
	return t.In(loc).Format("15:04") + " today"
}

// noticeDay is the day t falls on: "today", or "Wed 9 Dec", with the year
// when it is not now's.
func noticeDay(t time.Time, loc *time.Location, now time.Time) string {
	local, today := t.In(loc), now.In(loc)
	switch {
	case local.Year() != today.Year():
		return local.Format("Mon 2 Jan 2006")
	case local.YearDay() == today.YearDay():
		return "today"
	default:
		return local.Format("Mon 2 Jan")
	}
}

// noticePeriod is a notice's period in words.
func noticePeriod(start time.Time, end *time.Time, loc *time.Location, now time.Time) string {
	switch {
	case end == nil:
		return "from " + noticeMoment(start, loc, now) + ", until further notice"
	case noticeDay(start, loc, now) == noticeDay(*end, loc, now):
		return noticeDay(start, loc, now) + ", " + start.In(loc).Format("15:04") + " to " + end.In(loc).Format("15:04")
	default:
		return noticeMoment(start, loc, now) + " to " + noticeMoment(*end, loc, now)
	}
}

// noticeUntil is the end of a notice that is live, in words.
func noticeUntil(end *time.Time, loc *time.Location, now time.Time) string {
	if end == nil {
		return "until further notice"
	}
	return "until " + noticeMoment(*end, loc, now)
}

// noticeCovers names what n covers, by the schedule ix where it has the
// route or stop and by the bare id where it does not, and counts the targets
// past maxNoticeCovers.
func noticeCovers(n notices.Notice, ix *rider.Index) (covers []noticeCover, more int) {
	covers = make([]noticeCover, 0, min(len(n.Targets), maxNoticeCovers))
	for i, t := range n.Targets {
		if i == maxNoticeCovers {
			return covers, len(n.Targets) - maxNoticeCovers
		}
		covers = append(covers, newNoticeCover(t, ix))
	}
	return covers, 0
}

func newNoticeCover(t notices.Target, ix *rider.Index) noticeCover {
	if t.Network() {
		return noticeCover{Text: "Whole network"}
	}
	var c noticeCover
	if t.RouteID != "" {
		c.Badge = routeBadge(ix, t.RouteID)
		c.Text = c.Badge.LongName
	}
	if t.StopID != "" {
		name := "Stop " + t.StopID
		if ix != nil {
			if stop, ok := ix.StopOrStation(t.StopID); ok && stop.Name != "" {
				name = stop.Name
			}
		}
		if t.RouteID != "" {
			name = "at " + name
		}
		c.Text = name
	}
	return c
}

// targetWords names a target by its ids, as the audit log does.
func targetWords(t notices.Target) string {
	switch {
	case t.RouteID != "" && t.StopID != "":
		return "route " + t.RouteID + " at stop " + t.StopID
	case t.RouteID != "":
		return "route " + t.RouteID
	default:
		return "stop " + t.StopID
	}
}

// noticeWhy says what the feed leaves out of the posting p, and why.
func noticeWhy(p *notices.Posting, ix *rider.Index) string {
	if ix == nil {
		return "No schedule is loaded, so apps could not place this notice. It goes out again once one is."
	}
	if len(p.Gone) == 0 {
		return ""
	}
	names := make([]string, len(p.Gone))
	for i, t := range p.Gone {
		names[i] = targetWords(t)
	}
	gone := joinWords(names)
	gone = strings.ToUpper(gone[:1]) + gone[1:]
	is, comes, it := " is", "it comes", "it"
	if len(p.Gone) > 1 {
		is, comes, it = " are", "they come", "them"
	}
	if !p.InFeed() {
		return gone + is + " not in the schedule loaded now, so apps could not place this notice. It goes out again if " + comes + " back."
	}
	return gone + is + " not in the schedule loaded now, so the feed leaves " + it + " out of this notice."
}

// joinWords joins words as a sentence lists them: "a", "a and b", "a, b and c".
func joinWords(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

func newNoticeRow(p *notices.Posting, ix *rider.Index, axis noticeAxis, now time.Time) noticeRow {
	n := p.Notice
	loc := axis.loc
	row := noticeRow{
		ID:     n.ID,
		URL:    noticeEditURL(n.ID),
		Effect: notices.Label(notices.Effects, n.Effect),
		Severe: n.Effect == notices.NoService,
		Header: n.Header,
		Why:    noticeWhy(p, ix),
	}
	row.Covers, row.More = noticeCovers(n, ix)
	class := ""
	switch {
	case !p.InFeed():
		row.State, class = "Not in the feed", "held"
		row.When = noticePeriod(n.StartsAt, n.EndsAt, loc, now)
	case n.State(now) == notices.StateComing:
		row.State, class = "Coming", "coming"
		row.When = noticePeriod(n.StartsAt, n.EndsAt, loc, now)
	default:
		row.State = "Live"
		row.When = "since " + noticeMoment(n.StartsAt, loc, now) + ", " + noticeUntil(n.EndsAt, loc, now)
	}
	row.Bar = axis.bar(n, class)
	return row
}

func newEndedNoticeRow(n notices.Notice, ix *rider.Index, loc *time.Location, now time.Time) endedNoticeRow {
	row := endedNoticeRow{
		ID:         n.ID,
		Effect:     notices.Label(notices.Effects, n.Effect),
		Header:     n.Header,
		Ran:        noticePeriod(n.StartsAt, n.EndsAt, loc, now),
		How:        "Ran to its end",
		URL:        noticeEditURL(n.ID),
		AgainURL:   noticeAgainURL(n.ID),
		HistoryURL: "/admin/audit?type=notice&id=" + strconv.FormatInt(n.ID, 10),
	}
	row.Covers, row.More = noticeCovers(n, ix)
	if n.EndedAt != nil {
		row.How = noticeEndedByHand(n)
		row.At = noticeMoment(*n.EndedAt, loc, now)
	}
	return row
}

// noticeEndedByHand is how a notice an admin ended did end.
func noticeEndedByHand(n notices.Notice) string {
	if n.EndedAt.Before(n.StartsAt) {
		return "Ended before it started"
	}
	return "Ended by an admin"
}

// noticesHeadline is the Rider notices page's headline, from how many
// notices the feed is sending.
func noticesHeadline(inFeed int) string {
	switch inFeed {
	case 0:
		return "No notices are in the feed"
	case 1:
		return "1 notice is in the feed"
	default:
		return strconv.Itoa(inFeed) + " notices are in the feed"
	}
}

func noticesPageURL(page int, search string) string {
	q := url.Values{"page": {strconv.Itoa(page)}}
	if search != "" {
		q.Set("q", search)
	}
	return "/admin/notices?" + q.Encode() + "#ended"
}

// noticesPage renders the notices that have not ended on a time axis, read
// from the board the feed is served from, and one page of the ended ones.
// noticesURLAfter is the list as a write to the notice with the id sends the
// admin back to it, and writtenNotice the id it names: the page marks that
// notice's row for a moment, so the eye lands on what was just written.
func noticesURLAfter(id int64) string {
	return "/admin/notices?written=" + strconv.FormatInt(id, 10)
}

func writtenNotice(r *http.Request) int64 {
	id, err := strconv.ParseInt(r.URL.Query().Get("written"), 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func (ui *AdminUI) noticesPage(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	query := r.URL.Query()
	page := adminPageNumber(query)
	search := strings.TrimSpace(query.Get("q"))

	// A search that is refused is shown with its error, and the notices that
	// have not ended are listed as ever.
	status := http.StatusOK
	var ended []notices.Notice
	var err error
	problem := searchProblem(search)
	if problem != "" {
		status = http.StatusBadRequest
	} else if ended, err = ui.noticeStore.SearchEndedNotices(r.Context(), now, search, adminPageSize+1, adminPageOffset(page)); err != nil {
		slog.Error("rider notices: list ended notices", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	hasMore := len(ended) > adminPageSize
	if hasMore {
		ended = ended[:adminPageSize]
	}

	// The board's schedule, so a row names a target from the schedule the
	// board placed it in.
	ix := ui.notices.Schedule()
	loc := pageLocation(ix)
	axis := newNoticeAxis(now, loc)
	snap := ui.notices.Snapshot(now)
	rows := make([]noticeRow, 0, len(snap.Postings))
	inFeed := 0
	for i := range snap.Postings {
		p := &snap.Postings[i]
		if p.InFeed() {
			inFeed++
		}
		rows = append(rows, newNoticeRow(p, ix, axis, now))
	}
	endedRows := make([]endedNoticeRow, 0, len(ended))
	for _, n := range ended {
		endedRows = append(endedRows, newEndedNoticeRow(n, ix, loc, now))
	}

	ui.renderAdmin(w, r, status, "notices.html", map[string]interface{}{
		"Title":    "Rider notices",
		"Page":     "notices",
		"Headline": noticesHeadline(inFeed),
		"Timezone": loc.String(),
		"Rows":     rows,
		"Written":  writtenNotice(r),
		"Days":     axis.days(now),
		"NowLeft":  percent(axis.at(now)),
		"NowClock": now.In(loc).Format("15:04"),
		"Error":    problem,
		"Ended":    endedRows,
		"Search":   search,
		"Shown":    newPagerCount(len(endedRows), "ended notice", "ended notices"),
		"PageNum":  page,
		"HasMore":  hasMore,
		"PrevURL":  noticesPageURL(page-1, search),
		"NextURL":  noticesPageURL(page+1, search),
	})
}
