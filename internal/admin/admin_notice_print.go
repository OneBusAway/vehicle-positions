package admin

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// noticePrintMaxStops is how many stops the print page lists, and so the most
// sheets it draws: a long route has about a hundred stops each way.
const noticePrintMaxStops = 200

// noticePrintStop is a stop the print page offers a sheet for.
type noticePrintStop struct {
	ID   string
	Name string
	// Code is the stop's code from the schedule, the one riders see on its
	// sign, or "".
	Code string
	// Routes are the routes the notice covers at this stop.
	Routes []tripRoute
	Chosen bool
}

// noticePrintGroup is stops listed under one heading: the ones the notice
// names, or one way along a route it covers.
type noticePrintGroup struct {
	// Badge is the route's, for a route's stops.
	Badge tripRoute
	Title string
	Stops []noticePrintStop
}

// sheetEffect is how a sheet shows a notice's effect: a word short enough to
// stand on one line at the size a rider reads from a distance, an icon, and
// a tone for the rule under them. The word and the icon say it all, so a
// sheet printed in black and white loses nothing.
type sheetEffect struct {
	Word string
	Icon string
	// Tone is stop, warn or info.
	Tone string
}

// sheetEffects is each effect a notice can have as a sheet shows it.
var sheetEffects = map[string]sheetEffect{
	"NO_SERVICE":          {"No service", "block", "stop"},
	"REDUCED_SERVICE":     {"Fewer trips", "remove", "warn"},
	"SIGNIFICANT_DELAYS":  {"Delays", "schedule", "warn"},
	"DETOUR":              {"Detour", "route", "warn"},
	"ADDITIONAL_SERVICE":  {"More trips", "add", "info"},
	"MODIFIED_SERVICE":    {"Changes", "swap_vert", "warn"},
	"STOP_MOVED":          {"Stop moved", "wrong_location", "warn"},
	"ACCESSIBILITY_ISSUE": {"Access issue", "warning", "warn"},
	"OTHER_EFFECT":        {"Notice", "campaign", "info"},
	"NO_EFFECT":           {"Information", "info", "info"},
}

// The QR code on a sheet is drawn sheetQRWidthMM wide, and only while each of
// its modules is at least sheetQRModuleMM wide: a rider scans a sheet on a pole
// from about half a metre, and a code of finer modules needs a closer look.
// That allows up to version 5 (45 modules with the margin), 84 bytes.
const (
	sheetQRWidthMM  = 64
	sheetQRModuleMM = 1.4
)

// sheetQR is a sheet's QR code of the link Link, its host in words, and the
// code's drawing, which the page draws once for every sheet that has it. A
// link too long for a code a rider can scan from where they stand has no
// drawing, and the sheet gives its host alone. All are empty when there is no
// link.
type sheetQR struct {
	Link string
	Host string
	Code *qrDrawing
	// ID names the drawing on the page. Caption asks the rider to scan it,
	// and Label says what it opens to a screen reader.
	ID      string
	Caption string
	Label   string
}

// newSheetQR draws link as a sheet's code, when it makes one coarse enough.
func newSheetQR(link string) sheetQR {
	u, err := url.Parse(link)
	if link == "" || err != nil {
		return sheetQR{}
	}
	qr := sheetQR{Link: link, Host: u.Hostname()}
	if code, err := drawQR(link); err == nil && sheetQRWidthMM/float64(code.Size) >= sheetQRModuleMM {
		qr.Code = &code
	}
	return qr
}

// sheetSize is the step of the size a text of this length is set in: 1, the
// largest, up to the first limit, 2 up to the next, and so on. A line break
// counts as the rest of a line.
func sheetSize(text string, limits ...int) int {
	n := utf8.RuneCountInString(text) + 40*strings.Count(text, "\n")
	for i, limit := range limits {
		if n <= limit {
			return i + 1
		}
	}
	return len(limits) + 1
}

// sheetDay is the day t falls on as paper says it, "Mon 8 Dec", with the year
// when it is not the year now. A sheet is read for days after it is printed,
// so it never says today. The words are held together by no-break spaces, as
// are a moment's, so a date never breaks across two lines.
func sheetDay(t time.Time, loc *time.Location, now time.Time) string {
	layout := "Mon\u00a02\u00a0Jan"
	if t.In(loc).Year() != now.In(loc).Year() {
		layout += "\u00a02006"
	}
	return t.In(loc).Format(layout)
}

// sheetMoment is t as paper says it: "Mon 8 Dec 06:00".
func sheetMoment(t time.Time, loc *time.Location, now time.Time) string {
	return sheetDay(t, loc, now) + "\u00a0" + t.In(loc).Format("15:04")
}

