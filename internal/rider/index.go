package rider

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	gtfs "github.com/OneBusAway/go-gtfs"
)

const (
	// serviceDateLayout is the GTFS calendar date format.
	serviceDateLayout = "20060102"
	// serviceDayCutoffHour is the local hour before which "now" still belongs
	// to the previous service day, so after-midnight trips keep yesterday's
	// service date.
	serviceDayCutoffHour = 3
	// shapeDistMaxFraction is the furthest along its shape a trip's last stop
	// may sit for a unit to be believable. Slightly over 1 because rounding in
	// the feed can put the final stop a hair past the end of the shape.
	shapeDistMaxFraction = 1.05
)

// shapeDistUnits are the units feeds actually publish shape_dist_traveled in,
// as metres per unit. Recovering the unit means choosing from this list, never
// inventing a multiplier: GTFS only says the values increase along the shape,
// so any other factor would be reading meaning into an arbitrary ratio.
var shapeDistUnits = []float64{
	1,        // metres
	0.3048,   // feet
	1000,     // kilometres
	1609.344, // miles
}

// StopTimeInfo is one scheduled stop of a trip, positioned along its shape.
type StopTimeInfo struct {
	StopID     string
	StopName   string
	Sequence   int
	AlongShape float64       // metres from the start of the shape
	Arrival    time.Duration // since service-day midnight (may exceed 24h)
	Departure  time.Duration
	Pos        LatLon
	// Timepoint is whether the feed holds the trip to this stop's times.
	// The GTFS parser reads a timepoint of 1, an empty cell, or a feed with
	// no timepoint column, as yes, and 0 as no.
	Timepoint bool
}

// TripInfo is one scheduled trip with its shape geometry and stop times.
type TripInfo struct {
	ID          string
	RouteID     string
	ServiceID   string
	Headsign    string
	ShortName   string // trip_short_name, such as a train number; "" when the feed gives none
	BlockID     string // "" when the feed gives none
	DirectionID int    // 0 or 1 as in trips.txt; -1 when the feed gives none
	Shape       *ShapeGeom
	// ShapeFromStops is set when the feed gives the trip no shape and Shape
	// was drawn through its stops. Those straight lines cut every curve
	// between stops, so a vehicle on the route can be far from them.
	ShapeFromStops bool
	// FrequencyBased is set when frequencies.txt runs the trip by headway
	// (exact_times=0): its stop times are a pattern each run follows, not a
	// timetable. GTFS-RT calls such a trip UNSCHEDULED. A trip can have
	// exact_times=1 rows too, at other times of day; Run says which kind one
	// run is.
	FrequencyBased bool
	StopTimes      []StopTimeInfo // sorted by Sequence
	// frequencies is the trip's frequencies.txt rows, none for a trip run by
	// timetable.
	frequencies []gtfs.Frequency
}

// RouteInfo is one GTFS route as the driver catalog lists it. Only routes
// with at least one indexed trip are kept.
type RouteInfo struct {
	ID        string
	ShortName string
	LongName  string
	Color     string // hex without '#', as in routes.txt; may be empty
	TextColor string
	Type      int    // GTFS route_type
	SortOrder *int32 // route_sort_order, nil when the feed gives none
}

// StopInfo describes a served stop or a station containing served platforms.
type StopInfo struct {
	ID string
	// Code is the stop's stop_code, the number riders see on its sign, or ""
	// when the feed gives none.
	Code string
	Name string
	Pos  LatLon
	// Routes are the ids of the routes with an indexed trip that calls here,
	// in Routes() order.
	Routes []string
}

// IndexStats summarises a loaded index.
type IndexStats struct {
	Routes int
	Trips  int
	Shapes int
	// StopShapes counts trips with no shape in shapes.txt whose shape was
	// drawn through their stops instead.
	StopShapes int
	LoadedAt   time.Time
	CheckedAt  time.Time // most recent load or successful revalidation
	Source     string
}

// RouteShapeCoverage counts indexed trips and stop-derived shapes on a route.
type RouteShapeCoverage struct {
	RouteID    string
	Trips      int
	StopShapes int
}

// Index is an immutable snapshot of the schedule data the rider engine and
// the driver catalog need. It is safe for concurrent use; nothing in it is
// mutated after BuildIndex returns.
type Index struct {
	trips        map[string]*TripInfo
	tripIDs      []string
	routes       map[string]RouteInfo
	routeList    []RouteInfo            // Routes() order
	tripsByRoute map[string][]*TripInfo // first-departure order
	stops        map[string]StopInfo
	stations     map[string]indexedStation
	stopList     []StopInfo // Stops() order
	agencyIDs    []string
	routeAgency  map[string]string // route id to its agency's agency_id, when the feed gives one
	language     string
	agencyName   string
	services     map[string]serviceCalendar
	tz           *time.Location
	stats        IndexStats
	serviceEnd   time.Time
	// runningLateGrace is how long after its last scheduled arrival the day
	// before's run still counts as one a vehicle can be on, and how long after
	// the day before's frequencies.txt window ends a run may still leave as
	// one of its runs. It is the ScheduleLate that Verify is given, so the two
	// agree on the latest a run can be: a ride on a run later than that ends
	// off_schedule anyway. BuildIndex sets the default; see WithLateGrace.
	runningLateGrace  time.Duration
	latestServiceTime time.Duration

	// Coverage is calculated once with the schedule.
	shapeCoverage []RouteShapeCoverage
}

// serviceCalendar is the calendar of one GTFS service, with dates reduced to
// comparable YYYYMMDD keys.
type serviceCalendar struct {
	days       [7]bool // indexed by time.Weekday
	start, end int
	added      map[int]bool
	removed    map[int]bool
}

