package admin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// driverReportQuery is what the Drivers view of Analytics was asked for. As
// on the page of routes, all of it is in the address.
type driverReportQuery struct {
	// Date is the last day shown, YYYY-MM-DD; "" is yesterday.
	Date string
	// Days is 1 or one of reporting.AnalyticsPeriods.
	Days int
	// Sort is one of driverSorts' keys; "" is by name.
	Sort string
}

// driverSorts are the orders the view lists its drivers in. It is not a
// league table: the order is by name until the reader asks for another, each
// of the others puts first the drivers a supervisor would look at first and
// last the ones it has no figure for, and no row is numbered.
var driverSorts = []struct{ key, label, note string }{
	{"", "Name", ""},
	{"difference", "Against their routes", "Furthest below the others first."},
	{"on_time", "On time", "Lowest share on time first."},
	{"first_early", "First stop early", "Most first stops left early first."},
}

// sortDrivers puts drivers, which are in the order of their names, in the
// order by asks for. Drivers level on it stay in the order of their names.
func sortDrivers(drivers []reporting.DriverPeriod, by string) {
	var figure func(d reporting.DriverPeriod) (float64, bool)
	switch by {
	case "difference":
		figure = func(d reporting.DriverPeriod) (float64, bool) {
			if d.Comparison.DifferencePoints == nil {
				return 0, false
			}
			return *d.Comparison.DifferencePoints, true
		}
	case "on_time":
		figure = func(d reporting.DriverPeriod) (float64, bool) {
			if d.OnTimePercent == nil {
				return 0, false
			}
			return *d.OnTimePercent, true
		}
	case "first_early":
		figure = func(d reporting.DriverPeriod) (float64, bool) {
			known := d.FirstStopsOnTime + d.FirstStopsEarly + d.FirstStopsLate
			if known == 0 {
				return 0, false
			}
			return -float64(d.FirstStopsEarly) / float64(known), true
		}
	default:
		return
	}
	slices.SortStableFunc(drivers, func(a, b reporting.DriverPeriod) int {
		fa, oka := figure(a)
		fb, okb := figure(b)
		switch {
		case oka && okb:
			return cmp.Compare(fa, fb)
		case oka:
			return -1
		case okb:
			return 1
		}
		return 0
	})
}

func parseDriverReportQuery(q url.Values) driverReportQuery {
	a := driverReportQuery{Date: q.Get("date"), Days: reporting.AnalyticsPeriods[0]}
	for _, sort := range driverSorts {
		if q.Get("sort") == sort.key {
			a.Sort = sort.key
		}
	}
	for _, days := range reporting.AnalyticsPeriods {
		if q.Get("days") == strconv.Itoa(days) {
			a.Days = days
		}
	}
	if q.Get("range") == "day" {
		a.Days = 1
	}
	return a
}

// values is q as the address names it, with what is the default left out.
func (q driverReportQuery) values() url.Values {
	v := url.Values{}
	if q.Date != "" {
		v.Set("date", q.Date)
	}
	switch {
	case q.Days == 1:
		v.Set("range", "day")
	case q.Days != reporting.AnalyticsPeriods[0]:
		v.Set("days", strconv.Itoa(q.Days))
	}
	if q.Sort != "" {
		v.Set("sort", q.Sort)
	}
	return v
}

// URL is the view's address for q.
func (q driverReportQuery) URL() string {
	if v := q.values(); len(v) > 0 {
		return "/admin/reports/drivers?" + v.Encode()
	}
	return "/admin/reports/drivers"
}

// driverURL is the page of the driver with user id over q's days, which
// keeps the order of the view it goes back to.
func (q driverReportQuery) driverURL(id int64) string {
	u := "/admin/reports/drivers/" + strconv.FormatInt(id, 10)
	if v := q.values(); len(v) > 0 {
		return u + "?" + v.Encode()
	}
	return u
}

// routesURL is the page of routes over the same days.
func (q driverReportQuery) routesURL() string {
	return analyticsQuery{Date: q.Date, Days: q.Days, Metric: reporting.MetricOnTime, Compare: true}.URL()
}

// analyticsViews is the switch between the two views of Analytics, each over
// the days the other shows.
func analyticsViews(q driverReportQuery, drivers bool) []analyticsLink {
	return []analyticsLink{
		{Label: "Routes", URL: q.routesURL(), Current: !drivers},
		{Label: "Drivers", URL: q.URL(), Current: drivers},
	}
}

