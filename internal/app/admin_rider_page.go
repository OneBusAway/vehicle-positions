package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// riderPageSource is what the Rider mode page reads from the rider service:
// its account of itself, the answer GET /api/v1/admin/rider/status gives, and
// what the riders of one trip add up to now, as
// GET /api/v1/rider/trips/{trip_id}/status works it out. *riderService
// implements it, and riderOff stands in for it when rider mode is off.
type riderPageSource interface {
	riderStatusProvider
	TripNow(key rider.TripKey) (inFeed bool, riders int)
}

// TripNow is handleTripStatus's answer for one trip at the service's clock:
// whether the riders' position for it is in the feed, and how many riders
// count towards it.
func (s *riderService) TripNow(key rider.TripKey) (inFeed bool, riders int) {
	now := s.now()
	return s.agg.TripStatus(key, now, s.coveredFunc(now))
}

// TripNow: with rider mode off, no rider counts towards any trip.
func (riderOff) TripNow(rider.TripKey) (bool, int) { return false, 0 }

// riderPageFeed is one trusted feed as the Rider mode page shows it.
type riderPageFeed struct {
	URL string
	// State is "working", "failing" (its last poll failed), or "waiting"
	// (it has not been polled yet).
	State       string
	LastSuccess string
	LastError   string
	Entities    int
}

// riderRideRow is one ride in the Rider mode page's list.
type riderRideRow struct {
	TripID string
	// StartDay is the service day of the trip, as "2 Sep 2026".
	StartDay string
	// DriverTrip is the one driver trip of this server on the same run, the
	// same scheduled trip on the same service date, for an active ride; 0
	// when there is none, or more than one and the page can't tell which
	// vehicle the rider is on.
	DriverTrip   int64
	Route        tripRoute
	State        string
	Corroborated bool
	// Live is whether the ride is in progress. Riders and InFeed are the
	// trip's now, for a ride in progress only.
	Live          bool
	Riders        int
	InFeed        bool
	PointsMatched int
	PointsTotal   int
	// Started and Ended are times of day on the agency's clock; Ended is ""
	// for a ride in progress.
	Started   string
	Ended     string
	EndReason string
}