// BuildIndex indexes the trips of a parsed GTFS feed. shapes.txt is optional
// in GTFS, so a trip without a usable shape gets one drawn through its stops in
// sequence. Trips with no stop times, and shapeless trips with fewer than two
// distinct located stops, are skipped: neither can be verified against a
// schedule. The static feed is not retained. It is the feed as parseStatic
// returns it, which leaves an agency the feed gives no id without one.
func BuildIndex(static *gtfs.Static, source string, loadedAt time.Time) (*Index, error) {
	tz, err := feedTimezone(static)
	if err != nil {
		return nil, err
	}

	ix := &Index{
		trips:        make(map[string]*TripInfo, len(static.Trips)),
		routes:       make(map[string]RouteInfo),
		tripsByRoute: make(map[string][]*TripInfo),
		stops:        make(map[string]StopInfo),
		routeAgency:  make(map[string]string),
		services:     make(map[string]serviceCalendar, len(static.Services)),
		tz:           tz,
		// feedTimezone has checked there is a first agency.
		language:   strings.TrimSpace(static.Agencies[0].Language),
		agencyName: strings.TrimSpace(static.Agencies[0].Name),

		runningLateGrace: DefaultThresholds().ScheduleLate,
	}
	for i := range static.Services {
		svc := &static.Services[i]
		ix.services[svc.Id] = newServiceCalendar(svc)
	}

	shapes := make(map[string]*ShapeGeom)
	stopShapesByRoute := make(map[string]int)
	skippedShapeless, skippedNoStopTimes, stopShapes := 0, 0, 0
	for i := range static.Trips {
		trip := &static.Trips[i]
		stopTimes := ordinaryStopTimes(trip.StopTimes)
		shape := shapeFor(shapes, trip.Shape)
		fromStops := false
		if shape == nil && len(stopTimes) > 0 {
			shape = shapeFromStops(stopTimes)
			if shape == nil {
				skippedShapeless++
				continue
			}
			fromStops = true
		}
		if len(stopTimes) == 0 {
			// Verify interpolates a scheduled time at the point's position, and
			// the aggregator reports the next stop; neither has an answer for a
			// trip with no stop times.
			skippedNoStopTimes++
			continue
		}
		info := &TripInfo{
			ID:             trip.ID,
			Headsign:       trip.Headsign,
			ShortName:      trip.ShortName,
			BlockID:        trip.BlockID,
			DirectionID:    directionID(trip.DirectionId),
			Shape:          shape,
			ShapeFromStops: fromStops,
			FrequencyBased: slices.ContainsFunc(trip.Frequencies, func(f gtfs.Frequency) bool {
				return f.ExactTimes == gtfs.FrequencyBased
			}),
			StopTimes:   stopTimesAlong(stopTimes, shape, feedShapeEnd(trip.Shape), !fromStops),
			frequencies: trip.Frequencies,
		}
		if fromStops {
			stopShapes++
		}
		if trip.Route != nil {
			info.RouteID = trip.Route.Id
			ix.tripsByRoute[info.RouteID] = append(ix.tripsByRoute[info.RouteID], info)
			if fromStops {
				stopShapesByRoute[info.RouteID]++
			}
		}
		if trip.Service != nil {
			info.ServiceID = trip.Service.Id
		}
		if latest := info.latestServiceTime(); latest > ix.latestServiceTime {
			ix.latestServiceTime = latest
		}
		ix.trips[info.ID] = info
		ix.tripIDs = append(ix.tripIDs, info.ID)
	}
	if ix.latestServiceTime > maxScheduledServiceTime {
		slog.Warn("capping GTFS service time for date scans", "latest", ix.latestServiceTime, "limit", maxScheduledServiceTime)
		ix.latestServiceTime = maxScheduledServiceTime
	}
	slices.Sort(ix.tripIDs)

	for _, trips := range ix.tripsByRoute {
		slices.SortStableFunc(trips, func(a, b *TripInfo) int {
			if c := cmp.Compare(a.StopTimes[0].Departure, b.StopTimes[0].Departure); c != 0 {
				return c
			}
			return cmp.Compare(a.ID, b.ID)
		})
	}
	for i := range static.Routes {
		r := &static.Routes[i]
		if _, used := ix.tripsByRoute[r.Id]; !used {
			continue
		}
		info := RouteInfo{
			ID: r.Id, ShortName: r.ShortName, LongName: r.LongName,
			Color: r.Color, TextColor: r.TextColor, Type: int(r.Type), SortOrder: cloneInt32(r.SortOrder),
		}
		ix.routes[r.Id] = info
		ix.routeList = append(ix.routeList, info)
		if id := feedAgencyID(r.Agency); id != "" {
			ix.routeAgency[r.Id] = id
		}
	}
	slices.SortStableFunc(ix.routeList, compareRoutes)
	for _, route := range ix.routeList {
		if count := stopShapesByRoute[route.ID]; count > 0 {
			ix.shapeCoverage = append(ix.shapeCoverage, RouteShapeCoverage{
				RouteID: route.ID, Trips: len(ix.tripsByRoute[route.ID]), StopShapes: count,
			})
		}
	}
	ix.indexStops(stopCodes(static.Stops))
	ix.indexStations(static.Stops)
	for i := range static.Agencies {
		if id := feedAgencyID(&static.Agencies[i]); id != "" {
			ix.agencyIDs = append(ix.agencyIDs, id)
		}
	}

	ix.stats = IndexStats{
		Routes:     len(ix.routeList),
		Trips:      len(ix.trips),
		Shapes:     len(shapes),
		StopShapes: stopShapes,
		LoadedAt:   loadedAt,
		CheckedAt:  loadedAt,
		Source:     source,
	}
	ix.serviceEnd = ix.findScheduledServiceEnd()
	if skippedShapeless > 0 || skippedNoStopTimes > 0 {
		// A skipped trip is one no driver can pick, so this is worth an
		// operator's attention, not just a line in the INFO stream.
		slog.Warn("rider: skipped unusable GTFS trips", "source", ShownGTFSSource(source),
			"no_usable_shape", skippedShapeless, "no_stop_times", skippedNoStopTimes, "indexed", ix.stats.Trips)
	}
	return ix, nil
}

