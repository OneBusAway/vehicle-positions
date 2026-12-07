package admin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// driverPageTiles are the four tiles of one driver's page.
type driverPageTiles struct {
	OnTime  string
	Split   reporting.OnTimeSplit
	Against driverAgainst
	// AgainstFigure and AgainstUnit are the difference as the tile sets it,
	// the number large and "points" small beside it.
	AgainstFigure string
	AgainstUnit   string
	// The first stops are the runs known to have left their first stop, by
	// how they left it.
	FirstEarly  int
	FirstOnTime int
	FirstLate   int
	FirstKnown  int
	TripsRun    int
	Unknown     int
}

// driverDayRow is one day the driver drove on, with the address of that day
// alone.
type driverDayRow struct {
	Day      string
	URL      string
	TripsRun int
	// OnTime is the driver's share that day and Others the other drivers'
	// on the same routes and hours; each "" with nothing to take it of.
	OnTime string
	Others string
}

// driverRouteRow is the driver's runs of one route over the days shown.
type driverRouteRow struct {
	Badge      tripRoute
	Name       string
	TripsRun   int
	OnTime     string
	EarlyShare string
	LateShare  string
	Split      reporting.OnTimeSplit
	Against    driverAgainst
}

// driverTrend is the driver's on-time share day by day over the other
// drivers' on the same routes and hours.
type driverTrend struct {
	Chart lineChartView
	// Others is whether the other drivers have a line to name.
	Others bool
}

// newRouteAgainst is newDriverAgainst for one route of a driver.
func newRouteAgainst(c reporting.DriverComparison) driverAgainst {
	a := newDriverAgainst(c)
	if c.Status == reporting.DriverNoOthers {
		a.Sub = "on this route at the same hours"
	}
	return a
}

func newDriverRouteRow(ix *rider.Index, r reporting.DriverRoutePeriod) driverRouteRow {
	badge := routeBadge(ix, r.RouteID)
	// A route the schedule no longer has keeps the short name the report
	// gave it.
	if _, ok := ix.Route(r.RouteID); !ok && r.ShortName != "" {
		badge.Name = r.ShortName
	}
	c := reporting.ReportCounts{OnTime: r.StopsOnTime, Early: r.StopsEarly, Late: r.StopsLate, Unknown: r.StopsUnknown}
	return driverRouteRow{
		Badge:      badge,
		Name:       routeTitle(r.RouteID, r.ShortName, r.LongName),
		TripsRun:   r.TripsRun,
		OnTime:     formatPercent(r.OnTimePercent),
		EarlyShare: formatPercent(c.Measure(reporting.MetricEarly)),
		LateShare:  formatPercent(c.Measure(reporting.MetricLate)),
		Split:      c.Split(),
		Against:    newRouteAgainst(r.Comparison),
	}
}

// newDriverTrend draws the driver's days, of a period longer than a day. It
// is nil when no day has a figure.
func newDriverTrend(name string, days []reporting.DriverDayPeriod) *driverTrend {
	labels := make([]string, 0, len(days))
	own, others := make([]*float64, 0, len(days)), make([]*float64, 0, len(days))
	low, known, beside := 100.0, false, false
	for _, d := range days {
		day, _ := time.Parse(reporting.ReportDateLayout, d.Date)
		labels = append(labels, day.Format("2 Jan"))
		own, others = append(own, d.OnTimePercent), append(others, d.OthersOnTimePercent)
		for _, v := range []*float64{d.OnTimePercent, d.OthersOnTimePercent} {
			if v != nil {
				low = min(low, *v)
			}
		}
		known = known || d.OnTimePercent != nil
		beside = beside || d.OthersOnTimePercent != nil
	}
	if !known {
		return nil
	}
	if !beside {
		others = nil
	}
	// As on the page of routes: up to 100 from the twenty under the lowest
	// day, and no higher a floor than 60. The line behind is the other
	// drivers' and not the driver's own days before, so a day's tip says so.
	o := lineChartOptions{
		Name: fmt.Sprintf("On time by day, %s, %s to %s", name, labels[0], labels[len(labels)-1]),
		Min:  max(0, min(60, int(math.Floor((low-5)/20))*20)), Max: 100,
		PrevLabel: "other drivers",
	}
	return &driverTrend{Chart: newLineChart(labels, own, others, o), Others: beside}
}

// driverHeadline names the driver and the days: "Asha over the last 7 days".
func driverHeadline(name string, ran bool, when string, isToday bool) string {
	switch {
	case ran && isToday:
		return name + " so far today"
	case ran:
		return name + " " + when
	case isToday:
		return name + " has run no scheduled trip yet today"
	}
	return name + " ran no scheduled trip " + when
}

