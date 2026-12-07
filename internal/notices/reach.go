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

	// What is covered: every route and stop, a route whatever the stop, a
	// stop whatever the route, or a stop for one route.
	network := false
	routes, stops, pairs := map[string]bool{}, map[string]bool{}, map[Target]bool{}
	for _, t := range d.Targets {
		switch {
		case t.Network():
			network = true
		case t.StopID == "":
			routes[t.RouteID] = true
		case t.RouteID == "":
			stops[t.StopID] = true
		default:
			pairs[t] = true
		}
	}

	toldRoutes, toldStops := map[string]bool{}, map[string]bool{}
	for _, stop := range ix.Stops() {
		for _, routeID := range stop.Routes {
			if network || routes[routeID] || stops[stop.ID] || pairs[Target{RouteID: routeID, StopID: stop.ID}] {
				toldRoutes[routeID], toldStops[stop.ID] = true, true
			}
		}
	}
	for _, route := range ix.Routes() {
		if network || routes[route.ID] {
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
	first := r.From.In(loc).AddDate(0, 0, -1)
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
		whole := network || routes[trip.RouteID]
		if !whole && !callsAtCovered(trip, stops, pairs) {
			continue
		}
		for i, day := range days {
			if !ix.ActiveOn(trip, day) || !passesDuring(trip, begins[i], r.From, r.Until, whole, stops, pairs) {
				continue
			}
			if trip.InFrequencies() {
				r.Headway = true
				continue
			}
			r.Trips++
		}
	}
	return r
}

// callsAtCovered reports whether the trip calls at a covered stop.
func callsAtCovered(trip *rider.TripInfo, stops map[string]bool, pairs map[Target]bool) bool {
	for _, st := range trip.StopTimes {
		if stops[st.StopID] || pairs[Target{RouteID: trip.RouteID, StopID: st.StopID}] {
			return true
		}
	}
	return false
}

// passesDuring reports whether the trip, run on the service day that begins
// at begin, passes what is covered between from and until: anywhere on its
// run when its whole route is covered, and at a covered stop otherwise.
func passesDuring(trip *rider.TripInfo, begin, from, until time.Time, whole bool, stops map[string]bool, pairs map[Target]bool) bool {
	during := func(at time.Duration) bool {
		t := begin.Add(at)
		return !t.Before(from) && t.Before(until)
	}
	if whole {
		starts, ends := begin.Add(trip.StopTimes[0].Departure), begin.Add(trip.StopTimes[len(trip.StopTimes)-1].Arrival)
		return starts.Before(until) && !ends.Before(from)
	}
	for _, st := range trip.StopTimes {
		if (stops[st.StopID] || pairs[Target{RouteID: trip.RouteID, StopID: st.StopID}]) && during(st.Arrival) {
			return true
		}
	}
	return false
}