// Trip returns the indexed trip with the given ID.
func (ix *Index) Trip(id string) (*TripInfo, bool) {
	trip, ok := ix.trips[id]
	return trip, ok
}

// TripIDs returns the IDs of every indexed trip, sorted.
func (ix *Index) TripIDs() []string { return slices.Clone(ix.tripIDs) }

// Routes returns every route with an indexed trip, in display order:
// route_sort_order ascending with unsorted routes last, then short name in
// natural order ("7" before "10"), then long name.
func (ix *Index) Routes() []RouteInfo { return slices.Clone(ix.routeList) }

// Route returns the route with the given ID, if it has an indexed trip.
func (ix *Index) Route(id string) (RouteInfo, bool) {
	r, ok := ix.routes[id]
	return r, ok
}

// TripsOnRoute returns the route's trips active on the "YYYYMMDD" service
// date, ordered by first departure. The slice is the caller's to keep.
func (ix *Index) TripsOnRoute(routeID, serviceDate string) []*TripInfo {
	day, key, ok := ix.serviceDay(serviceDate)
	if !ok {
		return nil
	}
	var out []*TripInfo
	for _, trip := range ix.tripsByRoute[routeID] {
		if ix.activeOn(trip, day, key) {
			out = append(out, trip)
		}
	}
	return out
}

// RouteTrips returns every indexed trip of the route, whatever its service,
// ordered by first departure. The slice is the caller's to keep.
func (ix *Index) RouteTrips(routeID string) []*TripInfo {
	return slices.Clone(ix.tripsByRoute[routeID])
}