// driverRow is one driver's row of the Drivers view, over the days it covers.
type driverRow struct {
	Name string
	// URL is the driver's own page over the same days.
	URL      string
	TripsRun int
	// OnTime, EarlyShare and LateShare are percentages of the stops judged
	// and Unknown of every stop, each "" with nothing to take it of. Split
	// is the three shares in whole numbers, which the row's bar is drawn
	// from.
	OnTime     string
	EarlyShare string
	LateShare  string
	Unknown    string
	Split      reporting.OnTimeSplit
	// FirstEarly of the FirstKnown runs known to have left their first stop
	// left it early.
	FirstEarly int
	FirstKnown int
	Against    driverAgainst
}

// driverAgainst is a driver set beside the other drivers, as its cell says
// it: the difference with the two shares it comes from, or why there is
// none.
type driverAgainst struct {
	Compared bool
	// Points is the difference, "+6.0 points", and Basis the shares behind
	// it. Marked is a driver well below the others.
	Points string
	Basis  string
	Marked bool
	// Text and Sub say why no difference is shown.
	Text string
	Sub  string
}

func newDriverAgainst(c reporting.DriverComparison) driverAgainst {
	switch c.Status {
	case reporting.DriverCompared:
		a := driverAgainst{
			Compared: true, Marked: c.Marked,
			Basis: fmt.Sprintf("%s against %s", formatPercent(c.OnTimePercent), formatPercent(c.OthersOnTimePercent)),
		}
		switch d := *c.DifferencePoints; {
		case d > 0:
			a.Points, a.Basis = "+"+formatPoints(d), a.Basis+", above the others"
		case d < 0:
			a.Points, a.Basis = "\u2212"+formatPoints(-d), a.Basis+", below the others"
		default:
			a.Points, a.Basis = "Level", a.Basis+", the same as the others"
		}
		return a
	case reporting.DriverTooFewTrips:
		sub := fmt.Sprintf("%s to compare, %d needed", countOf(c.Stops, "stop", "stops"), reporting.DriverCompareMinStops)
		if c.Trips < reporting.DriverCompareMinTrips {
			sub = fmt.Sprintf("%s to compare, %d needed", countOf(c.Trips, "trip", "trips"), reporting.DriverCompareMinTrips)
		}
		return driverAgainst{Text: "Too few trips to compare", Sub: sub}
	case reporting.DriverTooFewOthers:
		return driverAgainst{
			Text: "Too few trips by other drivers",
			Sub:  fmt.Sprintf("%s of theirs to compare, %d needed", countOf(c.OthersStops, "stop", "stops"), reporting.DriverCompareMinStops),
		}
	case reporting.DriverNoOthers:
		return driverAgainst{Text: "No other driver to compare with", Sub: "on the same routes at the same hours"}
	}
	return driverAgainst{Text: "No stop to compare", Sub: "none of their stops has a known time"}
}

// formatPoints is a difference between two percentages, "6.0 points".
func formatPoints(d float64) string {
	if d == 1 {
		return "1.0 point"
	}
	return strconv.FormatFloat(d, 'f', 1, 64) + " points"
}

func newDriverRow(d reporting.DriverPeriod) driverRow {
	c := reporting.ReportCounts{OnTime: d.StopsOnTime, Early: d.StopsEarly, Late: d.StopsLate, Unknown: d.StopsUnknown}
	return driverRow{
		Name:       d.DriverName,
		TripsRun:   d.TripsRun,
		OnTime:     formatPercent(d.OnTimePercent),
		EarlyShare: formatPercent(d.EarlyPercent),
		LateShare:  formatPercent(d.LatePercent),
		Unknown:    formatPercent(d.UnknownPercent),
		Split:      c.Split(),
		FirstEarly: d.FirstStopsEarly,
		FirstKnown: d.FirstStopsOnTime + d.FirstStopsEarly + d.FirstStopsLate,
		Against:    newDriverAgainst(d.Comparison),
	}
}

// driverTiles are the four tiles over the table: every driver of the period
// together. A stop two drivers of one trip both passed is counted for each.
type driverTiles struct {
	Drivers  int
	Compared int
	Split    reporting.OnTimeSplit
	// FirstEarlyShare is the whole percentage of the FirstKnown departures
	// from a first stop that were early, and UnknownShare of the Stops that
	// had no report; each says nothing when there are none to take it of.
	FirstEarlyShare int
	FirstEarly      int
	FirstKnown      int
	UnknownShare    int
	Unknown         int
	Stops           int
}