// sheetPeriod is when a notice affects service, as its sheets say it.
func sheetPeriod(start time.Time, end *time.Time, loc *time.Location, now time.Time) string {
	switch {
	case end == nil:
		return "From " + sheetMoment(start, loc, now) + " until further notice"
	case sheetDay(start, loc, now) == sheetDay(*end, loc, now):
		return sheetDay(start, loc, now) + ", " + start.In(loc).Format("15:04") + " to " + end.In(loc).Format("15:04")
	default:
		return "From " + sheetMoment(start, loc, now) + " to " + sheetMoment(*end, loc, now)
	}
}

// sheetTakeDown tells whoever passes the stop when the sheet can go.
func sheetTakeDown(end *time.Time, loc *time.Location, now time.Time) string {
	if end == nil {
		return "Take this down when the notice ends"
	}
	return "Take this down after " + sheetMoment(*end, loc, now)
}

// noticeSheet is what each of a notice's sheets says, whatever its stop.
type noticeSheet struct {
	Effect sheetEffect
	Header string
	// HeaderSize and TextSize are the steps their text is set in, by length.
	HeaderSize  int
	Period      string
	Description string
	TextSize    int
	// Lang is the schedule's language, which the agency writes its notices
	// in, or "".
	Lang     string
	QR       sheetQR
	Agency   string
	ID       int64
	Printed  string
	TakeDown string
}

// newNoticeSheet is what the sheets of the notice n say, printed now.
func newNoticeSheet(n notices.Notice, ix *rider.Index, now time.Time) noticeSheet {
	loc := pageLocation(ix)
	sheet := noticeSheet{
		Effect:      sheetEffects[n.Effect],
		Header:      n.Header,
		Lang:        n.Language,
		HeaderSize:  sheetSize(n.Header, 40, 80),
		Period:      sheetPeriod(n.StartsAt, n.EndsAt, loc, now),
		Description: n.Description,
		TextSize:    sheetSize(n.Description, 300, 600, 900),
		QR:          newSheetQR(n.URL),
		ID:          n.ID,
		Printed:     "Printed " + sheetDay(now, loc, now),
		TakeDown:    sheetTakeDown(n.EndsAt, loc, now),
	}
	sheet.QR.ID, sheet.QR.Caption, sheet.QR.Label = "np-code", "Scan for the latest", "QR code of the notice's link"
	if ix != nil {
		sheet.Agency = ix.AgencyName()
		if sheet.Lang == "" {
			sheet.Lang = ix.Language()
		}
	}
	return sheet
}

// stopSheet is one sheet: for a stop, or with no stop, the one sheet of a
// notice on the whole network.
type stopSheet struct {
	// Notice is what every sheet of the notice says.
	Notice *noticeSheet
	StopID string
	Name   string
	Code   string
	Routes []tripRoute
	Chosen bool
	// QR is the sheet's code: the notice's own, or with no link on the
	// notice, the one of the stop's page in the rider app.
	QR *sheetQR
}

// noticePrint is what the print page shows for a notice.
type noticePrint struct {
	ID     int64
	Header string
	Effect string
	// Severe marks the effect apps act on hardest, as the list does.
	Severe           bool
	Period           string
	PrimaryLanguage  string
	PrintLanguages   []string
	SelectedLanguage string
	// Ended is a notice that has ended, which has nothing to post.
	Ended      bool
	NoSchedule bool
	// General is set for a notice on the whole network, which prints one
	// sheet with no stop on it: the same paper serves every stop.
	General bool
	Groups  []noticePrintGroup
	// Gone says which targets the loaded schedule does not have, and so have
	// no sheet, or is "". With no schedule it is "": every target is gone
	// then, and NoSchedule says so once.
	Gone string
	// Capped is how many stops the page lists when the notice reaches more,
	// or 0.
	Capped int
	// Notice is what every sheet says, and Sheets each sheet, in the list's
	// order: the general sheet first, then each listed stop's. Notice is nil
	// when the notice has ended.
	Notice *noticeSheet
	Sheets []stopSheet
	// Codes is each code the sheets show, drawn once on the page.
	Codes []*sheetQR
}

// Chosen counts the sheets chosen to print.
func (p noticePrint) Chosen() int {
	n := 0
	for _, s := range p.Sheets {
		if s.Chosen {
			n++
		}
	}
	return n
}