// riderPage renders the Rider mode page: what rider mode is doing, from the
// rider service's own status, and its rides a page at a time, from the store
// query the admin rides list uses. With rider mode off it says so and nothing
// else.
func (ui *adminUI) riderPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	status, err := ui.rider.RiderStatus(ctx)
	if err != nil {
		slog.Error("rider page: rider status", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	data := map[string]interface{}{
		"Title":   "Rider mode",
		"Page":    "rider",
		"Enabled": status.Enabled,
	}
	if !status.Enabled {
		ui.renderAdmin(w, r, http.StatusOK, "rider.html", data)
		return
	}

	// With no status the list is every ride, which the store lists for "".
	query := r.URL.Query()
	rideStatus := query.Get("status")
	if rideStatus != "" && !riderRideStatuses[rideStatus] {
		http.Error(w, "status must be active or ended", http.StatusBadRequest)
		return
	}
	page := adminPageNumber(query)

	rides, err := ui.rides.ListRides(ctx, rideStatus, adminPageSize+1, adminPageOffset(page))
	if err != nil {
		slog.Error("rider page: list rides", "status", rideStatus, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	hasMore := len(rides) > adminPageSize
	if hasMore {
		rides = rides[:adminPageSize]
	}

	// An ended ride's trip may be a run from days ago, so only rides in
	// progress are matched with what is on the road now.
	ix := ui.reports.Index()
	driverTrips := map[rider.TripKey]int64{}
	if slices.ContainsFunc(rides, func(ride store.Ride) bool { return ride.Status == "active" }) {
		active, err := ui.activeTrips.ListActiveTripsByVehicle(ctx)
		if err != nil {
			slog.Error("rider page: list active trips by vehicle", "error", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		driverTrips = soleDriverTrips(active, ix)
	}

	loc := time.UTC
	if ix != nil {
		loc = ix.Timezone()
	}
	rows := make([]riderRideRow, 0, len(rides))
	for _, ride := range rides {
		row := newRiderRideRow(ride, ix, loc)
		if row.Live {
			run := rider.TripKey{TripID: ride.TripID, StartDate: ride.StartDate}
			row.DriverTrip = driverTrips[run]
			row.InFeed, row.Riders = ui.rider.TripNow(run)
		}
		rows = append(rows, row)
	}

	use, err := ui.riderUse(ctx, ix)
	if err != nil {
		slog.Error("rider page: count rides by day", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// GTFS is nil until the rider engine's first schedule load has landed.
	if status.GTFS != nil {
		data["Schedule"] = status.GTFS
		data["ScheduleLoaded"] = riderPageTime(status.GTFS.LoadedAt, loc)
	}
	data["Use"] = use
	data["Feeds"] = riderPageFeeds(status.TrustedFeeds, loc)
	data["Riders"] = status.Riders
	data["Rides"] = status.Rides
	data["Timezone"] = loc.String()
	data["Status"] = rideStatus
	data["Statuses"] = []statusLink{
		{Label: "All", URL: "/admin/rider", Current: rideStatus == ""},
		{Label: "In progress", URL: "/admin/rider?status=active", Current: rideStatus == "active"},
		{Label: "Ended", URL: "/admin/rider?status=ended", Current: rideStatus == "ended"},
	}
	data["List"] = rows
	data["Shown"] = newPagerCount(len(rows), "ride", "rides")
	data["PageNum"] = page
	data["HasMore"] = hasMore
	data["PrevURL"] = riderPageURL(rideStatus, page-1)
	data["NextURL"] = riderPageURL(rideStatus, page+1)
	ui.renderAdmin(w, r, http.StatusOK, "rider.html", data)
}

// riderUseDays is how many service days, today's the last, the page adds up
// rides over.
const riderUseDays = 28

// riderUseChartHeight is the height of the rides-per-day chart.
const riderUseChartHeight = 130

// riderUseView is how much rider mode has been used: rides per service day
// as a chart, a line adding the days up, and a row a day for the table
// behind the chart.
type riderUseView struct {
	Chart   barChartView
	Summary string
	Days    []riderUseDay
}

// riderUseDay is a service day's rides as the table behind the chart lists
// them.
type riderUseDay struct {
	Day           string
	Rides         int
	Trips         int
	PointsMatched int64
	PointsTotal   int64
}

// riderUse adds up the rides of the last riderUseDays service days. Today is
// the schedule's service day, or with no schedule the UTC calendar day.
func (ui *adminUI) riderUse(ctx context.Context, ix *rider.Index) (riderUseView, error) {
	now := ui.reports.Now()
	today := now.UTC().Format(model.GtfsDateLayout)
	if ix != nil {
		today = ix.ServiceDate(now)
	}
	// Both write the date in the layout it is parsed with here.
	last, _ := time.Parse(model.GtfsDateLayout, today)
	first := last.AddDate(0, 0, 1-riderUseDays)
	days, err := ui.rideDays.CountRidesByDay(ctx, first.Format(model.GtfsDateLayout), today)
	if err != nil {
		return riderUseView{}, err
	}
	return newRiderUse(days, first), nil
}

// newRiderUse draws days, which may leave out a day with no ride, as a bar
// for each of the riderUseDays service days from first.
func newRiderUse(days []store.RideDay, first time.Time) riderUseView {
	byDate := make(map[string]store.RideDay, len(days))
	for _, d := range days {
		byDate[d.StartDate] = d
	}
	var total store.RideDay
	bars := make([]chartBar, 0, riderUseDays)
	rows := make([]riderUseDay, 0, riderUseDays)
	for i := range riderUseDays {
		day := first.AddDate(0, 0, i)
		d := byDate[day.Format(model.GtfsDateLayout)]
		bar := chartBar{Label: day.Format("2 Jan"), Value: uint64(d.Rides), Tip: "No rides"}
		if d.Rides > 0 {
			bar.Tip = fmt.Sprintf("%s on %s, %d of %d points matched",
				countOf(d.Rides, "ride", "rides"), countOf(d.Trips, "trip", "trips"), d.PointsMatched, d.PointsTotal)
		}
		bars = append(bars, bar)
		rows = append(rows, riderUseDay{Day: day.Format("Mon 2 Jan"), Rides: d.Rides, Trips: d.Trips, PointsMatched: d.PointsMatched, PointsTotal: d.PointsTotal})
		total.Rides += d.Rides
		total.Trips += d.Trips
		total.PointsMatched += d.PointsMatched
		total.PointsTotal += d.PointsTotal
	}

	summary := fmt.Sprintf("No rides in the last %d days.", riderUseDays)
	if total.Rides > 0 {
		// A trip ridden on two days is two runs, so the days' trips add up.
		summary = fmt.Sprintf("%s on %s in the last %d days, %d of %d points matched.",
			countOf(total.Rides, "ride", "rides"), countOf(total.Trips, "trip", "trips"), riderUseDays, total.PointsMatched, total.PointsTotal)
	}
	return riderUseView{
		Chart: newBarChart(bars, barChartOptions{
			Name:   fmt.Sprintf("Rides per service day over the last %d days", riderUseDays),
			Height: riderUseChartHeight,
			Peak:   "Most in a day",
		}),
		Summary: summary,
		Days:    rows,
	}
}

// newRiderRideRow is ride as the page lists it, its route named and coloured
// from ix when the schedule has it, and its times on loc.
func newRiderRideRow(ride store.Ride, ix *rider.Index, loc *time.Location) riderRideRow {
	row := riderRideRow{
		TripID:        ride.TripID,
		StartDay:      ride.StartDate,
		Route:         routeBadge(ix, ride.RouteID),
		State:         ride.State,
		Corroborated:  ride.Corroborated,
		Live:          ride.Status == "active",
		PointsMatched: ride.PointsMatched,
		PointsTotal:   ride.PointsTotal,
		Started:       ride.StartedAt.In(loc).Format("15:04"),
		EndReason:     strings.ReplaceAll(ride.EndReason, "_", " "),
	}
	// A start date the schedule's layout cannot read is shown as it is.
	if day, err := time.Parse(model.GtfsDateLayout, ride.StartDate); err == nil {
		row.StartDay = day.Format("2 Jan 2006")
	}
	if ride.EndedAt != nil {
		row.Ended = ride.EndedAt.In(loc).Format("15:04")
	}
	return row
}

// soleDriverTrips maps each run a driver of this server is driving, a
// scheduled trip on a service date, to that driver trip, leaving out a run
// driven by more than one: a trip in frequencies.txt runs again and again,
// and a rider on it could be on any of its vehicles. The date is worked out
// from the driver's start as a ride's is from the rider's
// (rider.Index.RunServiceDate), so a ride still open on last night's run of
// a trip is not matched with the driver on tonight's.
//
// A driver trip the schedule cannot date has no entry: one with only a
// route, one whose trip ix does not have, and every one while no schedule is
// loaded. A ride can't start without its trip in the schedule.
func soleDriverTrips(active map[string]store.ActiveTripInfo, ix *rider.Index) map[rider.TripKey]int64 {
	byRun := make(map[rider.TripKey]int64, len(active))
	if ix == nil {
		return byRun
	}
	shared := make(map[rider.TripKey]struct{})
	for _, trip := range active {
		info, ok := ix.Trip(trip.GtfsTripID)
		if !ok {
			continue
		}
		run := rider.TripKey{TripID: trip.GtfsTripID, StartDate: ix.RunServiceDate(info, trip.StartTime)}
		if _, seen := byRun[run]; seen {
			shared[run] = struct{}{}
		}
		byRun[run] = trip.TripID
	}
	for run := range shared {
		delete(byRun, run)
	}
	return byRun
}

// riderPageFeeds is the trusted feeds' health as the page shows it.
func riderPageFeeds(feeds []riderFeedStatus, loc *time.Location) []riderPageFeed {
	out := make([]riderPageFeed, 0, len(feeds))
	for _, f := range feeds {
		feed := riderPageFeed{
			URL:         f.URL,
			State:       "working",
			LastSuccess: riderPageTime(f.LastSuccess, loc),
			LastError:   f.LastError,
			Entities:    f.Entities,
		}
		switch {
		case f.LastError != "":
			feed.State = "failing"
		case f.LastSuccess == "":
			feed.State = "waiting"
		}
		out = append(out, feed)
	}
	return out
}

// riderPageTime is one of the status endpoint's RFC 3339 times on the page's
// clock, with how long ago it was; "" for the empty string the endpoint gives
// for a time that has not happened.
func riderPageTime(rfc3339 string, loc *time.Location) string {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return ""
	}
	return formatTripTime(t, loc) + ", " + humanizeAge(t)
}

// riderPageURL is a /admin/rider link with the status filter kept and page
// set, for the prev/next links.
func riderPageURL(status string, page int) string {
	v := url.Values{}
	if status != "" {
		v.Set("status", status)
	}
	v.Set("page", strconv.Itoa(page))
	return "/admin/rider?" + v.Encode()
}
