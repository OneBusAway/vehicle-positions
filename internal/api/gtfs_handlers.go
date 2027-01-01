package api

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// GTFSCatalog serves the schedule to drivers (spec §4.3): the routes, a
// route's trips on a service date, and one trip's geometry and stop times
// with absolute times. It reads the index through a function so a refresh
// swapped in since the server started is what it serves.
type GTFSCatalog struct {
	index      func() *rider.Index
	thresholds rider.Thresholds
	now        func() time.Time
}

// NewGTFSCatalog is the driver catalog over the schedule that index returns,
// with the rider thresholds the trip answers carry.
func NewGTFSCatalog(index func() *rider.Index, thresholds rider.Thresholds) *GTFSCatalog {
	return &GTFSCatalog{index: index, thresholds: thresholds, now: time.Now}
}

// SetClock replaces the catalog's clock, which picks the service date a
// request asks for when it names none. The server never calls it: tests do,
// to ask on a day the fixture schedule runs.
func (c *GTFSCatalog) SetClock(now func() time.Time) { c.now = now }

// RegisterGTFSRoutes mounts the catalog behind the driver auth middleware.
func RegisterGTFSRoutes(mux *http.ServeMux, auth func(http.Handler) http.Handler, c *GTFSCatalog) {
	mux.Handle("GET /api/v1/gtfs/routes", auth(c.handleRoutes()))
	mux.Handle("GET /api/v1/gtfs/routes/{route_id}/trips", auth(c.handleRouteTrips()))
	mux.Handle("GET /api/v1/gtfs/trips/{trip_id}", auth(c.handleTrip()))
}

type catalogRoute struct {
	ID        string `json:"id"`
	ShortName string `json:"short_name"`
	LongName  string `json:"long_name"`
	Color     string `json:"color"`
	TextColor string `json:"text_color"`
	Type      int    `json:"type"`
}

type catalogRoutesResponse struct {
	Routes []catalogRoute `json:"routes"`
}

type catalogTripSummary struct {
	ID          string    `json:"id"`
	Headsign    string    `json:"headsign"`
	ShortName   string    `json:"short_name"`
	BlockID     string    `json:"block_id"`
	DirectionID *int      `json:"direction_id"`
	StartsAt    time.Time `json:"starts_at"`
	EndsAt      time.Time `json:"ends_at"`
	FirstStop   string    `json:"first_stop"`
	LastStop    string    `json:"last_stop"`

	// ServiceDate is the day the trip's times are on. It is the list's own
	// date, except near midnight in a list asked for with no date.
	ServiceDate string `json:"service_date"`

	// FromFrequencies is set when frequencies.txt runs the trip, as on the
	// trip itself: StartsAt and EndsAt are then the pattern's, not the times
	// of any one run, so a client does not name the trip by them.
	FromFrequencies bool `json:"from_frequencies"`
}

type catalogRouteTripsResponse struct {
	RouteID     string               `json:"route_id"`
	ServiceDate string               `json:"service_date"`
	Timezone    string               `json:"timezone"`
	Trips       []catalogTripSummary `json:"trips"`
}

type catalogTripRoute struct {
	ShortName string `json:"short_name"`
	LongName  string `json:"long_name"`
	Color     string `json:"color"`
	TextColor string `json:"text_color"`
}

type catalogShape struct {
	LengthM float64      `json:"length_m"`
	Points  [][2]float64 `json:"points"` // [lat, lon]
	// FromStops marks a shape drawn through the stops because the feed has
	// none for the trip; clients should not judge on-route against it.
	FromStops bool `json:"from_stops"`
}

type catalogStop struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Sequence    int       `json:"sequence"`
	Lat         float64   `json:"lat"`
	Lon         float64   `json:"lon"`
	AlongShapeM float64   `json:"along_shape_m"`
	ArrivalAt   time.Time `json:"arrival_at"`
	DepartureAt time.Time `json:"departure_at"`
}

type catalogThresholds struct {
	MaxShapeDistanceM float64 `json:"max_shape_distance_m"`
	ScheduleEarlyS    int     `json:"schedule_early_s"`
	ScheduleLateS     int     `json:"schedule_late_s"`
}

type catalogTripResponse struct {
	ID          string            `json:"id"`
	RouteID     string            `json:"route_id"`
	Headsign    string            `json:"headsign"`
	DirectionID *int              `json:"direction_id"`
	ServiceDate string            `json:"service_date"`
	Timezone    string            `json:"timezone"`
	Route       catalogTripRoute  `json:"route"`
	Shape       catalogShape      `json:"shape"`
	Stops       []catalogStop     `json:"stops"`
	Thresholds  catalogThresholds `json:"thresholds"`

	// FromFrequencies is set when frequencies.txt runs the trip, by headway or
	// at exact times: its stops' arrival_at and departure_at are then the
	// pattern each run follows, not the times of the run a vehicle is on.
	FromFrequencies bool `json:"from_frequencies"`
}