// newNoticePrint is the print page of the notice n as of now: what its sheets
// say and the stops it reaches in the schedule ix, each with its sheet. gone
// are the targets the board found ix does not have. chosen is the stops the
// admin has picked, or nil for the notice's own choice (listStops). stops is
// where a stop's sheet points when the notice has no link, or "".
func newNoticePrint(n notices.Notice, gone []notices.Target, ix *rider.Index, chosen map[string]bool, stops RiderStopURL, now time.Time) noticePrint {
	loc := pageLocation(ix)
	p := noticePrint{
		ID:         n.ID,
		Header:     n.Header,
		Effect:     notices.Label(notices.Effects, n.Effect),
		Severe:     n.Effect == notices.NoService,
		Period:     noticePeriod(n.StartsAt, n.EndsAt, loc, now),
		Ended:      n.Over(now),
		NoSchedule: ix == nil,
		Groups:     make([]noticePrintGroup, 0),
		Sheets:     make([]stopSheet, 0),
		Codes:      make([]*sheetQR, 0),
	}
	p.Period = strings.ToUpper(p.Period[:1]) + p.Period[1:]
	if p.Ended {
		return p
	}
	p.General = slices.ContainsFunc(n.Targets, notices.Target.Network)
	if ix != nil {
		if len(gone) > 0 {
			names := make([]string, len(gone))
			for i, t := range gone {
				names[i] = targetWords(t)
			}
			is := " is not in the schedule loaded now, so it has no sheet."
			if len(gone) > 1 {
				is = " are not in the schedule loaded now, so they have no sheet."
			}
			p.Gone = joinWords(names)
			p.Gone = strings.ToUpper(p.Gone[:1]) + p.Gone[1:] + is
		}
		p.listStops(n, gone, ix, chosen)
	}

	sheet := newNoticeSheet(n, ix, now)
	p.Notice = &sheet
	if p.General {
		p.Sheets = append(p.Sheets, stopSheet{Notice: p.Notice, Chosen: true, QR: &p.Notice.QR})
	}
	for _, g := range p.Groups {
		for _, s := range g.Stops {
			p.Sheets = append(p.Sheets, stopSheet{Notice: p.Notice, StopID: s.ID, Name: s.Name, Code: s.Code, Routes: s.Routes, Chosen: s.Chosen, QR: &p.Notice.QR})
		}
	}
	if n.URL == "" && stops != "" {
		drawStopCodes(p.Sheets, stops)
	}
	for _, s := range p.Sheets {
		if s.QR.Code != nil && !slices.Contains(p.Codes, s.QR) {
			p.Codes = append(p.Codes, s.QR)
		}
	}
	return p
}

// drawStopCodes gives each stop's sheet the code of the stop's page at stops,
// drawn on every core: a long route has a hundred stops each way, and each
// code takes about half a millisecond.
func drawStopCodes(sheets []stopSheet, stops RiderStopURL) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(sheets)) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(sheets); i = int(next.Add(1) - 1) {
				if sheets[i].StopID == "" {
					continue
				}
				qr := newSheetQR(stops.For(sheets[i].StopID))
				qr.ID, qr.Caption, qr.Label = fmt.Sprintf("np-code-%d", i), "Scan for live times", "QR code of this stop's page in the rider app"
				sheets[i].QR = &qr
			}
		})
	}
	wg.Wait()
}

// listStops lists the stops the notice n reaches in the schedule ix: first the
// stops it names, then each route it covers, one way at a time, each stop
// once. With no choice from the admin, the stops it names are chosen and
// none of a route's, since a detour on a route rarely reaches every stop of
// it.
func (p *noticePrint) listStops(n notices.Notice, gone []notices.Target, ix *rider.Index, chosen map[string]bool) {
	covered := notices.CoverageOf(notices.ExpandStationTargets(ix, n.Targets))
	listed := make(map[string]bool)
	add := func(g *noticePrintGroup, stop rider.StopInfo, named bool) {
		if listed[stop.ID] {
			return
		}
		if len(listed) == noticePrintMaxStops {
			p.Capped = noticePrintMaxStops
			return
		}
		listed[stop.ID] = true
		s := noticePrintStop{ID: stop.ID, Name: stopName(stop), Code: stop.Code, Chosen: named}
		if chosen != nil {
			s.Chosen = chosen[stop.ID]
		}
		for _, routeID := range stop.Routes {
			if covered.At(routeID, stop.ID) {
				s.Routes = append(s.Routes, routeBadge(ix, routeID))
			}
		}
		g.Stops = append(g.Stops, s)
	}
	keep := func(g noticePrintGroup) {
		if len(g.Stops) > 0 {
			p.Groups = append(p.Groups, g)
		}
	}

	named := noticePrintGroup{Title: "Named in the notice"}
	for _, t := range n.Targets {
		// A route at a stop the board found gone may name a stop that is still
		// there, but that the route no longer calls at.
		if t.StopID == "" || slices.Contains(gone, t) {
			continue
		}
		for _, target := range notices.ExpandStationTargets(ix, []notices.Target{t}) {
			if stop, ok := ix.Stop(target.StopID); ok {
				add(&named, stop, true)
			}
		}
	}
	keep(named)

	// A route that is gone has no trips, so nothing to list.
	for _, t := range n.Targets {
		if t.StopID != "" || t.RouteID == "" {
			continue
		}
		routeID := t.RouteID
		badge := routeBadge(ix, routeID)
		// Two ways to the same place, as a loop or a feed that gives some
		// trips no direction has, are one list.
		ways := make([]noticePrintGroup, 0, 2)
		for _, trip := range routeWays(ix.RouteTrips(routeID)) {
			title := "towards " + tripTowards(ix, trip)
			i := slices.IndexFunc(ways, func(g noticePrintGroup) bool { return g.Title == title })
			if i < 0 {
				ways, i = append(ways, noticePrintGroup{Badge: badge, Title: title}), len(ways)
			}
			for _, st := range trip.StopTimes {
				if stop, ok := ix.Stop(st.StopID); ok {
					add(&ways[i], stop, false)
				}
			}
		}
		for _, way := range ways {
			keep(way)
		}
		// A stop only a shorter trip calls at, in name order.
		rest := noticePrintGroup{Badge: badge, Title: "other stops"}
		for _, stop := range ix.Stops() {
			if slices.Contains(stop.Routes, routeID) {
				add(&rest, stop, false)
			}
		}
		keep(rest)
	}
}

