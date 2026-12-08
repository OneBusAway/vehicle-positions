package admin

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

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

// noticePrint is what the print page shows for a notice.
type noticePrint struct {
	ID     int64
	Header string
	Effect string
	// Severe marks the effect apps act on hardest, as the list does.
	Severe bool
	Period string
	// Ended is a notice that has ended, which has nothing to post.
	Ended      bool
	NoSchedule bool
	// General is set for a notice on the whole network, which prints one
	// sheet with no stop on it: the same paper serves every stop.
	General bool
	Groups  []noticePrintGroup
	// Gone says which targets the loaded schedule does not have, and so have
	// no sheet, or is "".
	Gone string
	// Capped is how many stops the page lists when the notice reaches more,
	// or 0.
	Capped int
}

// newNoticePrint lists the stops the notice n reaches in the schedule ix:
// first the stops it names, then each route it covers, one way at a time.
// gone are the targets the board found ix does not have. chosen is the stops
// the admin has picked, or nil for the notice's own choice: the stops it
// names, and none of a route's, since a detour on a route rarely reaches
// every stop of it.
func newNoticePrint(n notices.Notice, gone []notices.Target, ix *rider.Index, chosen map[string]bool, now time.Time) noticePrint {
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
	}
	p.Period = strings.ToUpper(p.Period[:1]) + p.Period[1:]
	if p.Ended {
		return p
	}
	p.General = slices.ContainsFunc(n.Targets, notices.Target.Network)
	if len(gone) > 0 {
		names := make([]string, len(gone))
		for i, t := range gone {
			names[i] = targetWords(t)
		}
		p.Gone = joinWords(names)
		is := " is not in the schedule loaded now, so it has no sheet."
		if len(gone) > 1 {
			is = " are not in the schedule loaded now, so they have no sheet."
		}
		p.Gone = strings.ToUpper(p.Gone[:1]) + p.Gone[1:] + is
	}
	if ix == nil {
		return p
	}

	covered := notices.CoverageOf(n.Targets)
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
		if stop, ok := ix.Stop(t.StopID); ok {
			add(&named, stop, true)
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
	return p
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
	ui.renderAdmin(w, r, http.StatusOK, "notice_print.html", map[string]interface{}{
		"Title": "Print for stops",
		"Page":  "notices",
		"Print": newNoticePrint(*n, gone, ui.notices.Schedule(), noticePrintChoice(r.URL.Query()), now),
	})
}