func newDriverTiles(drivers []reporting.DriverPeriod) driverTiles {
	t := driverTiles{Drivers: len(drivers)}
	var c reporting.ReportCounts
	for i := range drivers {
		d := &drivers[i]
		if d.Comparison.Status == reporting.DriverCompared {
			t.Compared++
		}
		c.OnTime += d.StopsOnTime
		c.Early += d.StopsEarly
		c.Late += d.StopsLate
		c.Unknown += d.StopsUnknown
		t.FirstEarly += d.FirstStopsEarly
		t.FirstKnown += d.FirstStopsOnTime + d.FirstStopsEarly + d.FirstStopsLate
	}
	t.Split = c.Split()
	t.Unknown, t.Stops = c.Unknown, c.OnTime+c.Early+c.Late+c.Unknown
	t.FirstEarlyShare, t.UnknownShare = wholeShare(t.FirstEarly, t.FirstKnown), wholeShare(t.Unknown, t.Stops)
	return t
}

// driversHeadline is the view's one sentence: how many drivers ran how many
// trips.
func driversHeadline(drivers []reporting.DriverPeriod, when string, isToday bool) string {
	trips := 0
	for i := range drivers {
		trips += drivers[i].TripsRun
	}
	switch {
	case len(drivers) == 0 && isToday:
		return "No driver has run a scheduled trip yet today"
	case len(drivers) == 0:
		return "No driver ran a scheduled trip " + when
	case isToday && len(drivers) == 1:
		return "1 driver has run " + countOf(trips, "trip", "trips") + " so far today"
	case isToday:
		return fmt.Sprintf("%d drivers have run %s so far today", len(drivers), countOf(trips, "trip", "trips"))
	}
	return fmt.Sprintf("%s ran %s %s", countOf(len(drivers), "driver", "drivers"), countOf(trips, "trip", "trips"), when)
}

// driverReportLoad is what both pages of the driver report start from: the
// drivers of the days asked for.
type driverReportLoad struct {
	// query is what was asked for, its date the one the reader gave or none.
	query driverReportQuery
	rep   *reporting.DriverPeriodReport
	ix    *rider.Index
	// day is the last day shown and today the service day it is now.
	day, today time.Time
}

// loadDriverReport reads the drivers of the days q asks for and starts data,
// the page's. As reportsPageView does, it puts a date it cannot read, or no
// schedule to report against, on the page: the status is then not 200, and
// the page has only that to say.
func loadDriverReport(ctx context.Context, reports *reporting.ServiceReporter, recent *overviewReports, q url.Values) (*driverReportLoad, map[string]interface{}, int, error) {
	l := &driverReportLoad{query: parseDriverReportQuery(q)}
	data := map[string]interface{}{
		"Title":     "Analytics",
		"Page":      "reports",
		"Date":      l.query.Date,
		"OneDay":    l.query.Days == 1,
		"DaysParam": l.query.values().Get("days"),
		"SortParam": l.query.Sort,
	}
	noSchedule := func() (*driverReportLoad, map[string]interface{}, int, error) {
		data["NoSchedule"] = true
		data["Headline"] = "The schedule is not loaded"
		data["Lede"] = "On-time figures compare each trip with the timetable, so there is nothing to measure against yet."
		return l, data, http.StatusServiceUnavailable, nil
	}

	l.ix = reports.Index()
	if l.ix == nil {
		return noSchedule()
	}
	// ServiceDate writes the date in the layout it is parsed with here.
	l.today, _ = time.Parse(model.GtfsDateLayout, l.ix.ServiceDate(reports.Now()))
	rep, err := reports.DriverReport(ctx, l.query.Date, l.query.Days, recent.reporter(reports, l.ix, l.today))
	switch {
	case errors.Is(err, reporting.ErrBadReportDate):
		data["Headline"] = "That date could not be read"
		data["Error"] = "Date must be YYYY-MM-DD."
		return l, data, http.StatusBadRequest, nil
	case errors.Is(err, reporting.ErrNoSchedule):
		return noSchedule()
	case err != nil:
		return nil, nil, 0, err
	}
	l.rep = rep
	// DriverReport writes the date in the layout it is parsed with here.
	l.day, _ = time.Parse(reporting.ReportDateLayout, rep.Date)

	shown := l.query
	shown.Date = rep.Date
	data["Date"] = rep.Date
	settings := reports.Settings()
	data["OnTimeEarly"] = humanizeDuration(settings.OnTimeEarly)
	data["OnTimeLate"] = humanizeDuration(settings.OnTimeLate)
	data["MinTrips"] = reporting.DriverCompareMinTrips
	data["MinStops"] = reporting.DriverCompareMinStops
	data["MarkPoints"] = reporting.DriverMarkBelowPoints
	data["MarkTrips"] = reporting.DriverMarkMinTrips
	return l, data, http.StatusOK, nil
}

