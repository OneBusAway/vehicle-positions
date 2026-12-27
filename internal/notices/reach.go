package notices

import (
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// ReachDays is how many days ahead the trips a notice reaches are counted. A
// notice that runs longer is counted for these days, and says so.
const ReachDays = 7

// Reach is what a notice touches in the schedule: the page says it before
// the notice is published, so a wrong target shows as a wrong count.
type Reach struct {
	// Routes and Stops are the routes and stops riders are told about: a
	// covered route with every stop it calls at, and a covered stop with
	// the routes that call there.
	Routes int
	Stops  int
	// Trips is the scheduled trips that pass a target during the window,
	// each run on each day counted once. A trip run by headway is left out,
	// since the schedule does not say how many times it runs, and Headway
	// is set when any was.
	Trips   int
	Headway bool
	// From and Until are the window counted: from the later of now and the
	// start, until the end. With no end it is one day, and Open is set.
	// With an end more than ReachDays ahead it stops there, and Capped is
	// set.
	From   time.Time
	Until  time.Time
	Open   bool
	Capped bool
}

// Coverage is what a notice's targets cover: the whole network, a route
// whatever the stop, a stop whatever the route, or a stop for one route. The
// reach counts with it, and the print page names the routes on a stop's
// sheet with it, so the two cannot disagree.
type Coverage struct {
	network bool
	routes  map[string]bool
	stops   map[string]bool
	pairs   map[Target]bool
}

// CoverageOf is what targets cover.
func CoverageOf(targets []Target) Coverage {
	c := Coverage{routes: map[string]bool{}, stops: map[string]bool{}, pairs: map[Target]bool{}}
	for _, t := range targets {
		switch {
		case t.Network():
			c.network = true
		case t.StopID == "":
			c.routes[t.RouteID] = true
		case t.RouteID == "":
			c.stops[t.StopID] = true
		default:
			c.pairs[t] = true
		}
	}
	return c
}

// Route reports whether the route is covered wherever it runs.
func (c Coverage) Route(routeID string) bool { return c.network || c.routes[routeID] }

// At reports whether the route is covered where it calls at the stop.
func (c Coverage) At(routeID, stopID string) bool {
	return c.Route(routeID) || c.stops[stopID] || c.pairs[Target{RouteID: routeID, StopID: stopID}]
}

// CountReach counts what the draft d reaches in the schedule ix as of now. A
// target the schedule lacks reaches nothing. It expects a draft that names
// what it covers, as Validate leaves one.
func CountReach(ix *rider.Index, d Draft, now time.Time) Reach {
	r := Reach{From: d.StartsAt}
	if now.After(r.From) {
		r.From = now
	}
	switch {
	case d.EndsAt == nil:
		r.Until, r.Open = r.From.Add(24*time.Hour), true
	case d.EndsAt.After(r.From.AddDate(0, 0, ReachDays)):
		r.Until, r.Capped = r.From.AddDate(0, 0, ReachDays), true
	default:
		r.Until = *d.EndsAt
	}
	if ix == nil {
		return r
	}

	covered := CoverageOf(ExpandStationTargets(ix, d.Targets))
	toldRoutes, toldStops := map[string]bool{}, map[string]bool{}
	for _, stop := range ix.Stops() {
		for _, routeID := range stop.Routes {
			if covered.At(routeID, stop.ID) {
				toldRoutes[routeID], toldStops[stop.ID] = true, true
			}
		}
	}
	for _, route := range ix.Routes() {
		if covered.Route(route.ID) {
			toldRoutes[route.ID] = true
		}
	}
	r.Routes, r.Stops = len(toldRoutes), len(toldStops)

	// A trip belongs to the service day it starts on and can run past
	// midnight, so the day before the window opens is looked at too. A window
	// that ends before it opens has no day in it. A service day's times are
	// counted from twelve hours before its noon, as GTFS has them, which is
	// midnight except on the days the clocks change.
	loc := ix.Timezone()
	year, month, day := r.From.In(loc).Date()
	first := time.Date(year, month, day-1, 0, 0, 0, 0, time.UTC)
	var days []string
	var begins []time.Time
	for noon := time.Date(first.Year(), first.Month(), first.Day(), 12, 0, 0, 0, loc); ; noon = noon.AddDate(0, 0, 1) {
		begin := noon.Add(-12 * time.Hour)
		if begin.After(r.Until) {
			break
		}
		days, begins = append(days, noon.Format("20060102")), append(begins, begin)
	}
	for _, id := range ix.TripIDs() {
		trip, ok := ix.Trip(id)
		if !ok || len(trip.StopTimes) == 0 {
			continue
		}
		whole := covered.Route(trip.RouteID)
		if !whole && !callsAtCovered(trip, covered) {
			continue
		}
		frequencies := trip.Frequencies()
		for i, day := range days {
			if !ix.ActiveOn(trip, day) {
				continue
			}
			if len(frequencies) == 0 {
				if passesDuring(trip, begins[i], r.From, r.Until, whole, covered) {
					r.Trips++
				}
				continue
			}
			origin := begins[i].Add(-trip.StopTimes[0].Departure)
			for _, row := range frequencies {
				if row.ExactTimes && row.Headway > 0 {
					for at := row.StartTime; at < row.EndTime; at += row.Headway {
						if passesDuring(trip, origin.Add(at), r.From, r.Until, whole, covered) {
							r.Trips++
						}
					}
				} else if frequencyPassesDuring(trip, origin.Add(row.StartTime), origin.Add(row.EndTime), r.From, r.Until, whole, covered) {
					r.Headway = true
				}
			}
		}
	}
	return r
}

// callsAtCovered reports whether the trip calls at a covered stop.
func callsAtCovered(trip *rider.TripInfo, covered Coverage) bool {
	for _, st := range trip.StopTimes {
		if covered.At(trip.RouteID, st.StopID) {
			return true
		}
	}
	return false
}

// passesDuring reports whether the trip, run on the service day that begins
// at begin, passes what is covered between from and until: anywhere on its
// run when its whole route is covered, and at a covered stop otherwise.
func passesDuring(trip *rider.TripInfo, begin, from, until time.Time, whole bool, covered Coverage) bool {
	during := func(at time.Duration) bool {
		t := begin.Add(at)
		return !t.Before(from) && t.Before(until)
	}
	if whole {
		starts, ends := begin.Add(trip.StopTimes[0].Departure), begin.Add(trip.StopTimes[len(trip.StopTimes)-1].Arrival)
		return starts.Before(until) && !ends.Before(from)
	}
	for _, st := range trip.StopTimes {
		if covered.At(trip.RouteID, st.StopID) && during(st.Arrival) {
			return true
		}
	}
	return false
}

// The first departure may be anywhere in the half-open headway window.
// Move that window along the trip to the stop or route the notice covers.
func frequencyPassesDuring(trip *rider.TripInfo, first, end, from, until time.Time, whole bool, covered Coverage) bool {
	intersects := func(startOffset, endOffset time.Duration) bool {
		return first.Add(startOffset).Before(until) && from.Before(end.Add(endOffset))
	}
	if whole {
		return intersects(trip.StopTimes[0].Departure, trip.StopTimes[len(trip.StopTimes)-1].Arrival)
	}
	for _, st := range trip.StopTimes {
		if covered.At(trip.RouteID, st.StopID) && intersects(st.Arrival, st.Departure) {
			return true
		}
	}
	return false
}