// driverTripRow is one of a driver's trips of a day, judged on their own
// vehicle's trail.
type driverTripRow struct {
	Badge    tripRoute
	Trip     string
	Headsign string
	// Scheduled is when the trip leaves its first stop and reaches its
	// last, and empty for a trip in frequencies.txt, which no run is judged
	// against.
	Scheduled string
	Vehicle   string
	Departure reportDeviation
	Arrival   reportDeviation
	// OnTime and Known are the stops the run was on time at and those it
	// has a known time at; NoReport those it has none at.
	OnTime, Known, NoReport int
	// Starts is how many runs of the trip the row stands for: more than one
	// when the driver ended a timetabled trip and started it again.
	Starts int
	URL    string
}

// driverTripRows are the trips the driver with user id ran in rep, in the
// order they are scheduled to leave. A timetabled trip they ended and started
// again is one trip run and one row: its figures are on their first run of
// it, which the row opens, and the later runs add only their vehicles. Each
// run of a trip in frequencies.txt is a run of its own.
func driverTripRows(ix *rider.Index, rep *reporting.ServiceReport, id int64, day time.Time) []driverTripRow {
	settings := reporting.ReportSettings{
		OnTimeEarly: time.Duration(rep.OnTimeEarlyS) * time.Second,
		OnTimeLate:  time.Duration(rep.OnTimeLateS) * time.Second,
	}
	type timed struct {
		leaves time.Time
		row    driverTripRow
	}
	var found []timed
	for _, route := range rep.Routes {
		for _, trip := range route.Trips {
			first := -1
			var vehicles []string
			for _, run := range trip.Runs {
				if run.UserID != id {
					continue
				}
				vehicle := cmp.Or(run.VehicleLabel, run.VehicleID)
				if trip.Frequencies == nil && first >= 0 {
					row := &found[first].row
					row.Starts++
					if !slices.Contains(vehicles, vehicle) {
						vehicles = append(vehicles, vehicle)
						row.Vehicle += ", " + vehicle
					}
					continue
				}
				first, vehicles = len(found), []string{vehicle}
				row := driverTripRow{
					Badge:    routeBadge(ix, route.RouteID),
					Trip:     trip.GtfsTripID,
					Headsign: trip.Headsign,
					Vehicle:  vehicle,
					OnTime:   run.StopsOnTime,
					Known:    run.StopsOnTime + run.StopsEarly + run.StopsLate,
					NoReport: run.StopsUnknown,
					Starts:   1,
					URL:      "/admin/trips/" + strconv.FormatInt(run.ID, 10),
				}
				if trip.Frequencies == nil {
					row.Scheduled = formatScheduledTime(trip.ScheduledDeparture, rep.Location, day) + " to " +
						formatScheduledTime(trip.ScheduledArrival, rep.Location, day)
					row.Departure = formatDeviation(run.DepartureDeviationS, settings)
					row.Arrival = formatDeviation(run.ArrivalDeviationS, settings)
				}
				found = append(found, timed{trip.ScheduledDeparture, row})
			}
		}
	}
	slices.SortStableFunc(found, func(a, b timed) int { return a.leaves.Compare(b.leaves) })
	rows := make([]driverTripRow, 0, len(found))
	for _, f := range found {
		rows = append(rows, f.row)
	}
	return rows
}

// driverLede is the page's few sentences: the driver's on-time share, how it
// stands beside the other drivers', and how they leave their first stop.
func driverLede(d reporting.DriverPeriod, timezone string) string {
	times := "Times are " + timezone + " time."
	if d.TripsRun == 0 {
		return times
	}
	known := d.StopsOnTime + d.StopsEarly + d.StopsLate
	if known == 0 {
		return "None of their stops has a known time. " + times
	}
	lede := fmt.Sprintf("On time at %s of %s", formatPercent(d.OnTimePercent), countOf(known, "stop", "stops"))
	const others = " the other drivers on the same routes at the same hours."
	switch c := d.Comparison; {
	case c.Status != reporting.DriverCompared:
		lede += "."
	case *c.DifferencePoints > 0:
		lede += ", " + formatPoints(*c.DifferencePoints) + " above" + others
	case *c.DifferencePoints < 0:
		lede += ", " + formatPoints(-*c.DifferencePoints) + " below" + others
	default:
		lede += ", level with" + others
	}
	if first := d.FirstStopsOnTime + d.FirstStopsEarly + d.FirstStopsLate; first > 0 {
		lede += fmt.Sprintf(" Left the first stop early on %d of %s.", d.FirstStopsEarly, countOf(first, "trip", "trips"))
	}
	return lede + " " + times
}