// indexStops gathers the stops of the indexed trips, each with its code from
// codes and the routes that call at it. A stop no indexed trip calls at is
// left out, as a route with no indexed trip is: nothing the server publishes
// can be about it.
func (ix *Index) indexStops(codes map[string]string) {
	call := func(trip *TripInfo) {
		for _, st := range trip.StopTimes {
			stop, seen := ix.stops[st.StopID]
			if !seen {
				stop = StopInfo{ID: st.StopID, Code: codes[st.StopID], Name: st.StopName, Pos: st.Pos}
			}
			if trip.RouteID != "" && !slices.Contains(stop.Routes, trip.RouteID) {
				stop.Routes = append(stop.Routes, trip.RouteID)
			}
			ix.stops[st.StopID] = stop
		}
	}
	// Route by route, so each stop's routes come out in Routes() order.
	for _, route := range ix.routeList {
		for _, trip := range ix.tripsByRoute[route.ID] {
			call(trip)
		}
	}
	for _, id := range ix.tripIDs {
		if trip := ix.trips[id]; trip.RouteID == "" {
			call(trip)
		}
	}
	ix.stopList = make([]StopInfo, 0, len(ix.stops))
	for _, stop := range ix.stops {
		ix.stopList = append(ix.stopList, stop)
	}
	slices.SortFunc(ix.stopList, func(a, b StopInfo) int {
		if c := compareNatural(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
}

// stopCodes is the stop_code of each stop that has one, by stop id.
func stopCodes(stops []gtfs.Stop) map[string]string {
	codes := make(map[string]string)
	for i := range stops {
		if code := strings.TrimSpace(stops[i].Code); code != "" {
			codes[stops[i].Id] = code
		}
	}
	return codes
}

// Stop returns the stop with the given ID, if an indexed trip calls at it.
func (ix *Index) Stop(id string) (StopInfo, bool) {
	stop, ok := ix.stops[id]
	if ok {
		stop.Routes = slices.Clone(stop.Routes)
	}
	return stop, ok
}

// Stops returns every stop an indexed trip calls at, by name in natural
// order ("Stage 7" before "Stage 10"), then by ID.
func (ix *Index) Stops() []StopInfo {
	out := make([]StopInfo, len(ix.stopList))
	for i, stop := range ix.stopList {
		stop.Routes = slices.Clone(stop.Routes)
		out[i] = stop
	}
	return out
}

// AgencyIDs returns the agency_id of each agency in agency.txt that has one,
// in the file's order. GTFS lets a feed with one agency leave it out, so this
// can be empty.
func (ix *Index) AgencyIDs() []string { return slices.Clone(ix.agencyIDs) }

// StopAgencyIDs returns the agency_id of each agency with a route that calls
// at the stop, in AgencyIDs() order. An agency the feed gives no id is left
// out, so this can be empty for a stop that has routes.
func (ix *Index) StopAgencyIDs(stopID string) []string {
	out := make([]string, 0, 1)
	for _, id := range ix.agencyIDs {
		if slices.ContainsFunc(ix.stops[stopID].Routes, func(route string) bool { return ix.routeAgency[route] == id }) {
			out = append(out, id)
		}
	}
	return out
}

// feedAgencyID is the agency_id the feed gives an agency, or "": parseStatic
// has taken off the id the parser makes up for an agency with none.
func feedAgencyID(agency *gtfs.Agency) string {
	if agency == nil {
		return ""
	}
	return agency.Id
}

// Language returns the first agency's agency_lang, a BCP 47 tag, or "" when
// the feed gives none.
func (ix *Index) Language() string { return ix.language }

// AgencyName returns the first agency's agency_name, the name riders know it
// by.
func (ix *Index) AgencyName() string { return ix.agencyName }

// Timezone returns the agency timezone of the feed.
func (ix *Index) Timezone() *time.Location { return ix.tz }

// Stats returns a summary of the index.
func (ix *Index) Stats() IndexStats { return ix.stats }

// ShapeCoverage returns the routes whose indexed trips include stop-derived
// shapes, in route-list order.
func (ix *Index) ShapeCoverage() []RouteShapeCoverage {
	return slices.Clone(ix.shapeCoverage)
}

// ActiveOn reports whether the trip runs on the given "YYYYMMDD" service date.
// Calendar exceptions override the weekly pattern.
func (ix *Index) ActiveOn(trip *TripInfo, serviceDate string) bool {
	day, key, ok := ix.serviceDay(serviceDate)
	if !ok {
		return false
	}
	return ix.activeOn(trip, day, key)
}

// serviceDay parses a "YYYYMMDD" service date as a UTC civil date and its
// calendar key so timezones that skip local midnight on DST boundaries cannot
// shift the date back a day; ok is false for anything else.
func (ix *Index) serviceDay(serviceDate string) (day time.Time, key int, ok bool) {
	day, err := time.Parse(serviceDateLayout, serviceDate)
	if err != nil {
		return time.Time{}, 0, false
	}
	return day, dateKey(day), true
}

// activeOn is ActiveOn with the service date already parsed into the day it
// names and its calendar key. TripsOnRoute asks about one date for every trip
// on the route, and parsing it once is the whole difference.
func (ix *Index) activeOn(trip *TripInfo, day time.Time, key int) bool {
	if trip == nil {
		return false
	}
	svc, ok := ix.services[trip.ServiceID]
	if !ok {
		return false
	}
	return svc.runsOn(day, key)
}

func (svc serviceCalendar) runsOn(day time.Time, key int) bool {
	if svc.removed[key] {
		return false
	}
	if svc.added[key] {
		return true
	}
	return key >= svc.start && key <= svc.end && svc.days[day.Weekday()]
}

// WithLateGrace returns a copy of the index that takes `late`, the configured
// Thresholds.ScheduleLate, as how late a run may be and still be the day
// before's, in place of the default. A negative `late` is taken as zero: the
// day before's run still counts until its last scheduled arrival. The copy
// shares the schedule with ix, which is not changed.
func (ix *Index) WithLateGrace(late time.Duration) *Index {
	with := *ix
	with.runningLateGrace = max(late, 0)
	return &with
}

// Revalidated records when the remote feed confirmed the schedule was
// unchanged. The new index shares the same schedule data with ix.
func (ix *Index) Revalidated(at time.Time) *Index {
	with := *ix
	with.stats.CheckedAt = at
	return &with
}

// ServiceDate returns the "YYYYMMDD" service date that `now` belongs to. Times
// before 03:00 in the agency timezone belong to the previous service day.
func (ix *Index) ServiceDate(now time.Time) string {
	local := now.In(ix.tz)
	if local.Hour() < serviceDayCutoffHour {
		y, m, d := local.Date()
		local = time.Date(y, m, d-1, 0, 0, 0, 0, time.UTC)
	}
	return local.Format(serviceDateLayout)
}

// ServiceDateBegins returns the instant from which ServiceDate names the
// "YYYYMMDD" serviceDate: 03:00 that day in the agency timezone.
func (ix *Index) ServiceDateBegins(serviceDate string) (time.Time, error) {
	day, _, ok := ix.serviceDay(serviceDate)
	if !ok {
		return time.Time{}, fmt.Errorf("rider: invalid service date %q", serviceDate)
	}
	return time.Date(day.Year(), day.Month(), day.Day(), serviceDayCutoffHour, 0, 0, 0, ix.tz), nil
}

// ServiceDateFor is ServiceDate narrowed to one trip: of earlier days whose runs might still be in progress, the
// calendar day, and (once its service anchor has started) the next day, the one
// the trip runs on whose run, from first departure to last arrival, is nearest
// now, with ties going to the earlier day. The 03:00 cutoff alone cannot say:
// a trip on a daily calendar runs on both days, and its run in progress at
// 00:32 is today's if it is scheduled at 00:30 but yesterday's if at 24:30,
// while one scheduled at 27:30 is still yesterday's at 03:32; on a
// spring-forward weekend, tomorrow's service day begins at 23:00 today.
//
// The day before only counts until runningLateGrace after its run's last
// arrival, whatever the hour: a weekday trip looked up on Saturday morning
// must not reach back to Friday's run, which ended a day ago. When no candidate
// day counts, the calendar day is returned; the trip does not run on it, so
// the caller refuses the start.
func (ix *Index) ServiceDateFor(trip *TripInfo, now time.Time) string {
	firstDay, calendarDay, nextDay := ix.ServiceDateRange(now, min(trip.latestServiceTime(), maxServiceDateLookback)+min(ix.runningLateGrace, maxServiceDateLookback))
	best, bestGap := "", time.Duration(0)
	for day := firstDay; !day.After(nextDay); day = day.AddDate(0, 0, 1) {
		date := day.Format(serviceDateLayout)
		if !ix.ActiveOn(trip, date) {
			continue
		}
		dayStart, err := ServiceDayStart(date, ix.tz)
		if err != nil {
			continue
		}
		if day.Equal(nextDay) && now.Before(dayStart) {
			continue
		}
		first, last := runSpan(trip, dayStart)
		if day.Before(calendarDay) && now.After(last.Add(ix.runningLateGrace)) {
			continue
		}
		if gap := runGap(first, last, now); best == "" || gap < bestGap {
			best, bestGap = date, gap
		}
	}
	if best == "" {
		return calendarDay.Format(serviceDateLayout)
	}
	return best
}

// RunServiceDate is the service date a run of trip that started at startedAt
// counts its start_time from: of earlier service days with a possible run, the calendar day, and (once
// its service anchor has started) the next day, one the trip runs on whose
// frequencies.txt window holds the start, the earlier day on a tie, or else
// ServiceDateFor's choice. ServiceDateFor goes by the trip's stop times, which
// on a trip in frequencies.txt are only the pattern of one run: a window from
// 06:00 to 26:00 runs past midnight while the pattern ends at 07:00, so a run
// started at 00:30 belongs to the day before, while on a spring-forward weekend
// Sunday's 00:00 window is already open at Saturday 23:00.
//
// A start in no window is a late run of the day before's when a window there
// ended less than runningLateGrace before it: the 24:25 run of a window to
// 24:30 that leaves at 00:31 is still that day's, as Verify judges it.
func (ix *Index) RunServiceDate(trip *TripInfo, startedAt time.Time) string {
	first, today, next := ix.ServiceDateRange(startedAt, min(trip.latestServiceTime(), maxServiceDateLookback)+min(ix.runningLateGrace, maxServiceDateLookback))
	if date, ok := ix.windowDate(trip, startedAt, first, next, next, 0); ok {
		return date
	}
	if date, ok := ix.windowDate(trip, startedAt, first, today.AddDate(0, 0, -1), next, ix.runningLateGrace); ok {
		return date
	}
	return ix.ServiceDateFor(trip, startedAt)
}

// Bound request and reporting lookbacks even when the feed publishes a
// malformed service time. Allow a further day for late runs.
const (
	maxScheduledServiceTime = 72 * time.Hour
	maxServiceDateLookback  = maxScheduledServiceTime + 24*time.Hour
)

// LatestServiceTime is the capped furthest a scheduled trip can run past its
// service-day anchor, including a frequency run near the end of its window.
func (ix *Index) LatestServiceTime() time.Duration { return ix.latestServiceTime }

func (trip *TripInfo) latestServiceTime() time.Duration {
	if trip == nil || len(trip.StopTimes) == 0 {
		return 0
	}
	last := trip.lastStopTime()
	duration := max(0, last-trip.StopTimes[0].Departure)
	for _, f := range trip.frequencies {
		last = max(last, min(f.EndTime, maxServiceDateLookback)+min(duration, maxServiceDateLookback))
	}
	return last
}

// ServiceDateRange returns UTC civil dates around at that can contain a run
// ending as late as elapsed after its service-day anchor. Always include
// yesterday and tomorrow so callers can also consider the nearest run.
func (ix *Index) ServiceDateRange(at time.Time, elapsed time.Duration) (first, today, next time.Time) {
	y, m, d := at.In(ix.tz).Date()
	today = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	first = today.AddDate(0, 0, -1)
	for {
		prev := first.AddDate(0, 0, -1)
		noon := time.Date(prev.Year(), prev.Month(), prev.Day(), 12, 0, 0, 0, ix.tz)
		if noon.Add(-12 * time.Hour).Add(min(elapsed, maxServiceDateLookback)).Before(at) {
			break
		}
		first = prev
	}
	return first, today, today.AddDate(0, 0, 1)
}

// windowDate is the first of days the trip runs on with a frequencies.txt
// window that holds startedAt, or that ended less than late before it.
// nextDay is considered only once its ServiceDayStart anchor has passed.
func (ix *Index) windowDate(trip *TripInfo, startedAt, first, last, nextDay time.Time, late time.Duration) (string, bool) {
	for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
		date := day.Format(serviceDateLayout)
		dayStart, err := ServiceDayStart(date, ix.tz)
		if err != nil || !ix.ActiveOn(trip, date) {
			continue
		}
		if day.Equal(nextDay) && startedAt.Before(dayStart) {
			continue
		}
		since := startedAt.Sub(dayStart)
		if slices.ContainsFunc(trip.frequencies, func(f gtfs.Frequency) bool {
			return f.StartTime <= since && since < f.EndTime+late
		}) {
			return date, true
		}
	}
	return "", false
}

// runSpan is the trip's run on the service day starting at dayStart, from its
// first departure to its last arrival. An indexed trip always has stop times.
func runSpan(trip *TripInfo, dayStart time.Time) (first, last time.Time) {
	return dayStart.Add(trip.StopTimes[0].Departure), dayStart.Add(trip.StopTimes[len(trip.StopTimes)-1].Arrival)
}

// runGap is how far now is from a run from first to last: zero while it runs,
// otherwise the time to its first departure or since its last arrival.
func runGap(first, last, now time.Time) time.Duration {
	switch {
	case now.Before(first):
		return first.Sub(now)
	case now.After(last):
		return now.Sub(last)
	}
	return 0
}

// ServiceDayStart returns the instant a "YYYYMMDD" service day starts: noon
// local time on that civil date minus twelve hours, which is midnight except
// on DST boundaries.
func ServiceDayStart(serviceDate string, loc *time.Location) (time.Time, error) {
	day, err := time.Parse(serviceDateLayout, serviceDate)
	if err != nil {
		return time.Time{}, fmt.Errorf("rider: invalid service date %q: %w", serviceDate, err)
	}
	noon := time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, loc)
	return noon.Add(-12 * time.Hour), nil
}

// InFrequencies reports whether frequencies.txt runs the trip, by headway or
// at exact times. Either way its stop times are the pattern each run follows,
// not the timetable of any one run.
func (t *TripInfo) InFrequencies() bool { return len(t.frequencies) > 0 }

// InWindow reports whether one of the trip's frequencies.txt windows holds at
// on a day the trip runs, including earlier service dates for overnight runs.
// It follows the same service-date rules as RunServiceDate and returns false
// for timetabled trips.
func (ix *Index) InWindow(trip *TripInfo, at time.Time) bool {
	date := ix.RunServiceDate(trip, at)
	dayStart, err := ServiceDayStart(date, ix.tz)
	if err != nil || !ix.ActiveOn(trip, date) {
		return false
	}
	since := at.Sub(dayStart)
	return slices.ContainsFunc(trip.frequencies, func(f gtfs.Frequency) bool {
		return f.StartTime <= since && since < f.EndTime
	})
}

// Frequency is one frequencies.txt row of a trip: a run every Headway from
// StartTime up to but not including EndTime, both since the start of the
// service day. ExactTimes is set for an exact_times=1 row, whose runs leave
// at those times; an exact_times=0 row runs by headway.
type Frequency struct {
	StartTime  time.Duration
	EndTime    time.Duration
	Headway    time.Duration
	ExactTimes bool
}

// Frequencies returns the trip's frequencies.txt rows by start_time, none for
// a trip run by timetable. The slice is the caller's to keep.
func (t *TripInfo) Frequencies() []Frequency {
	out := make([]Frequency, 0, len(t.frequencies))
	for _, f := range t.frequencies {
		out = append(out, Frequency{StartTime: f.StartTime, EndTime: f.EndTime, Headway: f.Headway, ExactTimes: f.ExactTimes == gtfs.ScheduleBased})
	}
	slices.SortStableFunc(out, func(a, b Frequency) int { return cmp.Compare(a.StartTime, b.StartTime) })
	return out
}

// Run describes the run of a trip in frequencies.txt that started at
// startedAt on serviceDate, as a GTFS-RT TripDescriptor names it: its
// start_time, and whether it is run by headway (UNSCHEDULED). The run
// belongs to the frequencies.txt row whose window, from start_time up to but
// not including end_time, holds its start, or to the nearest row when none
// does. In an exact_times=0 row the run keeps no timetable and its start_time
// is when it started. In an exact_times=1 row it is that row's departure
// nearest the start: GTFS-RT requires a whole number of headways after the
// row's start_time. startTime is "" for a trip run by timetable, which GTFS-RT
// leaves without one, for a run whose start is not known (the zero time) or
// whose service date is not a date, which say nothing of which row it is in,
// and for a run that started before its service day, which no GTFS time can
// express.
func (t *TripInfo) Run(serviceDate string, tz *time.Location, startedAt time.Time) (startTime string, headway bool) {
	if len(t.frequencies) == 0 {
		return "", false
	}
	dayStart, err := ServiceDayStart(serviceDate, tz)
	if err != nil || startedAt.IsZero() {
		return "", t.FrequencyBased
	}
	since := startedAt.Sub(dayStart)
	row := frequencyRow(t.frequencies, since)
	if row.ExactTimes == gtfs.ScheduleBased {
		return gtfsClock(scheduledDeparture(row, since)), false
	}
	if since < 0 {
		return "", true
	}
	return gtfsClock(since), true
}

// TimetableOrigin is the instant to add the trip's template stop times to
// for this run. Ordinary timetables count from the service-day anchor. In
// exact frequency windows the first template departure moves to the run's
// scheduled departure. Headway windows have no timetable to predict from.
func (t *TripInfo) TimetableOrigin(dayStart, startedAt time.Time) (time.Time, bool) {
	if !t.InFrequencies() {
		return dayStart, true
	}
	if startedAt.IsZero() {
		return time.Time{}, false
	}
	since := startedAt.Sub(dayStart)
	row := frequencyRow(t.frequencies, since)
	if row.ExactTimes != gtfs.ScheduleBased {
		return time.Time{}, false
	}
	return dayStart.Add(scheduledDeparture(row, since) - t.StopTimes[0].Departure), true
}

// frequencyRow is the row whose window holds since, or else the row whose
// window is nearest it. rows is never empty.
func frequencyRow(rows []gtfs.Frequency, since time.Duration) gtfs.Frequency {
	if i := slices.IndexFunc(rows, func(f gtfs.Frequency) bool {
		return f.StartTime <= since && since < f.EndTime
	}); i >= 0 {
		return rows[i]
	}
	gap := func(f gtfs.Frequency) time.Duration {
		if since < f.StartTime {
			return f.StartTime - since
		}
		return since - f.EndTime
	}
	return slices.MinFunc(rows, func(a, b gtfs.Frequency) int { return cmp.Compare(gap(a), gap(b)) })
}

// scheduledDeparture is the exact_times=1 row's departure nearest since: its
// start_time plus a whole number of headways, the last one before its
// end_time at the latest.
func scheduledDeparture(row gtfs.Frequency, since time.Duration) time.Duration {
	if row.Headway <= 0 {
		return row.StartTime
	}
	last := (row.EndTime - row.StartTime - 1) / row.Headway
	n := (since - row.StartTime + row.Headway/2) / row.Headway
	return row.StartTime + max(0, min(n, last))*row.Headway
}

// gtfsClock formats a time since the start of the service day the way GTFS
// writes one, hours going past 24 for a time after midnight.
func gtfsClock(d time.Duration) string {
	secs := int64(d / time.Second)
	return fmt.Sprintf("%02d:%02d:%02d", secs/3600, secs/60%60, secs%60)
}

// ScheduledOffsetAt returns the scheduled offset from the start of the service
// day at which the trip is `along` metres into its shape, interpolated between
// the bracketing stop times and clamped to the first and last stop.
func ScheduledOffsetAt(trip *TripInfo, along float64) time.Duration {
	if trip == nil || len(trip.StopTimes) == 0 {
		return 0
	}
	stops := trip.StopTimes
	first, last := stops[0], stops[len(stops)-1]
	if along <= first.AlongShape {
		return first.Arrival
	}
	if along >= last.AlongShape {
		return last.Arrival
	}

	for i := 1; i < len(stops); i++ {
		a, b := stops[i-1], stops[i]
		if along > b.AlongShape {
			continue
		}
		span := b.AlongShape - a.AlongShape
		if span <= 0 {
			return a.Departure
		}
		fraction := (along - a.AlongShape) / span
		return a.Departure + time.Duration(fraction*float64(b.Arrival-a.Departure))
	}
	return last.Arrival
}

// feedTimezone returns the location named by the feed's first agency.
func feedTimezone(static *gtfs.Static) (*time.Location, error) {
	if len(static.Agencies) == 0 {
		return nil, errors.New("rider: GTFS feed has no agency")
	}
	name := strings.TrimSpace(static.Agencies[0].Timezone)
	if name == "" {
		// LoadLocation reads an empty name as UTC.
		return nil, errors.New("rider: agency timezone is blank")
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("rider: agency timezone %q: %w", name, err)
	}
	return loc, nil
}

// newServiceCalendar copies a GTFS service into a comparable calendar.
func newServiceCalendar(svc *gtfs.Service) serviceCalendar {
	cal := serviceCalendar{
		start:   dateKey(svc.StartDate),
		end:     dateKey(svc.EndDate),
		added:   make(map[int]bool, len(svc.AddedDates)),
		removed: make(map[int]bool, len(svc.RemovedDates)),
	}
	cal.days[time.Monday] = svc.Monday
	cal.days[time.Tuesday] = svc.Tuesday
	cal.days[time.Wednesday] = svc.Wednesday
	cal.days[time.Thursday] = svc.Thursday
	cal.days[time.Friday] = svc.Friday
	cal.days[time.Saturday] = svc.Saturday
	cal.days[time.Sunday] = svc.Sunday
	for _, d := range svc.AddedDates {
		cal.added[dateKey(d)] = true
	}
	for _, d := range svc.RemovedDates {
		cal.removed[dateKey(d)] = true
	}
	return cal
}

// cloneInt32 copies the pointed-to value so the index does not retain the
// parser's pointer, keeping the parsed feed out of Index and Routes()'s
// result safe from a caller mutating it.
func cloneInt32(p *int32) *int32 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// dateKey reduces an instant to a comparable YYYYMMDD integer in its own
// location, so dates parsed in different zones still compare by calendar day.
// go-gtfs parses calendar dates with time.ParseInLocation; when local midnight
// is skipped by DST (leaving the instant at 23:xx the evening before), adding
// 12 hours lands back on the intended civil date.
func dateKey(t time.Time) int {
	if t.Hour() >= 12 {
		t = t.Add(12 * time.Hour)
	}
	y, m, d := t.Date()
	return y*10000 + int(m)*100 + d
}

// shapeFor returns the cached geometry of a GTFS shape, building it on first
// use. It returns nil for a missing or degenerate shape.
func shapeFor(cache map[string]*ShapeGeom, shape *gtfs.Shape) *ShapeGeom {
	if shape == nil || len(shape.Points) < 2 {
		return nil
	}
	if geom, ok := cache[shape.ID]; ok {
		return geom
	}
	points := make([]LatLon, len(shape.Points))
	for i, p := range shape.Points {
		points[i] = LatLon{Lat: p.Latitude, Lon: p.Longitude}
		if !points[i].validCoordinates() {
			return nil
		}
	}
	geom := NewShapeGeom(points)
	if geom.Length == 0 {
		return nil
	}
	cache[shape.ID] = geom
	return geom
}

// shapeFromStops draws a shape through a trip's located stops in sequence
// order, for a trip the feed gives no shape. It returns nil when fewer than
// two distinct positions remain, since a shape needs a length.
func shapeFromStops(stopTimes []gtfs.ScheduledStopTime) *ShapeGeom {
	var points []LatLon
	for _, st := range sortedBySequence(stopTimes) {
		pos, located := stopPos(st.Stop)
		if !located || (len(points) > 0 && points[len(points)-1] == pos) {
			continue
		}
		points = append(points, pos)
	}
	if len(points) < 2 {
		return nil
	}
	return NewShapeGeom(points)
}

// ordinaryStopTimes is a trip's stop times without its GTFS-Flex rows: a
// window, a location or a location group is no stop, and a row that has none
// has no stop id and no arrival time to order the trip by.
func ordinaryStopTimes(stopTimes []gtfs.ScheduledStopTime) []gtfs.ScheduledStopTime {
	if !slices.ContainsFunc(stopTimes, gtfs.ScheduledStopTime.IsFlex) {
		return stopTimes
	}
	return slices.DeleteFunc(slices.Clone(stopTimes), gtfs.ScheduledStopTime.IsFlex)
}

// sortedBySequence returns a copy of stopTimes in stop_sequence order.
func sortedBySequence(stopTimes []gtfs.ScheduledStopTime) []gtfs.ScheduledStopTime {
	sorted := slices.Clone(stopTimes)
	slices.SortStableFunc(sorted, func(a, b gtfs.ScheduledStopTime) int {
		return cmp.Compare(a.StopSequence, b.StopSequence)
	})
	return sorted
}

// stopTimesAlong positions a trip's stop times along its shape, in stop
// sequence order. shape_dist_traveled is honoured only when shapeDist is set:
// it is measured along the feed's shape, so it means nothing on a shape drawn
// through the stops. shapeEnd is the shape's own last shape_dist_traveled
// from shapes.txt, 0 when it has none.
func stopTimesAlong(stopTimes []gtfs.ScheduledStopTime, shape *ShapeGeom, shapeEnd float64, shapeDist bool) []StopTimeInfo {
	sorted := sortedBySequence(stopTimes)

	scale, useDist := shapeDistScale(sorted, shape.Length, shapeEnd)
	useDist = useDist && shapeDist
	out := make([]StopTimeInfo, 0, len(sorted))
	for i, st := range sorted {
		pos, located := stopPos(st.Stop)
		var along float64
		switch {
		case useDist:
			along = *st.ShapeDistanceTraveled * scale
		case located:
			// Hinting with the previous stop keeps repeated stops on a loop
			// from snapping back to the shape's first pass.
			var hint *float64
			if i > 0 {
				previous := out[i-1].AlongShape
				hint = &previous
			}
			along = shape.Project(pos, hint).AlongShape
		case i > 0:
			along = out[i-1].AlongShape
		}
		if !located {
			pos = shape.PointAt(along)
		}

		out = append(out, StopTimeInfo{
			StopID:     stopID(st.Stop),
			StopName:   stopName(st.Stop),
			Sequence:   st.StopSequence,
			AlongShape: along,
			Arrival:    st.ArrivalTime,
			Departure:  st.DepartureTime,
			Pos:        pos,
			Timepoint:  st.ExactTimes,
		})
	}
	return out
}

// shapeDistScale reports whether every stop time carries shape_dist_traveled
// and, if so, the factor converting those values to metres along the shape.
// Feeds publish them in kilometres, feet or miles as often as in metres. When
// shapes.txt gives the shape's own distances, shapeEnd, its last one, is the
// end of the shape and settles the unit outright; otherwise the last stop's
// value is compared with the shape length to recover it.
func shapeDistScale(stopTimes []gtfs.ScheduledStopTime, shapeLength, shapeEnd float64) (float64, bool) {
	if len(stopTimes) == 0 {
		return 0, false
	}
	last := 0.0
	for _, st := range stopTimes {
		if st.ShapeDistanceTraveled == nil {
			return 0, false
		}
		distance := *st.ShapeDistanceTraveled
		if distance < last || math.IsNaN(distance) || math.IsInf(distance, 0) {
			return 0, false
		}
		last = distance
	}
	if last <= 0 {
		// With only zero distances, project the stops onto the shape.
		return 0, false
	}
	if shapeLength <= 0 {
		return 1, true
	}
	if unit, ok := shapeEndUnit(shapeEnd, shapeLength); ok && last*unit <= shapeLength*shapeDistMaxFraction {
		return unit, true
	}
	// The last stop's distance over the shape length gives the unit only if the
	// stop is also the end of the shape, and GTFS does not require that: a trip
	// whose last stop sits at 500 m of a 1000 m shape is not a feed publishing
	// half-metres. So test each real unit against the ratio and keep the one
	// putting the last stop furthest along without running off the end — the
	// unit that explains the values with the least left over.
	ratio := last / shapeLength
	best, bestFraction := 0.0, 0.0
	for _, unit := range shapeDistUnits {
		fraction := ratio * unit
		if fraction > bestFraction && fraction <= shapeDistMaxFraction {
			best, bestFraction = unit, fraction
		}
	}
	if best == 0 {
		// No unit places the last stop on the shape at all, so the column says
		// nothing this index can use. Projecting the stops is the better answer.
		return 0, false
	}
	return best, true
}

// shapeEndUnit returns the unit in which shapeEnd, the shape's last
// shape_dist_traveled, measures the shape's length. Unlike the last stop, which
// a short-turn trip leaves partway along a shared shape, it is the end of the
// shape, so only the true unit fits. It reports false when shapes.txt gave no
// distances or none of the units fits.
func shapeEndUnit(shapeEnd, shapeLength float64) (float64, bool) {
	if shapeEnd <= 0 {
		return 0, false
	}
	for _, unit := range shapeDistUnits {
		fraction := shapeEnd * unit / shapeLength
		if fraction >= 1/shapeDistMaxFraction && fraction <= shapeDistMaxFraction {
			return unit, true
		}
	}
	return 0, false
}

// feedShapeEnd is the shape_dist_traveled shapes.txt gives the last point of
// shape, or 0 when it gives none.
func feedShapeEnd(shape *gtfs.Shape) float64 {
	if shape == nil || len(shape.Points) == 0 {
		return 0
	}
	if d := shape.Points[len(shape.Points)-1].Distance; d != nil {
		return *d
	}
	return 0
}

// stopPos returns a stop's coordinates if they fall within latitude and longitude bounds.
func stopPos(stop *gtfs.Stop) (LatLon, bool) {
	if stop == nil || stop.Latitude == nil || stop.Longitude == nil {
		return LatLon{}, false
	}
	pos := LatLon{Lat: *stop.Latitude, Lon: *stop.Longitude}
	return pos, pos.validCoordinates()
}

func stopID(stop *gtfs.Stop) string {
	if stop == nil {
		return ""
	}
	return stop.Id
}

// stopName returns the display name of a stop, if it has any.
func stopName(stop *gtfs.Stop) string {
	if stop == nil {
		return ""
	}
	return stop.Name
}

// directionID maps the parser's tri-state direction onto trips.txt's 0/1,
// with -1 standing for a direction the feed did not give.
func directionID(d gtfs.DirectionID) int {
	switch d {
	case gtfs.DirectionID_False:
		return 0
	case gtfs.DirectionID_True:
		return 1
	default:
		return -1
	}
}

// compareRoutes orders routes for display: route_sort_order first (routes
// without one after every route with one), then short name in natural
// order, then long name.
func compareRoutes(a, b RouteInfo) int {
	switch {
	case a.SortOrder != nil && b.SortOrder != nil:
		if c := cmp.Compare(*a.SortOrder, *b.SortOrder); c != 0 {
			return c
		}
	case a.SortOrder != nil:
		return -1
	case b.SortOrder != nil:
		return 1
	}
	if c := compareNatural(a.ShortName, b.ShortName); c != 0 {
		return c
	}
	return cmp.Compare(a.LongName, b.LongName)
}

// compareNatural compares two names so that a leading number sorts
// numerically: "7" < "10" < "10A" < "A".
func compareNatural(a, b string) int {
	an, arest, aok := leadingNumber(a)
	bn, brest, bok := leadingNumber(b)
	switch {
	case aok && bok:
		if c := cmp.Compare(an, bn); c != 0 {
			return c
		}
		return cmp.Compare(arest, brest)
	case aok:
		return -1
	case bok:
		return 1
	}
	return cmp.Compare(a, b)
}

// leadingNumber splits a leading run of ASCII digits off s.
func leadingNumber(s string) (n int, rest string, ok bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, s, false
	}
	n, err := strconv.Atoi(s[:i])
	if err != nil {
		return 0, s, false
	}
	return n, s[i:], true
}