// routeWays is the longest of a route's trips in each direction, the one that
// lists the most of its stops in the order it calls at them, by direction.
func routeWays(trips []*rider.TripInfo) []*rider.TripInfo {
	longest := make(map[int]*rider.TripInfo)
	for _, trip := range trips {
		if held, ok := longest[trip.DirectionID]; !ok || len(trip.StopTimes) > len(held.StopTimes) {
			longest[trip.DirectionID] = trip
		}
	}
	ways := make([]*rider.TripInfo, 0, len(longest))
	for _, direction := range slices.Sorted(maps.Keys(longest)) {
		ways = append(ways, longest[direction])
	}
	return ways
}

// tripTowards is where the trip goes, as a rider reads it: its headsign, or
// the name of its last stop when it has none.
func tripTowards(ix *rider.Index, trip *rider.TripInfo) string {
	if trip.Headsign != "" {
		return trip.Headsign
	}
	// The index's stops are the ones its trips call at.
	last, _ := ix.Stop(trip.StopTimes[len(trip.StopTimes)-1].StopID)
	return stopName(last)
}

// stopName is the stop's name, or for a stop the schedule leaves unnamed,
// "Stop" and its ID.
func stopName(stop rider.StopInfo) string {
	if stop.Name == "" {
		return "Stop " + stop.ID
	}
	return stop.Name
}

// noticePrintChoice is the stops picked in the page's form, or nil when the
// form has not been sent and the notice's own choice stands. The form sends
// pick=1 with them, so picking none is not taken for not picking.
func noticePrintChoice(q url.Values) map[string]bool {
	if q.Get("pick") == "" {
		return nil
	}
	chosen := make(map[string]bool)
	for _, id := range q["stop"] {
		chosen[id] = true
	}
	return chosen
}

// noticePrintPage renders a notice's sheets to print for its stops. It only
// reads, so a viewer, who may be the one taping the sheets up, can print too.
func (ui *AdminUI) noticePrintPage(w http.ResponseWriter, r *http.Request) {
	n, ok := ui.noticeByID(w, r, r.PathValue("id"), "notice print")
	if !ok {
		return
	}
	now := time.Now()
	// The board's own reading of the targets, so the page leaves out exactly
	// what the feed does.
	var gone []notices.Target
	if p, onBoard := ui.notices.Snapshot(now).Posting(n.ID); onBoard {
		gone = p.Gone
	}
	query := r.URL.Query()
	localized := *n
	languages := make([]string, 0, len(n.Translations))
	var selectedLanguage string
	for _, translation := range n.Translations {
		languages = append(languages, translation.Language)
		if strings.EqualFold(query.Get("language"), translation.Language) {
			localized.Language = translation.Language
			localized.Header, localized.Description = translation.Header, translation.Description
			selectedLanguage = translation.Language
		}
	}
	print := newNoticePrint(localized, gone, ui.notices.Schedule(), noticePrintChoice(query), ui.cfg.RiderStopURL, now)
	print.PrimaryLanguage = n.Language
	print.PrintLanguages = languages
	print.SelectedLanguage = selectedLanguage
	ui.renderAdmin(w, r, http.StatusOK, "notice_print.html", map[string]interface{}{
		"Title": "Print for stops",
		"Page":  "notices",
		"Print": print,
	})
}