func (c *GTFSCatalog) handleRoutes() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ix, ok := c.currentIndex(w)
		if !ok {
			return
		}
		routes := ix.Routes()
		out := catalogRoutesResponse{Routes: make([]catalogRoute, 0, len(routes))}
		for _, rt := range routes {
			out.Routes = append(out.Routes, catalogRoute{
				ID: rt.ID, ShortName: rt.ShortName, LongName: rt.LongName,
				Color: rt.Color, TextColor: rt.TextColor, Type: rt.Type,
			})
		}
		httpx.WriteJSON(w, http.StatusOK, out)
	}
}

func (c *GTFSCatalog) handleRouteTrips() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ix, ok := c.currentIndex(w)
		if !ok {
			return
		}
		routeID := r.PathValue("route_id")
		if _, ok := ix.Route(routeID); !ok {
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "unknown route"})
			return
		}
		date := r.URL.Query().Get("date")
		if date == "" {
			now := c.now()
			runs := runsNearestNow(ix, routeID, now)
			httpx.WriteJSON(w, http.StatusOK, routeTripsResponse(ix, routeID, listDate(runs, ix.ServiceDate(now), now), runs))
			return
		}
		dayStart, ok := c.serviceDay(w, ix, date)
		if !ok {
			return
		}
		trips := ix.TripsOnRoute(routeID, date)
		runs := make([]catalogTripSummary, 0, len(trips))
		for _, trip := range trips {
			runs = append(runs, tripSummary(trip, date, dayStart))
		}
		httpx.WriteJSON(w, http.StatusOK, routeTripsResponse(ix, routeID, date, runs))
	}
}

func routeTripsResponse(ix *rider.Index, routeID, date string, runs []catalogTripSummary) catalogRouteTripsResponse {
	return catalogRouteTripsResponse{RouteID: routeID, ServiceDate: date, Timezone: ix.Timezone().String(), Trips: runs}
}

// runsNearestNow lists each of the route's trips on the service date handleTrip
// gives it when asked for none, so the run a driver reads in the list is the
// one they start. For most of the day that is every trip of the service day.
// Near midnight it is also the next day's first runs, which the day before's
// list showed a day too early or, on a service that starts that day, not at
// all. A trip that runs on neither day, which handleTrip refuses, is left out.
func runsNearestNow(ix *rider.Index, routeID string, now time.Time) []catalogTripSummary {
	trips := ix.RouteTrips(routeID)
	runs := make([]catalogTripSummary, 0, len(trips))
	for _, trip := range trips {
		date := ix.RunServiceDate(trip, now)
		dayStart, err := rider.ServiceDayStart(date, ix.Timezone())
		if err != nil || !ix.ActiveOn(trip, date) {
			continue
		}
		runs = append(runs, tripSummary(trip, date, dayStart))
	}
	slices.SortStableFunc(runs, func(a, b catalogTripSummary) int { return a.StartsAt.Compare(b.StartsAt) })
	return runs
}

// listDate is the date of a list asked for with none. It is the service date,
// until 03:00 the day before's, while one of that day's runs is still to
// finish, and then the day of the next run that is: the apps show it over the
// list, and Android starts no run that is on another day. A trip in
// frequencies.txt has only its pattern's times, so it always counts.
func listDate(runs []catalogTripSummary, serviceDate string, now time.Time) string {
	next := ""
	for _, run := range runs {
		switch {
		case !run.FromFrequencies && run.EndsAt.Before(now):
		case run.ServiceDate == serviceDate:
			return serviceDate
		case next == "":
			next = run.ServiceDate
		}
	}
	return cmp.Or(next, serviceDate)
}

// tripSummary is the trip's run on the service date that starts at dayStart.
func tripSummary(trip *rider.TripInfo, date string, dayStart time.Time) catalogTripSummary {
	first, last := trip.StopTimes[0], trip.StopTimes[len(trip.StopTimes)-1]
	return catalogTripSummary{
		ID: trip.ID, Headsign: trip.Headsign, DirectionID: directionJSON(trip.DirectionID),
		ShortName: trip.ShortName, BlockID: trip.BlockID, ServiceDate: date,
		StartsAt: dayStart.Add(first.Departure), EndsAt: dayStart.Add(last.Arrival),
		FirstStop: first.StopName, LastStop: last.StopName,
		FromFrequencies: trip.InFrequencies(),
	}
}