// isToday is a page of today alone, whose figures are still coming in.
func (l *driverReportLoad) isToday() bool { return l.query.Days == 1 && l.day.Equal(l.today) }

// setRange puts on data the period picker and the steps to the days either
// side, each at the address link gives it.
func (l *driverReportLoad) setRange(data map[string]interface{}, link func(driverReportQuery) string) {
	// The period keeps the day the reader asked for, or none, so a page
	// opened on yesterday is still on yesterday tomorrow.
	oneDay := l.query
	oneDay.Days = 1
	periods := []analyticsLink{{Label: "Day", URL: link(oneDay), Current: l.query.Days == 1}}
	for _, days := range reporting.AnalyticsPeriods {
		period := l.query
		period.Days = days
		periods = append(periods, analyticsLink{Label: strconv.Itoa(days) + " days", URL: link(period), Current: l.query.Days == days})
	}
	data["Range"] = periods

	earlier := l.query
	earlier.Date = l.day.AddDate(0, 0, -l.query.Days).Format(reporting.ReportDateLayout)
	data["PrevURL"] = link(earlier)
	// Nothing has run after today, so the page does not step past it.
	if l.day.Before(l.today) {
		later := l.query
		later.Date = minTime(l.day.AddDate(0, 0, l.query.Days), l.today).Format(reporting.ReportDateLayout)
		data["NextURL"] = link(later)
	}
}

// reportDriversView builds the Drivers view of Analytics for its query.
func reportDriversView(ctx context.Context, reports *reporting.ServiceReporter, recent *overviewReports, q url.Values) (map[string]interface{}, int, error) {
	l, data, status, err := loadDriverReport(ctx, reports, recent, q)
	if err != nil {
		return nil, 0, err
	}
	query := l.query
	if status == http.StatusBadRequest {
		data["Views"] = analyticsViews(driverReportQuery{Days: query.Days, Sort: query.Sort}, true)
	}
	if status != http.StatusOK {
		return data, status, nil
	}
	rep := l.rep

	// The switch keeps the day the reader asked for too.
	data["Views"] = analyticsViews(query, true)
	l.setRange(data, driverReportQuery.URL)
	data["CSVURL"] = "/api/v1/admin/reports/drivers?" + url.Values{
		"date": {rep.Date}, "days": {strconv.Itoa(query.Days)}, "format": {"csv"},
	}.Encode()

	data["Headline"] = driversHeadline(rep.Drivers, periodPhrase(l.day, l.today, query.Days), l.isToday())
	lede := "Times are " + l.ix.Timezone().String() + " time."
	if len(rep.Drivers) > 0 {
		lede = "Each driver is set beside the other drivers on the same routes at the same hours, so a hard route does not count against the person driving it. " + lede
	}
	data["Lede"] = lede

	sorts := make([]analyticsLink, 0, len(driverSorts))
	for _, sort := range driverSorts {
		sorted := query
		sorted.Sort = sort.key
		sorts = append(sorts, analyticsLink{Label: sort.label, URL: sorted.URL(), Current: query.Sort == sort.key})
		if query.Sort == sort.key {
			data["SortNote"] = sort.note
		}
	}
	data["Sorts"] = sorts

	sortDrivers(rep.Drivers, query.Sort)
	rows := make([]driverRow, 0, len(rep.Drivers))
	for _, d := range rep.Drivers {
		row := newDriverRow(d)
		row.URL = query.driverURL(d.UserID)
		rows = append(rows, row)
	}
	data["Drivers"] = rows
	data["Tiles"] = newDriverTiles(rep.Drivers)
	return data, http.StatusOK, nil
}

// reportDriversPage renders the Drivers view of Analytics.
func (ui *AdminUI) reportDriversPage(w http.ResponseWriter, r *http.Request) {
	data, status, err := reportDriversView(r.Context(), ui.reports, &ui.overview, r.URL.Query())
	if err != nil {
		slog.Error("analytics: work out a driver report", "date", r.URL.Query().Get("date"), "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	ui.renderAdmin(w, r, status, "report_drivers.html", data)
}
