package admin

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// defaultTrailColor is the trail's colour when the schedule gives the route
// none: the admin pages' own green.
const defaultTrailColor = "#3B6939"

// gtfsColorPattern is a GTFS route_color or route_text_color: six hex digits
// and no '#'.
var gtfsColorPattern = regexp.MustCompile(`^[0-9A-Fa-f]{6}$`)

// tripDetail is the page for one driver trip.
type tripDetail struct {
	ID           int64
	VehicleID    string
	VehicleLabel string
	DriverName   string
	// DriverURL is the driver's page of Analytics on the day this trip
	// counts in, and empty for a trip that is no run of the schedule's.
	DriverURL  string
	Route      tripRoute
	GtfsTripID string
	Headsign   string
	BlockID    string
	// RouteLine names where the trip goes, from the route's long name and
	// the trip's headsign: "Thika Road to Roysambu". Empty with neither.
	RouteLine  string
	StartClock string
	StartDay   string
	// EndClock and EndDay are empty while the trip is running.
	EndClock string
	EndDay   string
	Status   string
	Active   bool
	Duration string
	Reports  int
	// TrailTruncated is true when the trip has more location reports than
	// Trails reads of one trip, and the server-rendered summaries reflect only
	// the ones it read.
	TrailTruncated bool
	FirstReport    string
	LastReport     string
	// Timezone is the clock every time on the page is on: the agency's when
	// the schedule is loaded, else UTC.
	Timezone string
	// Timetable is set when the stops have scheduled times to compare with,
	// and Summary is then the trip's row as the Reports page shows it.
	Timetable bool
	Summary   reportTripRow
	// LastStop is how the trip stood against the timetable at the last
	// stop it passed, for the header; nil when no stop has been judged.
	LastStop *reportDeviation
	// StopsOnTime is the stat strip's count, "2 of 4 passed", and
	// StopsSummary the sentence above the stops; both empty with no
	// timetable.
	StopsOnTime  string
	StopsSummary string
	// Note says why the page has no stops, or no timetable for them.
	Note  string
	Stops []tripStopRow
	// Expected is set when a stop ahead has a predicted arrival.
	Expected    bool
	Gaps        []tripGap
	Alerts      []tripAlertRow
	AlertsError bool
	CSV         []tripCSVPart
	Map         tripMap

	GapAfter    string
	OnTimeEarly string
	OnTimeLate  string
	FixWindow   string

	// clock is what a predicted arrival is shown with; nil unless the
	// trip has a timetable.
	clock *tripClock
}

// tripClock is how a trip page shows a time against its timetable: on loc,
// "next day" after day, and judged with settings.
type tripClock struct {
	loc      *time.Location
	day      time.Time
	settings reporting.ReportSettings
}

// tripRoute is the route badge: the route's short name, or its long name, or
// its id, in the route's colours when the schedule gives them.
type tripRoute struct {
	ID        string
	Name      string
	LongName  string
	Color     string
	TextColor string
}

// tripStopRow is one scheduled stop of the trip.
type tripStopRow struct {
	Sequence int
	Name     string
	// Scheduled is the time the stop is judged against, departure but for
	// the last stop's arrival; "" when there is no timetable.
	Scheduled string
	// Passed is when the vehicle left the stop, or reached the last one; ""
	// when that is not known. PassedAt is the same moment in unix seconds,
	// which the replay's timeline places the stop by, and zero with it.
	Passed    string
	PassedAt  int64
	Deviation reportDeviation
	// Ahead is a stop a running trip has not got to yet.
	Ahead bool
	// Expected is when the vehicle of a running trip is predicted to reach
	// a stop ahead, to the second, and ExpectedDelay how that compares with
	// the stop's scheduled arrival. "" when nothing is predicted for it.
	Expected      string
	ExpectedDelay reportDeviation
	// Timed is whether the Reports page counts the stop: a timepoint, or any
	// stop when the schedule marks none.
	Timed bool
}

// tripGap is a stretch longer than the staleness threshold with no report.
type tripGap struct {
	From   string
	To     string
	Length string
	// Index is the report before the gap, for the slider to go to.
	Index int
}

type tripAlertRow struct {
	Title   string
	Raised  string
	Cleared string
	Lasted  string
}

// tripCSVPart is a link to download some of the trip's reports.
type tripCSVPart struct {
	URL   string
	Label string
}