func (c *GTFSCatalog) handleTrip() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ix, ok := c.currentIndex(w)
		if !ok {
			return
		}
		trip, ok := ix.Trip(r.PathValue("trip_id"))
		if !ok {
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "unknown trip"})
			return
		}
		// No date named means the one this trip actually runs on, which for
		// an after-midnight departure is not always the one the 03:00 cutoff
		// derives (the same rule rider start applies). A trip in
		// frequencies.txt is dated by the window running now, which can pass
		// midnight while its one-run pattern ended that morning, or by the
		// day before's window if that ended less than RIDER_SCHEDULE_LATE ago
		// (90 minutes unless it is set) and its last run may still be out:
		// the map card asks for the trip of a vehicle on it with no date.
		date := r.URL.Query().Get("date")
		if date == "" {
			date = ix.RunServiceDate(trip, c.now())
		}
		dayStart, ok := c.serviceDay(w, ix, date)
		if !ok {
			return
		}
		if !ix.ActiveOn(trip, date) {
			httpx.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "trip not active on date"})
			return
		}
		// The zero RouteInfo is the intended answer for a trip whose
		// trips.txt row names no route the index knows; the trip is still
		// servable without route metadata.
		route, _ := ix.Route(trip.RouteID)

		points := make([][2]float64, len(trip.Shape.Points))
		for i, p := range trip.Shape.Points {
			points[i] = [2]float64{p.Lat, p.Lon}
		}
		stops := make([]catalogStop, 0, len(trip.StopTimes))
		for _, st := range trip.StopTimes {
			stops = append(stops, catalogStop{
				ID: st.StopID, Name: st.StopName, Sequence: st.Sequence,
				Lat: st.Pos.Lat, Lon: st.Pos.Lon, AlongShapeM: st.AlongShape,
				ArrivalAt: dayStart.Add(st.Arrival), DepartureAt: dayStart.Add(st.Departure),
			})
		}
		httpx.WriteJSON(w, http.StatusOK, catalogTripResponse{
			ID: trip.ID, RouteID: trip.RouteID, Headsign: trip.Headsign, DirectionID: directionJSON(trip.DirectionID),
			ServiceDate: date, Timezone: ix.Timezone().String(),
			Route: catalogTripRoute{ShortName: route.ShortName, LongName: route.LongName, Color: route.Color, TextColor: route.TextColor},
			Shape: catalogShape{LengthM: trip.Shape.Length, Points: points, FromStops: trip.ShapeFromStops},
			Stops: stops,
			Thresholds: catalogThresholds{
				MaxShapeDistanceM: c.thresholds.MaxShapeDistance,
				ScheduleEarlyS:    int(c.thresholds.ScheduleEarly.Seconds()),
				ScheduleLateS:     int(c.thresholds.ScheduleLate.Seconds()),
			},
			FromFrequencies: trip.InFrequencies(),
		})
	}
}

// checkScheduleIDs reports why a trip_id and route_id a driver sent cannot be
// published against the schedule in force: an id the schedule does not have,
// or a route that is not the trip's. Either id may be empty; tripField names
// the trip id in the caller's request, for the message. Consumers match
// vehicles on these ids, so one that is not in the static feed is a vehicle
// they drop or misplace. It runs when a trip starts; a location report must
// then carry the ids of the driver's active trip, so reports need no check of
// their own. A nil catalog, or a moment with no index loaded, checks nothing.
func (c *GTFSCatalog) checkScheduleIDs(tripField, tripID, routeID string) error {
	if c == nil {
		return nil
	}
	ix := c.index()
	if ix == nil {
		return nil
	}
	if routeID != "" {
		if _, ok := ix.Route(routeID); !ok {
			return fmt.Errorf("route_id %q is not in the GTFS schedule", routeID)
		}
	}
	if tripID != "" {
		trip, ok := ix.Trip(tripID)
		if !ok {
			return fmt.Errorf("%s %q is not in the GTFS schedule", tripField, tripID)
		}
		if routeID != "" && trip.RouteID != routeID {
			return fmt.Errorf("%s %q runs on route_id %q, not %q", tripField, tripID, trip.RouteID, routeID)
		}
	}
	return nil
}

// currentIndex answers 503 when there is no schedule to serve, which can only
// happen between a failed load and the process exiting; it is here so no
// handler dereferences a nil index.
func (c *GTFSCatalog) currentIndex(w http.ResponseWriter) (*rider.Index, bool) {
	ix := c.index()
	if ix == nil {
		httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "schedule data unavailable"})
		return nil, false
	}
	return ix, true
}

// serviceDay validates a "YYYYMMDD" date and returns the instant its service
// day starts, answering 400 for anything else. A date that matches the
// pattern but names no real day ("20261399") is malformed too.
func (c *GTFSCatalog) serviceDay(w http.ResponseWriter, ix *rider.Index, date string) (time.Time, bool) {
	if !model.ServiceDatePattern.MatchString(date) {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "date must be YYYYMMDD"})
		return time.Time{}, false
	}
	dayStart, err := rider.ServiceDayStart(date, ix.Timezone())
	if err != nil {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "date must be YYYYMMDD"})
		return time.Time{}, false
	}
	return dayStart, true
}

// directionJSON renders the index's -1 sentinel as JSON null.
func directionJSON(d int) *int {
	if d < 0 {
		return nil
	}
	return &d
}