// reportDriverView builds one driver's page for its query. name gives the
// name of a driver who ran no trip in the days asked for, and
// store.ErrUserNotFound when there is no such account either: the status is
// then 404 and there is no page.
func reportDriverView(ctx context.Context, reports *reporting.ServiceReporter, recent *overviewReports, id int64, name func(context.Context) (string, error), q url.Values) (map[string]interface{}, int, error) {
	l, data, status, err := loadDriverReport(ctx, reports, recent, q)
	if err != nil {
		return nil, 0, err
	}
	query := l.query
	link := func(q driverReportQuery) string { return q.driverURL(id) }
	if status == http.StatusBadRequest {
		data["BackURL"] = driverReportQuery{Days: query.Days, Sort: query.Sort}.URL()
	}
	if status != http.StatusOK {
		return data, status, nil
	}

	driver := reporting.DriverPeriod{UserID: id}
	at := slices.IndexFunc(l.rep.Drivers, func(d reporting.DriverPeriod) bool { return d.UserID == id })
	if at >= 0 {
		driver = l.rep.Drivers[at]
	} else {
		driver.DriverName, err = name(ctx)
		if errors.Is(err, store.ErrUserNotFound) {
			return nil, http.StatusNotFound, nil
		}
		if err != nil {
			return nil, 0, err
		}
	}

	data["BackURL"] = query.URL()
	l.setRange(data, link)
	data["Name"] = driver.DriverName
	data["Ran"] = driver.TripsRun > 0
	data["Headline"] = driverHeadline(driver.DriverName, driver.TripsRun > 0, periodPhrase(l.day, l.today, query.Days), l.isToday())
	data["Lede"] = driverLede(driver, l.ix.Timezone().String())
	data["TripsURL"] = "/admin/trips?" + url.Values{"q": {driver.DriverName}}.Encode()
	if driver.TripsRun == 0 {
		return data, http.StatusOK, nil
	}

	c := reporting.ReportCounts{OnTime: driver.StopsOnTime, Early: driver.StopsEarly, Late: driver.StopsLate, Unknown: driver.StopsUnknown}
	against := newDriverAgainst(driver.Comparison)
	figure, unit, _ := strings.Cut(against.Points, " ")
	data["Tiles"] = driverPageTiles{
		OnTime:        formatPercent(driver.OnTimePercent),
		Split:         c.Split(),
		Against:       against,
		AgainstFigure: figure,
		AgainstUnit:   unit,
		FirstEarly:    driver.FirstStopsEarly,
		FirstOnTime:   driver.FirstStopsOnTime,
		FirstLate:     driver.FirstStopsLate,
		FirstKnown:    driver.FirstStopsOnTime + driver.FirstStopsEarly + driver.FirstStopsLate,
		TripsRun:      driver.TripsRun,
		Unknown:       driver.StopsUnknown,
	}

	if query.Days > 1 {
		data["Trend"] = newDriverTrend(driver.DriverName, driver.Days)
		days := make([]driverDayRow, 0, len(driver.Days))
		for _, d := range driver.Days {
			if d.TripsRun == 0 {
				continue
			}
			day, _ := time.Parse(reporting.ReportDateLayout, d.Date)
			days = append(days, driverDayRow{
				Day:      day.Format("Mon 2 Jan"),
				URL:      link(driverReportQuery{Date: d.Date, Days: 1, Sort: query.Sort}),
				TripsRun: d.TripsRun,
				OnTime:   formatPercent(d.OnTimePercent),
				Others:   formatPercent(d.OthersOnTimePercent),
			})
		}
		data["Days"] = days
	}

	routes := make([]driverRouteRow, 0, len(driver.Routes))
	for _, r := range driver.Routes {
		routes = append(routes, newDriverRouteRow(l.ix, r))
	}
	data["Routes"] = routes

	if query.Days == 1 {
		day, err := recent.report(ctx, reports, l.ix, l.today, l.day)
		if err != nil {
			return nil, 0, err
		}
		data["Trips"] = driverTripRows(l.ix, day, id, l.day)
	}
	return data, http.StatusOK, nil
}

// reportDriverPage renders one driver's page of Analytics.
func (ui *AdminUI) reportDriverPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	name := func(ctx context.Context) (string, error) {
		user, err := ui.userManager.GetUser(ctx, id)
		if err != nil {
			return "", err
		}
		return user.Name, nil
	}
	data, status, err := reportDriverView(r.Context(), ui.reports, &ui.overview, id, name, r.URL.Query())
	switch {
	case err != nil:
		slog.Error("analytics: work out a driver's report", "user_id", id, "date", r.URL.Query().Get("date"), "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	case status == http.StatusNotFound:
		http.NotFound(w, r)
	default:
		ui.renderAdmin(w, r, status, "report_driver.html", data)
	}
}