// tripMap is what the page's script draws the map from. The trail itself
// comes from TrailURL, so an active trip's page can fetch it again.
type tripMap struct {
	TrailURL   string        `json:"trail_url"`
	Color      string        `json:"color"`
	GapSeconds float64       `json:"gap_seconds"`
	Timezone   string        `json:"timezone"`
	Active     bool          `json:"active"`
	Shape      [][2]float64  `json:"shape"`
	Stops      []tripMapStop `json:"stops"`
}

type tripMapStop struct {
	Name string  `json:"name"`
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
}

// tripDetailPage renders one driver trip: who drove it and when, its trail
// over the trip's shape, when it passed each stop against the timetable, the
// gaps in its reports, recorded alerts on completed trips and download links.
//
// A trip with more than one page of reports is worked out from the trail the
// Trips list and Analytics read, so that the stops it passed after the first
// page count too. Its reports are counted before that trail is read, so that
// one that comes in between is not taken for one the trail left out.
func (ui *AdminUI) tripDetailPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	trip, err := ui.tripTrails.GetTripSummary(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrTripNotFound) {
			http.NotFound(w, r)
			return
		}
		slog.Error("trip page: get trip", "trip_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	page, err := ui.tripTrails.ListTripLocationPage(r.Context(), id, nil, api.MaxHistoryLimit)
	if err != nil {
		slog.Error("trip page: list trip locations", "trip_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	points := page.Points
	var counts []store.TripTimestampCount
	if page.HasMore {
		counts, err = ui.tripTrails.ListTripLocationTimestampCounts(r.Context(), id)
		if err != nil {
			slog.Error("trip page: list trip location timestamp counts", "trip_id", id, "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		trails, err := ui.reports.Trails(r.Context(), []int64{id})
		if err != nil {
			slog.Error("trip page: read the trail", "trip_id", id, "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		points = trails[id]
	}

	ix := ui.reports.Index()
	now := time.Now()
	detail := newTripDetail(*trip, points, ix, ui.reports.Settings(), ui.cfg.StalenessThreshold, now)
	if page.HasMore {
		total := 0
		for _, c := range counts {
			total += c.Count
		}
		detail.TrailTruncated = total > len(points)
		loc := time.UTC
		if ix != nil {
			loc = ix.Timezone()
		}
		detail.CSV = tripCSVPartsFromCounts(trip.ID, counts, loc)
	}
	detail.expect(ui.predictedArrivals(*trip))
	if trip.EndTime != nil {
		alerts, err := ui.tripAlerts.ListTripAlerts(r.Context(), id, trip.StartTime, *trip.EndTime)
		if err != nil {
			slog.Error("trip page: list recorded alerts", "trip_id", id, "error", err)
			detail.AlertsError = true
		} else {
			detail.Alerts = newTripAlertRows(alerts, pageLocation(ix), now)
		}
	}
	ui.renderAdmin(w, r, http.StatusOK, "trip_detail.html", map[string]interface{}{
		"Title":   "Trip " + strconv.FormatInt(id, 10),
		"Page":    "trips",
		"Trip":    detail,
		"MapFile": ui.mapFile,
	})
}

func newTripAlertRows(alerts []store.RaisedAlert, loc *time.Location, now time.Time) []tripAlertRow {
	clock := func(at time.Time) string {
		return formatDay(at, loc, now) + " " + at.In(loc).Format("15:04:05")
	}
	rows := make([]tripAlertRow, 0, len(alerts))
	for _, alert := range alerts {
		title, _ := alertKindTitle(alert.Kind)
		row := tripAlertRow{Title: cmp.Or(title, alert.Kind), Raised: clock(alert.RaisedAt)}
		if alert.ClearedAt != nil {
			row.Cleared = clock(*alert.ClearedAt)
			row.Lasted = formatClearTime(alert.ClearedAt.Sub(alert.RaisedAt))
		}
		rows = append(rows, row)
	}
	return rows
}

// newTripDetail is the page for trip, whose reports are points in the order
// driven, judged against ix as the Reports page judges it with s. ix is nil
// when no schedule is loaded. A gap is a stretch of more than gapAfter with no
// report.
func newTripDetail(trip model.TripSummary, points []model.LocationPoint, ix *rider.Index, s reporting.ReportSettings, gapAfter time.Duration, now time.Time) tripDetail {
	loc := time.UTC
	if ix != nil {
		loc = ix.Timezone()
	}
	d := tripDetail{
		ID:           trip.ID,
		VehicleID:    trip.VehicleID,
		VehicleLabel: cmp.Or(trip.VehicleLabel, trip.VehicleID),
		DriverName:   trip.DriverName,
		Route:        routeBadge(ix, trip.RouteID),
		GtfsTripID:   trip.GtfsTripID,
		RouteLine:    routeBadge(ix, trip.RouteID).LongName,
		StartClock:   trip.StartTime.In(loc).Format("15:04"),
		StartDay:     formatDay(trip.StartTime, loc, now),
		Status:       trip.Status,
		Active:       trip.Status == "active",
		Reports:      len(points),
		Timezone:     loc.String(),
		Stops:        make([]tripStopRow, 0),
		Gaps:         tripGaps(points, gapAfter, loc),
		CSV:          tripCSVParts(trip.ID, points, loc),
		Map: tripMap{
			TrailURL:   "/api/v1/admin/trips/" + strconv.FormatInt(trip.ID, 10) + "/locations",
			Color:      defaultTrailColor,
			GapSeconds: gapAfter.Seconds(),
			Timezone:   loc.String(),
			Active:     trip.Status == "active",
			Shape:      make([][2]float64, 0),
			Stops:      make([]tripMapStop, 0),
		},
		GapAfter:    humanizeDuration(gapAfter),
		OnTimeEarly: humanizeDuration(s.OnTimeEarly),
		OnTimeLate:  humanizeDuration(s.OnTimeLate),
		FixWindow:   humanizeDuration(reporting.ReportFixWindow),
	}
	if d.Route.Color != "" {
		d.Map.Color = d.Route.Color
	}
	if trip.EndTime != nil {
		d.EndClock = trip.EndTime.In(loc).Format("15:04")
		d.EndDay = formatDay(*trip.EndTime, loc, now)
		d.Duration = formatMinutes(trip.EndTime.Sub(trip.StartTime))
	} else {
		d.Duration = formatMinutes(now.Sub(trip.StartTime)) + " so far"
	}
	if len(points) > 0 {
		d.FirstReport = reportClock(points[0], loc)
		d.LastReport = reportClock(points[len(points)-1], loc)
	}

	if ix == nil {
		if trip.GtfsTripID != "" {
			d.Note = "The GTFS schedule is not loaded, so the trip's stops can't be shown."
		}
		return d
	}
	if trip.GtfsTripID == "" {
		return d
	}
	info, ok := ix.Trip(trip.GtfsTripID)
	if !ok {
		d.Note = fmt.Sprintf("Trip %s is not in the GTFS schedule now loaded, so its stops can't be shown.", trip.GtfsTripID)
		return d
	}
	d.Headsign, d.BlockID = info.Headsign, info.BlockID
	date, hasRun := tracking.RunServiceDate(ix, info, trip.StartTime)
	if hasRun {
		// RunServiceDate writes the date in the layout it is parsed with here.
		day, _ := time.Parse(model.GtfsDateLayout, date)
		d.DriverURL = driverReportQuery{Date: day.Format(reporting.ReportDateLayout), Days: 1}.driverURL(trip.UserID)
	}
	switch {
	case d.RouteLine != "" && d.Headsign != "":
		d.RouteLine += " to " + d.Headsign
	case d.Headsign != "":
		d.RouteLine = "To " + d.Headsign
	}
	for _, stop := range info.StopTimes {
		d.Map.Stops = append(d.Map.Stops, tripMapStop{Name: stop.StopName, Lat: stop.Pos.Lat, Lon: stop.Pos.Lon})
	}
	// A shape drawn through the stops cuts every corner, so it is left off
	// the map rather than drawn as the way the trip goes.
	var fixes []reporting.PlacedFix
	reached := math.Inf(1)
	if !info.ShapeFromStops {
		for _, p := range info.Shape.Points {
			d.Map.Shape = append(d.Map.Shape, [2]float64{p.Lat, p.Lon})
		}
		fixes = reporting.PlaceFixes(info, points, s.MaxShapeDistance)
		// A running trip has not got past the furthest it has been placed,
		// so a stop beyond that is still ahead of it, not unknown.
		if d.Active {
			reached = 0
			for _, f := range fixes {
				reached = math.Max(reached, f.Along)
			}
		}
	}

	y, m, dd := trip.StartTime.In(loc).Date()
	startDay := time.Date(y, m, dd, 0, 0, 0, 0, time.UTC)
	if !hasRun {
		d.Note = fmt.Sprintf("No run of trip %s is scheduled within %s of this trip's start, so it has no timetable to compare with: the stops show when the vehicle passed them.", trip.GtfsTripID, humanizeDuration(tracking.MaxRunGap))
		d.Stops = tripStopRows(info, fixes, reached, nil, loc, startDay)
		return d
	}
	// Keep the service date for display and shift the stop-time origin for
	// exact frequency departures, as the live trip locator does.
	dayStart, _ := rider.ServiceDayStart(date, loc)
	day, _ := time.Parse(model.GtfsDateLayout, date)
	origin, scheduled := info.TimetableOrigin(dayStart, trip.StartTime)
	if !scheduled {
		d.Note = fmt.Sprintf("Trip %s runs from the GTFS frequencies, so it has no timetable to compare with: the stops show when the vehicle passed them.", trip.GtfsTripID)
		d.Stops = tripStopRows(info, fixes, reached, nil, loc, startDay)
		return d
	}

	tr := reporting.NewTripReport(info, origin, []model.TripSummary{trip})
	tr.SetEvaluation(reporting.EvaluateRuns(info, origin, [][]model.LocationPoint{points}, s))
	rep := &reporting.ServiceReport{
		OnTimeEarlyS: int(s.OnTimeEarly / time.Second),
		OnTimeLateS:  int(s.OnTimeLate / time.Second),
		Location:     loc,
	}
	d.Timetable = true
	d.clock = &tripClock{loc: loc, day: day, settings: s}
	d.Summary = newReportTripRow(rep, tr, day)
	d.Stops = tripStopRows(info, fixes, reached, &tripTimetable{origin: origin, settings: s}, loc, day)
	d.summarizeStops(tr)
	if info.ShapeFromStops {
		d.Note = fmt.Sprintf("Trip %s has no shape in the GTFS schedule, so the vehicle can't be placed along it and every stop is unknown, as on the Reports page.", trip.GtfsTripID)
	}
	return d
}

// summarizeStops fills what the header, the stat strip and the Stops card say
// about the stops as a whole. The counts come from applying the Analytics
// rules to this run's timetable. A stop with no report is one the vehicle
// has gone past without being placed at it.
func (d *tripDetail) summarizeStops(tr reporting.TripReport) {
	judged := tr.StopsOnTime + tr.StopsEarly + tr.StopsLate
	noReport := 0
	for i := range d.Stops {
		row := &d.Stops[i]
		if !row.Timed || row.Ahead {
			continue
		}
		if row.Passed == "" {
			noReport++
			continue
		}
		d.LastStop = &row.Deviation
	}
	if judged == 0 {
		d.StopsSummary = "No stop could be judged"
		if d.Active {
			d.StopsSummary = "Nothing to judge yet"
		}
		return
	}
	d.StopsOnTime = fmt.Sprintf("%d of %d passed", tr.StopsOnTime, judged)
	d.StopsSummary = fmt.Sprintf("On time at %d of the %s passed", tr.StopsOnTime, countOf(judged, "stop", "stops"))
	if d.Active {
		d.StopsSummary = fmt.Sprintf("On time so far at %d of the %s passed", tr.StopsOnTime, countOf(judged, "stop", "stops"))
	}
	switch noReport {
	case 0:
	case 1:
		d.StopsSummary += "; 1 has no report"
	default:
		d.StopsSummary += fmt.Sprintf("; %d have no report", noReport)
	}
}

// predictedArrivals is what the tracker predicts for trip's vehicle while it
// reports on trip: nil for an ended trip, and with arrival predictions off.
func (ui *AdminUI) predictedArrivals(trip model.TripSummary) []tracking.PredictedArrival {
	if trip.Status != "active" || trip.GtfsTripID == "" {
		return nil
	}
	for _, v := range ui.tracker.ActiveVehicles() {
		if v.VehicleID == trip.VehicleID && v.TripID == trip.GtfsTripID {
			return v.PredictedArrivals
		}
	}
	return nil
}

// expect shows, at each stop still ahead of a running trip, when predicted
// has its vehicle reaching it. A stop already passed keeps what the trail
// says, and an ended trip has no stop ahead.
func (d *tripDetail) expect(predicted []tracking.PredictedArrival) {
	if d.clock == nil || len(predicted) == 0 {
		return
	}
	bySequence := make(map[int]tracking.PredictedArrival, len(predicted))
	for _, a := range predicted {
		bySequence[a.StopSequence] = a
	}
	for i := range d.Stops {
		row := &d.Stops[i]
		a, ok := bySequence[row.Sequence]
		if !row.Ahead || !ok {
			continue
		}
		row.Expected = formatPassedTime(a.Time, d.clock.loc, d.clock.day)
		seconds := int(a.Delay.Round(time.Second) / time.Second)
		row.ExpectedDelay = formatDeviation(&seconds, d.clock.settings)
		d.Expected = true
	}
}

// tripTimetable holds the origin of this run's stop times and its on-time window.
type tripTimetable struct {
	origin   time.Time
	settings reporting.ReportSettings
}

// tripStopRows is a row for each of trip's stops: when the vehicle placed at
// fixes passed it and, with a timetable, how that compares with the time it
// was due. A stop is passed when the vehicle leaves it and the last stop when
// it reaches it, the moments reporting.EvaluateRuns judges them at, so each
// row agrees with the Reports page. A stop the vehicle has not been placed as
// far as, reached metres along the shape, is still ahead of it. day is the
// calendar day a time is "next day" after.
func tripStopRows(trip *rider.TripInfo, fixes []reporting.PlacedFix, reached float64, tt *tripTimetable, loc *time.Location, day time.Time) []tripStopRow {
	timed := make(map[int]struct{}, len(trip.StopTimes))
	for _, i := range reporting.JudgedStops(trip.StopTimes) {
		timed[i] = struct{}{}
	}

	last := len(trip.StopTimes) - 1
	rows := make([]tripStopRow, 0, len(trip.StopTimes))
	for i, stop := range trip.StopTimes {
		target := math.Min(stop.AlongShape+tracking.StoppedAtDistance, trip.Shape.Length)
		due := stop.Departure
		if i == last {
			target = math.Max(stop.AlongShape-tracking.StoppedAtDistance, 0)
			due = stop.Arrival
		}
		_, isTimed := timed[i]
		row := tripStopRow{Sequence: stop.Sequence, Name: stop.StopName, Timed: isTimed}
		at, passed := reporting.PassedAt(fixes, target)
		if passed {
			row.Passed = formatPassedTime(at, loc, day)
			row.PassedAt = at.Unix()
		}
		if tt != nil {
			row.Scheduled = formatScheduledTime(tt.origin.Add(due), loc, day)
		}
		if !passed && target > reached {
			row.Ahead = true
			rows = append(rows, row)
			continue
		}
		if tt != nil {
			scheduled := tt.origin.Add(due)
			var seconds *int
			if passed {
				s := int(at.Sub(scheduled) / time.Second)
				seconds = &s
			}
			row.Deviation = formatDeviation(seconds, tt.settings)
		}
		rows = append(rows, row)
	}
	return rows
}

// formatPassedTime is formatScheduledTime to the second.
func formatPassedTime(t time.Time, loc *time.Location, day time.Time) string {
	local := t.In(loc)
	text := local.Format("15:04:05")
	if y, m, d := local.Date(); time.Date(y, m, d, 0, 0, 0, 0, time.UTC).After(day) {
		text += " next day"
	}
	return text
}

// formatTripTime is a time on the page's clock, with the day and the zone.
func formatTripTime(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("2006-01-02 15:04 MST")
}

// reportClock is when p was recorded, on the page's clock.
func reportClock(p model.LocationPoint, loc *time.Location) string {
	return time.Unix(p.Timestamp, 0).In(loc).Format("15:04:05")
}

// routeBadge is the badge of the route with this id: its name and colours
// from the schedule ix, or the bare id on the page's own grey when ix is nil
// or does not have the route.
func routeBadge(ix *rider.Index, routeID string) tripRoute {
	if ix != nil {
		if route, ok := ix.Route(routeID); ok {
			return newTripRoute(route)
		}
	}
	return tripRoute{ID: routeID, Name: routeID}
}

// newTripRoute is route's badge. It carries the short name, or the route's id
// when there is none, as the live map's badges do: a long name in a badge runs
// over what is beside it. The long name stays the text the pages put beside
// the badge, and the badge's title. A route with no route_color keeps the
// page's own badge colours: GTFS would have it white, which vanishes into the
// page. The text is black or white, whichever reads better on the route's
// colour, so the badge stays readable whatever the feed's route_text_color
// says.
func newTripRoute(route rider.RouteInfo) tripRoute {
	r := tripRoute{ID: route.ID, Name: route.ShortName, LongName: route.LongName}
	if r.Name == "" {
		r.Name = route.ID
	}
	if gtfsColorPattern.MatchString(route.Color) {
		r.Color = "#" + route.Color
		r.TextColor = readableOn(route.Color)
	}
	return r
}

// readableOn is black or white, whichever has the higher WCAG contrast
// against hex, six hex digits as gtfsColorPattern matches them.
func readableOn(hex string) string {
	rgb, err := strconv.ParseUint(hex, 16, 32)
	if err != nil {
		return "#000000"
	}
	linear := func(c uint64) float64 {
		v := float64(c&0xff) / 255
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	luminance := 0.2126*linear(rgb>>16) + 0.7152*linear(rgb>>8) + 0.0722*linear(rgb)
	if (luminance+0.05)/0.05 > 1.05/(luminance+0.05) {
		return "#000000"
	}
	return "#FFFFFF"
}

// tripGaps returns each stretch of more than after between one report and the
// next, points being in the order driven.
func tripGaps(points []model.LocationPoint, after time.Duration, loc *time.Location) []tripGap {
	gaps := make([]tripGap, 0)
	for i := 1; i < len(points); i++ {
		silent := time.Duration(points[i].Timestamp-points[i-1].Timestamp) * time.Second
		if silent <= after {
			continue
		}
		gaps = append(gaps, tripGap{
			From:   reportClock(points[i-1], loc),
			To:     reportClock(points[i], loc),
			Length: humanizeDuration(silent),
			Index:  i - 1,
		})
	}
	return gaps
}

// tripCSVParts links the trip's reports, points in the order driven, to the
// trip's location export. One download holds at most api.MaxHistoryLimit
// reports, the newest of its window, so a longer trip is split into windows of
// at most that many, each ending the second before the next begins. Reports
// sent in the same second are never split between two windows, as a window
// is whole seconds: a part ends before such a second, or, when the second
// alone holds more than one download, after it, and that download is short
// of the second's oldest reports. The export pages by nothing finer.
func tripCSVParts(tripID int64, points []model.LocationPoint, loc *time.Location) []tripCSVPart {
	counts := make([]store.TripTimestampCount, 0)
	for _, p := range points {
		if n := len(counts); n > 0 && counts[n-1].Timestamp == p.Timestamp {
			counts[n-1].Count++
		} else {
			counts = append(counts, store.TripTimestampCount{Timestamp: p.Timestamp, Count: 1})
		}
	}
	return tripCSVPartsFromCounts(tripID, counts, loc)
}

func tripCSVPartsFromCounts(tripID int64, counts []store.TripTimestampCount, loc *time.Location) []tripCSVPart {
	parts := make([]tripCSVPart, 0)
	for start := 0; start < len(counts); {
		total := counts[start].Count
		end := start + 1
		for end < len(counts) && total+counts[end].Count <= api.MaxHistoryLimit {
			total += counts[end].Count
			end++
		}
		from, to := counts[start].Timestamp, counts[end-1].Timestamp
		if end < len(counts) {
			to = counts[end].Timestamp - 1
		}
		q := url.Values{
			"format": {"csv"},
			"from":   {strconv.FormatInt(from, 10)},
			"to":     {strconv.FormatInt(to, 10)},
			"limit":  {strconv.Itoa(api.MaxHistoryLimit)},
		}
		parts = append(parts, tripCSVPart{
			URL:   "/api/v1/admin/trips/" + strconv.FormatInt(tripID, 10) + "/locations?" + q.Encode(),
			Label: reportClock(model.LocationPoint{Timestamp: from}, loc) + " to " + reportClock(model.LocationPoint{Timestamp: counts[end-1].Timestamp}, loc),
		})
		start = end
	}
	return parts
}
