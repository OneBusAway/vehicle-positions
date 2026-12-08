package admin

import (
	"bytes"
	"context"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/web"
)

// accountName is the name lookup of a driver's page: the fixture's accounts,
// and no account for any other id.
func accountName(id int64) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		if name, ok := reportingtest.DriverNames[id]; ok {
			return name, nil
		}
		return "", store.ErrUserNotFound
	}
}

// driverView is the page of the driver with user id over the four weeks of
// reportingtest.DriverMonthRuns, or over r's days when r is not nil.
func driverView(t *testing.T, r *reporting.ServiceReporter, id int64, query string) (map[string]interface{}, int) {
	t.Helper()
	if r == nil {
		r, _, _ = reportertest.NewDriverReporter(t)
	}
	q, err := url.ParseQuery(query)
	require.NoError(t, err)
	data, status, err := reportDriverView(context.Background(), r, &overviewReports{}, id, accountName(id), q)
	require.NoError(t, err)
	r.WaitForSaves()
	return data, status
}

// renderDriverContent renders a driver's page's content block, without the
// layout around it.
func renderDriverContent(t *testing.T, data map[string]interface{}) string {
	t.Helper()
	tmpl, err := template.New("").Funcs(template.FuncMap{"asset": embeddedAssets(t).url}).ParseFS(web.Files, "templates/layout/parts.html", "templates/views/report_driver.html")
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&buf, "content", data))
	return buf.String()
}

func TestReportDriverView_FourWeeks(t *testing.T) {
	data, status := driverView(t, nil, 2, "days=28")
	require.Equal(t, http.StatusOK, status)

	assert.Equal(t, "Brian over the last 28 days", data["Headline"])
	assert.Equal(t, "On time at 66.7% of 120 stops, 22.2 points below the other drivers on the same routes at the same hours. "+
		"Left the first stop early on 40 of 40 trips. Times are America/Los_Angeles time.", data["Lede"])
	assert.Equal(t, "/admin/reports/drivers?days=28", data["BackURL"])
	assert.Equal(t, "/admin/trips?q=Brian", data["TripsURL"])
	assert.Equal(t, "2026-09-03", data["Date"])

	against := driverAgainst{Compared: true, Points: "\u221222.2 points", Basis: "66.7% against 88.9%, below the others", Marked: true}
	assert.Equal(t, driverPageTiles{
		OnTime: "66.7%", Split: reporting.OnTimeSplit{Known: true, Percent: 67, Early: 33},
		Against: against, AgainstFigure: "\u221222.2", AgainstUnit: "points",
		FirstEarly: 40, FirstKnown: 40,
		TripsRun: 40,
	}, data["Tiles"])

	// He drove on each of the twenty weekdays, two trips a day.
	days := data["Days"].([]driverDayRow)
	require.Len(t, days, 20)
	assert.Equal(t, driverDayRow{Day: "Fri 7 Aug", URL: "/admin/reports/drivers/2?date=2026-08-07&range=day", TripsRun: 2, OnTime: "66.7%", Others: "88.9%"}, days[0])
	assert.Equal(t, "Thu 3 Sep", days[19].Day)
	trend := data["Trend"].(*driverTrend)
	require.NotNil(t, trend)
	assert.True(t, trend.Others)
	assert.Equal(t, "On time by day, Brian, 7 Aug to 3 Sep", trend.Chart.Name)
	assert.Len(t, trend.Chart.Hits, 28, "a day he did not drive on is still a day of the chart")

	routes := data["Routes"].([]driverRouteRow)
	require.Len(t, routes, 1)
	assert.Equal(t, "R6", routes[0].Badge.ID)
	assert.Equal(t, 40, routes[0].TripsRun)
	assert.Equal(t, [3]string{"66.7%", "33.3%", "0.0%"}, [3]string{routes[0].OnTime, routes[0].EarlyShare, routes[0].LateShare})
	assert.Equal(t, against, routes[0].Against, "on his one route he stands as he does in all")
}

func TestReportDriverView_Rendered(t *testing.T) {
	data, _ := driverView(t, nil, 2, "days=28")
	html := renderDriverContent(t, data)

	assert.Contains(t, html, `<a class="back" href="/admin/reports/drivers?days=28">`)
	assert.Contains(t, html, `<h2 class="h1">Brian over the last 28 days</h2>`)
	assert.Contains(t, html, `href="/admin/trips?q=Brian"`)
	assert.Contains(t, html, `<span class="tile-value tone-warn">`+"\u2212"+`22.2<span class="tile-unit">points</span></span><span class="sr-only">Well below the others.</span>`)
	assert.Contains(t, html, `<span class="count-up" data-count="40">40</span><span class="tile-unit">of 40 left early</span>`)
	assert.Contains(t, html, `aria-label="On time by day, Brian, 7 Aug to 3 Sep"`)
	assert.Contains(t, html, "Other drivers, same routes and hours")
	assert.Contains(t, html, "(other drivers: ", "a day's tip names the line behind")
	assert.NotContains(t, html, "(before: ")
	assert.Contains(t, html, `<a class="row-link" href="/admin/reports/drivers/2?date=2026-08-07&amp;range=day">Fri 7 Aug</a>`)
	assert.Contains(t, html, "Against this route")
	assert.Contains(t, html, "A difference is shown from 10 trips and 50 such stops.")
	assert.Contains(t, html, `<form class="range-bar" method="get">`, "the form posts back to the driver's own page")

	// Chege is as far below, over too few trips to mark.
	data, _ = driverView(t, nil, 3, "days=28")
	assert.Equal(t, "On time at 66.7% of 60 stops, 16.6 points below the other drivers on the same routes at the same hours. "+
		"Left the first stop early on 0 of 20 trips. Times are America/Los_Angeles time.", data["Lede"])
	html = renderDriverContent(t, data)
	assert.Contains(t, html, `<span class="tile-value">`+"\u2212"+`16.6<span class="tile-unit">points</span></span>`)
	assert.NotContains(t, html, "tone-warn")

	data, _ = driverView(t, nil, 1, "days=28")
	assert.Contains(t, data["Lede"], "On time at 100.0% of 120 stops, 33.3 points above the other drivers")
	assert.Contains(t, renderDriverContent(t, data), `<span class="tile-value">&#43;33.3<span class="tile-unit">points</span></span>`)
}

// TestReportDriverView_NobodyToCompareWith: Dalia drove one day, a route no
// other driver was on and a trip in frequencies.txt.
func TestReportDriverView_NobodyToCompareWith(t *testing.T) {
	data, status := driverView(t, nil, 4, "days=28")
	require.Equal(t, http.StatusOK, status)

	assert.Equal(t, "Dalia over the last 28 days", data["Headline"])
	assert.Equal(t, "On time at 100.0% of 3 stops. Left the first stop early on 0 of 1 trip. Times are America/Los_Angeles time.", data["Lede"])
	tiles := data["Tiles"].(driverPageTiles)
	assert.Equal(t, driverAgainst{Text: "No other driver to compare with", Sub: "on the same routes at the same hours"}, tiles.Against)
	assert.Equal(t, 2, tiles.TripsRun)

	days := data["Days"].([]driverDayRow)
	require.Len(t, days, 1, "only the day she drove on")
	assert.Equal(t, driverDayRow{Day: "Wed 2 Sep", URL: "/admin/reports/drivers/4?date=2026-09-02&range=day", TripsRun: 2, OnTime: "100.0%"}, days[0])
	trend := data["Trend"].(*driverTrend)
	require.NotNil(t, trend)
	assert.False(t, trend.Others)
	assert.Len(t, trend.Chart.Dots, 1, "one day with a figure is a dot")

	routes := data["Routes"].([]driverRouteRow)
	require.Len(t, routes, 2)
	assert.Equal(t, driverAgainst{Text: "No other driver to compare with", Sub: "on this route at the same hours"}, routes[0].Against)
	assert.Equal(t, "R7", routes[1].Badge.ID)
	assert.Empty(t, routes[1].OnTime, "a trip in frequencies.txt has no stop judged")
	assert.Equal(t, driverAgainst{Text: "No stop to compare", Sub: "none of their stops has a known time"}, routes[1].Against)

	html := renderDriverContent(t, data)
	assert.Contains(t, html, `<span class="tile-value muted">None</span><span class="tile-note">No other driver to compare with: on the same routes at the same hours</span>`)
	assert.NotContains(t, html, "Other drivers, same routes and hours")
	assert.Contains(t, html, "no stop judged")
}

func TestReportDriverView_ADay(t *testing.T) {
	data, status := driverView(t, nil, 2, "date=2026-09-02&range=day")
	require.Equal(t, http.StatusOK, status)

	assert.Equal(t, "Brian on Wednesday 2 September", data["Headline"])
	assert.Equal(t, "On time at 66.7% of 6 stops. Left the first stop early on 2 of 2 trips. Times are America/Los_Angeles time.", data["Lede"])
	assert.Nil(t, data["Days"])
	assert.Nil(t, data["Trend"])
	assert.Equal(t, 2, data["Tiles"].(driverPageTiles).TripsRun)
	html := renderDriverContent(t, data)
	assert.NotContains(t, html, "On time by day")
	assert.NotContains(t, html, "Choose a day")
	assert.Contains(t, html, `id="dr-trips"`)
	assert.Contains(t, html, `<input type="hidden" name="range" value="day">`)

	r, _, _ := reportertest.NewDriverReporter(t)
	r.SetClock(func() time.Time { return time.Date(2026, 9, 2, 19, 0, 0, 0, time.UTC) })
	data, _ = driverView(t, r, 2, "date=2026-09-02&range=day")
	assert.Equal(t, "Brian so far today", data["Headline"])
	assert.Nil(t, data["NextURL"])
}

// TestReportDriverView_NoTripInTheDays: a driver with an account and no trip
// in the days asked for has a page that says so, and an id with neither has
// none.
func TestReportDriverView_NoTripInTheDays(t *testing.T) {
	data, status := driverView(t, nil, 4, "date=2026-08-20")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "Dalia ran no scheduled trip over the 7 days to Thursday 20 August", data["Headline"])
	assert.Equal(t, "Times are America/Los_Angeles time.", data["Lede"])
	assert.Nil(t, data["Tiles"], "nothing is worked out for a driver with no trip")
	assert.Nil(t, data["Routes"])
	html := renderDriverContent(t, data)
	assert.Contains(t, html, "Dalia ran no scheduled trip on these days. Choose another day or period above.")
	assert.NotContains(t, html, "an-tiles")
	assert.Contains(t, html, `href="/admin/reports/drivers/4?date=2026-08-20&amp;days=28"`, "the period can still be changed")

	r, _, _ := reportertest.NewDriverReporter(t)
	r.SetClock(func() time.Time { return time.Date(2026, 9, 5, 19, 0, 0, 0, time.UTC) })
	data, _ = driverView(t, r, 4, "date=2026-09-05&range=day")
	assert.Equal(t, "Dalia has run no scheduled trip yet today", data["Headline"])

	_, status = driverView(t, nil, 99, "days=28")
	assert.Equal(t, http.StatusNotFound, status)
}

// A driver whose account is gone still has the trips they ran.
func TestReportDriverView_AccountGone(t *testing.T) {
	r, store, _ := reportertest.NewDriverReporter(t)
	store.Names = map[int64]string{1: "Asha", 2: "Brian", 4: "Dalia"}

	q := url.Values{"days": {"28"}}
	data, status, err := reportDriverView(context.Background(), r, &overviewReports{}, 3, func(context.Context) (string, error) {
		require.FailNow(t, "the name of a driver in the report was looked up again")
		return "", nil
	}, q)
	require.NoError(t, err)
	r.WaitForSaves()
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "Driver 3 over the last 28 days", data["Headline"])
}

func TestReportDriverView_ALookupErrorIsTheCallers(t *testing.T) {
	r, _, _ := reportertest.NewDriverReporter(t)
	_, _, err := reportDriverView(context.Background(), r, &overviewReports{}, 99, func(context.Context) (string, error) {
		return "", assert.AnError
	}, url.Values{})
	assert.ErrorIs(t, err, assert.AnError)
	r.WaitForSaves()

	store := &reportertest.Store{NamesErr: assert.AnError}
	ix := reportingtest.TimetableFixtureIndex(t)
	store.Trips, store.Trails = reportingtest.DriverTrips(t, ix, 1, reportingtest.DriverMonthRuns())
	failing := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	failing.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	_, _, err = reportDriverView(context.Background(), failing, &overviewReports{}, 2, accountName(2), url.Values{})
	assert.ErrorIs(t, err, assert.AnError)
	failing.WaitForSaves()
}

// TestReportDriverView_Links: the period and the days either side stay on the
// driver, and the way back keeps the days and the order the list was in.
func TestReportDriverView_Links(t *testing.T) {
	data, _ := driverView(t, nil, 2, "date=2026-08-20&days=28&sort=difference")
	assert.Equal(t, []analyticsLink{
		{Label: "Day", URL: "/admin/reports/drivers/2?date=2026-08-20&range=day&sort=difference"},
		{Label: "7 days", URL: "/admin/reports/drivers/2?date=2026-08-20&sort=difference"},
		{Label: "28 days", URL: "/admin/reports/drivers/2?date=2026-08-20&days=28&sort=difference", Current: true},
	}, data["Range"])
	assert.Equal(t, "/admin/reports/drivers/2?date=2026-07-23&days=28&sort=difference", data["PrevURL"])
	assert.Equal(t, "/admin/reports/drivers/2?date=2026-09-04&days=28&sort=difference", data["NextURL"])
	assert.Equal(t, "/admin/reports/drivers?date=2026-08-20&days=28&sort=difference", data["BackURL"])
	days := data["Days"].([]driverDayRow)
	require.NotEmpty(t, days)
	assert.Equal(t, "/admin/reports/drivers/2?date=2026-08-07&range=day&sort=difference", days[0].URL)
	html := renderDriverContent(t, data)
	assert.Contains(t, html, `<input type="hidden" name="sort" value="difference">`)
	assert.Contains(t, html, `<input type="hidden" name="days" value="28">`)

	data, _ = driverView(t, nil, 2, "")
	assert.Equal(t, "/admin/reports/drivers", data["BackURL"])
	assert.Equal(t, "/admin/reports/drivers/2?range=day", data["Range"].([]analyticsLink)[0].URL)
	assert.Equal(t, "/admin/reports/drivers/2?date=2026-08-27", data["PrevURL"])
}

func TestReportDriverView_ADateThatCannotBeRead(t *testing.T) {
	data, status := driverView(t, nil, 2, "date=13-11-2026&days=28")
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "That date could not be read", data["Headline"])
	html := renderDriverContent(t, data)
	assert.Contains(t, html, "Date must be YYYY-MM-DD.")
	assert.Contains(t, html, `<a class="back" href="/admin/reports/drivers?days=28">`, "the way back does not carry the bad date")
	assert.Contains(t, html, `value="13-11-2026"`)
	assert.NotContains(t, html, "<table")
}

func TestReportDriverView_NoSchedule(t *testing.T) {
	_, store, _ := reportertest.NewDriverReporter(t)
	none := reporting.NewServiceReporter(store, func() *rider.Index { return nil }, reportertest.Settings)

	data, status := driverView(t, none, 2, "")
	assert.Equal(t, http.StatusServiceUnavailable, status)
	html := renderDriverContent(t, data)
	assert.Contains(t, html, "The GTFS schedule has not loaded")
	assert.NotContains(t, html, "range-bar")
	assert.Zero(t, store.Reads)
}

// A driver's name is typed by an admin, and the page must show it as text.
func TestReportDriverView_ANameIsEscaped(t *testing.T) {
	r, store, _ := reportertest.NewDriverReporter(t)
	store.Names = map[int64]string{1: "Asha", 2: `<script>alert(1)</script>`, 3: "Chege", 4: "Dalia"}

	data, _ := driverView(t, r, 2, "days=28")
	html := renderDriverContent(t, data)
	assert.NotContains(t, html, "<script>alert(1)</script>")
	assert.Contains(t, html, "&lt;script&gt;alert(1)&lt;/script&gt; over the last 28 days")
	assert.Equal(t, "/admin/trips?q=%3Cscript%3Ealert%281%29%3C%2Fscript%3E", data["TripsURL"])
}

func TestDriverLede(t *testing.T) {
	share := func(p float64) *float64 { return &p }
	compared := func(points float64) reporting.DriverComparison {
		return reporting.DriverComparison{Status: reporting.DriverCompared, OnTimePercent: share(80), OthersOnTimePercent: share(80 - points), DifferencePoints: share(points)}
	}
	base := reporting.DriverPeriod{TripsRun: 12, StopsOnTime: 40, StopsEarly: 5, StopsLate: 5, OnTimePercent: share(80), FirstStopsOnTime: 11, FirstStopsEarly: 1}
	with := func(c reporting.DriverComparison) reporting.DriverPeriod {
		d := base
		d.Comparison = c
		return d
	}
	const first, times = " Left the first stop early on 1 of 12 trips.", " Times are Africa/Nairobi time."
	tests := []struct {
		name string
		d    reporting.DriverPeriod
		want string
	}{
		{"above", with(compared(6)), "On time at 80.0% of 50 stops, 6.0 points above the other drivers on the same routes at the same hours." + first + times},
		{"one point below", with(compared(-1)), "On time at 80.0% of 50 stops, 1.0 point below the other drivers on the same routes at the same hours." + first + times},
		{"level", with(compared(0)), "On time at 80.0% of 50 stops, level with the other drivers on the same routes at the same hours." + first + times},
		{"not compared", with(reporting.DriverComparison{Status: reporting.DriverTooFewTrips}), "On time at 80.0% of 50 stops." + first + times},
		{"no first stop known", reporting.DriverPeriod{TripsRun: 1, StopsOnTime: 1, OnTimePercent: share(100)}, "On time at 100.0% of 1 stop." + times},
		{"nothing known", reporting.DriverPeriod{TripsRun: 3, StopsUnknown: 9}, "None of their stops has a known time." + times},
		{"no trip", reporting.DriverPeriod{}, "Times are Africa/Nairobi time."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, driverLede(tt.d, "Africa/Nairobi"))
		})
	}
}

// The list's rows open their drivers, over the same days and in the order
// the list is in.
func TestReportDriversView_RowsOpenTheirDrivers(t *testing.T) {
	data, _ := driversView(t, nil, "date=2026-09-03&days=28&sort=on_time")
	assert.Equal(t, "/admin/reports/drivers/2?date=2026-09-03&days=28&sort=on_time", driverRowOf(t, data, "Brian").URL)
	html := renderDriversContent(t, data)
	assert.Contains(t, html, `<a class="row-link" href="/admin/reports/drivers/2?date=2026-09-03&amp;days=28&amp;sort=on_time">Brian</a>`)
	assert.Contains(t, html, `<a class="icon-btn" href="/admin/reports/drivers/4?date=2026-09-03&amp;days=28&amp;sort=on_time" aria-label="Dalia">`)

	data, _ = driversView(t, nil, "")
	assert.Equal(t, "/admin/reports/drivers/1", driverRowOf(t, data, "Asha").URL)
}

// TestReportDriverView_TheTripsOfADay: a day lists the driver's trips, each
// judged on their own vehicle and open to its page; a longer period lists
// none.
func TestReportDriverView_TheTripsOfADay(t *testing.T) {
	data, _ := driverView(t, nil, 2, "date=2026-09-02&range=day")
	trips := data["Trips"].([]driverTripRow)
	require.Len(t, trips, 2)
	// He leaves 07:07 for 07:10 and is 30 m out 6 s later; he is 30 m short
	// of the last stop at 07:19:44 for 07:20.
	assert.Equal(t, driverTripRow{
		Badge: tripRoute{ID: "R6", Name: "6", LongName: "Peak by timetable"}, Trip: "6C", Headsign: "North",
		Scheduled: "07:10 to 07:20", Vehicle: "Bus Brian",
		Departure: reportDeviation{Text: "2:54 early", Tone: "early", Signed: "-2:54"},
		Arrival:   reportDeviation{Text: "0:16 early", Tone: "on-time", Signed: "-0:16"},
		OnTime:    2, Known: 3, Starts: 1, URL: "/admin/trips/93",
	}, trips[0])
	assert.Equal(t, [2]string{"6E", "07:30 to 07:40"}, [2]string{trips[1].Trip, trips[1].Scheduled}, "in the order they leave")

	html := renderDriverContent(t, data)
	assert.Contains(t, html, `<a class="row-link" href="/admin/trips/93">6C</a>`)
	assert.Contains(t, html, `<span class="pill pill-early">2:54 early</span>`)
	assert.Contains(t, html, `2 of 3<span class="only-phone muted"> stops on time</span>`)
	assert.Contains(t, html, `<a class="icon-btn" href="/admin/trips/94" aria-label="Trip 6E">`)

	// Dalia's second trip is in frequencies.txt, which no run is judged by.
	data, _ = driverView(t, nil, 4, "date=2026-09-02&range=day")
	trips = data["Trips"].([]driverTripRow)
	require.Len(t, trips, 2)
	assert.Equal(t, "T1", trips[0].Trip)
	assert.Equal(t, [2]int{3, 3}, [2]int{trips[0].OnTime, trips[0].Known})
	assert.Equal(t, driverTripRow{Badge: tripRoute{ID: "R7", Name: "7", LongName: "Mixed"}, Trip: "7F", Headsign: "North", Vehicle: "Bus Dalia", Starts: 1, URL: "/admin/trips/102"}, trips[1])
	html = renderDriverContent(t, data)
	assert.Contains(t, html, `<span class="muted">Runs by frequency</span>`)
	assert.Contains(t, html, `<span class="muted">no stop judged</span>`)
	assert.NotContains(t, html, "counted as one trip", "no trip of hers was started again")

	data, _ = driverView(t, nil, 2, "date=2026-09-02")
	assert.Nil(t, data["Trips"])
	assert.NotContains(t, renderDriverContent(t, data), `id="dr-trips"`)
}

func TestNewDriverTrend(t *testing.T) {
	share := func(p float64) *float64 { return &p }
	days := []reporting.DriverDayPeriod{
		{Date: "2026-09-01", TripsRun: 2, OnTimePercent: share(80), OthersOnTimePercent: share(90)},
		{Date: "2026-09-02"},
		{Date: "2026-09-03", TripsRun: 2, OnTimePercent: share(70), OthersOnTimePercent: share(95)},
	}
	labels, own := []string{"1 Sep", "2 Sep", "3 Sep"}, []*float64{share(80), nil, share(70)}
	o := lineChartOptions{Name: "On time by day, Asha, 1 Sep to 3 Sep", Min: 60, Max: 100, PrevLabel: "other drivers"}
	tips := func(c lineChartView) []string {
		out := make([]string, 0, len(c.Hits))
		for _, hit := range c.Hits {
			out = append(out, hit.Tip)
		}
		return out
	}

	trend := newDriverTrend("Asha", days)
	require.NotNil(t, trend)
	assert.True(t, trend.Others)
	assert.Equal(t, newLineChart(labels, own, []*float64{share(90), nil, share(95)}, o), trend.Chart)
	assert.NotEmpty(t, trend.Chart.PrevPath, "the other drivers are the line behind")
	// The second figure under the pointer is the other drivers', and is
	// not read as the driver's own days before.
	assert.Equal(t, []string{
		"1 Sep|80% (other drivers: 90%)",
		"2 Sep|no figure (other drivers: no figure)",
		"3 Sep|70% (other drivers: 95%)",
	}, tips(trend.Chart))

	// With nobody beside the driver on any day there is one line, and no
	// second figure under the pointer.
	for i := range days {
		days[i].OthersOnTimePercent = nil
	}
	trend = newDriverTrend("Asha", days)
	require.NotNil(t, trend)
	assert.False(t, trend.Others)
	assert.Equal(t, newLineChart(labels, own, nil, o), trend.Chart)
	assert.Equal(t, []string{"1 Sep|80%", "2 Sep|no figure", "3 Sep|70%"}, tips(trend.Chart))

	// The floor drops with the lowest day, the others' days included.
	days[0].OnTimePercent, days[2].OthersOnTimePercent = share(41), share(30)
	assert.Equal(t, "20%", newDriverTrend("Asha", days).Chart.Grid[0].Label)

	// A driver who ran only trips in frequencies.txt has no day to draw.
	assert.Nil(t, newDriverTrend("Asha", []reporting.DriverDayPeriod{{Date: "2026-09-01", TripsRun: 2}, {Date: "2026-09-02", TripsRun: 1}}))
}

// TestDriverTripRows: a driver's trips of a day are in the order they are
// scheduled to leave, whatever their routes, and a trip two drivers ran is in
// each one's list with what their own vehicle did.
func TestDriverTripRows(t *testing.T) {
	ix := reportingtest.TimetableFixtureIndex(t)
	trips, trails := reportingtest.DriverTrips(t, ix, 1, reportingtest.DriverDayRuns)
	r := reporting.NewServiceReporter(&reportertest.Store{Trips: trips, Trails: trails}, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	r.WaitForSaves()
	day := time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)

	asha := driverTripRows(ix, rep, 1, day)
	names := make([]string, 0, len(asha))
	for _, row := range asha {
		names = append(names, row.Trip)
	}
	assert.Equal(t, []string{"6B", "T1", "7F", "RE"}, names, "route 6 at 07:00 comes before route 1 at 08:00")
	// She drove 6B to its second stop, and Chege took it to the last.
	assert.Equal(t, [3]int{2, 2, 0}, [3]int{asha[0].OnTime, asha[0].Known, asha[0].NoReport})
	assert.Equal(t, "on-time", asha[0].Departure.Tone)
	assert.Equal(t, "unknown", asha[0].Arrival.Tone)

	chege := driverTripRows(ix, rep, 3, day)
	require.Len(t, chege, 1)
	assert.Equal(t, "6B", chege[0].Trip)
	assert.Equal(t, [3]int{0, 1, 0}, [3]int{chege[0].OnTime, chege[0].Known, chege[0].NoReport})
	assert.Equal(t, "unknown", chege[0].Departure.Tone)
	assert.Equal(t, "late", chege[0].Arrival.Tone)
	assert.NotEqual(t, asha[0].URL, chege[0].URL, "each opens their own trip")

	assert.Empty(t, driverTripRows(ix, rep, 99, day))
}

// TestReportDriverView_ATripStartedAgain: Asha ends 6B past ST2 and starts it
// again in the spare vehicle, two driver trips of one scheduled trip. Her day
// lists the trip once, with the figures of the two runs together, and says
// it was started twice; the row opens her first run. Her two runs of 7F, a
// trip in frequencies.txt, are two trips run and two rows.
func TestReportDriverView_ATripStartedAgain(t *testing.T) {
	ix := reportingtest.TimetableFixtureIndex(t)
	trips, trails := reportingtest.DriverTrips(t, ix, 1, []reportingtest.DriverRun{
		{UserID: 1, TripID: "6B", Legs: func(*rider.TripInfo) []reportingtest.ReportLeg {
			return []reportingtest.ReportLeg{
				{At: reportingtest.HMS(6, 57, 0), Along: 0}, {At: reportingtest.HMS(7, 0, 0), Along: 0},
				{At: reportingtest.HMS(7, 1, 40), Along: 500}, {At: reportingtest.HMS(7, 5, 0), Along: 500}, {At: reportingtest.HMS(7, 5, 40), Along: 700},
			}
		}},
		{UserID: 1, TripID: "6B", Legs: func(trip *rider.TripInfo) []reportingtest.ReportLeg {
			return []reportingtest.ReportLeg{
				{At: reportingtest.HMS(7, 20, 0), Along: 650}, {At: reportingtest.HMS(7, 21, 10), Along: trip.Shape.Length}, {At: reportingtest.HMS(7, 23, 0), Along: trip.Shape.Length},
			}
		}},
		{UserID: 1, TripID: "7F", Legs: reportingtest.North(reportingtest.HMS(8, 20, 0), reportingtest.HMS(8, 25, 0))},
		{UserID: 1, TripID: "7F", Legs: reportingtest.North(reportingtest.HMS(8, 40, 0), reportingtest.HMS(8, 45, 0))},
	})
	trips[1].VehicleID, trips[1].VehicleLabel = "bus-spare", "Bus Spare"
	r := reporting.NewServiceReporter(&reportertest.Store{Trips: trips, Trails: trails}, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })

	data, status := driverView(t, r, 1, "date=2026-09-02&range=day")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, 3, data["Tiles"].(driverPageTiles).TripsRun, "6B once and 7F twice")
	rows := data["Trips"].([]driverTripRow)
	require.Len(t, rows, 3, "a row for each trip run")

	b6 := rows[0]
	assert.Equal(t, [2]string{"6B", "Bus Asha, Bus Spare"}, [2]string{b6.Trip, b6.Vehicle})
	assert.Equal(t, 2, b6.Starts)
	assert.Equal(t, "/admin/trips/1", b6.URL)
	// She left the first stop on time on the first run and reached the last
	// stop late on the second.
	assert.Equal(t, [3]int{2, 3, 0}, [3]int{b6.OnTime, b6.Known, b6.NoReport})
	assert.Equal(t, "on-time", b6.Departure.Tone)
	assert.Equal(t, "late", b6.Arrival.Tone)

	assert.Equal(t, [2]string{"7F", "7F"}, [2]string{rows[1].Trip, rows[2].Trip})
	assert.Equal(t, [2]int{1, 1}, [2]int{rows[1].Starts, rows[2].Starts})
	assert.Equal(t, [2]string{"/admin/trips/3", "/admin/trips/4"}, [2]string{rows[1].URL, rows[2].URL})

	html := renderDriverContent(t, data)
	assert.Equal(t, 1, strings.Count(html, `<span class="sub">Started 2 times, counted as one trip</span>`))
	assert.Equal(t, 1, strings.Count(html, `aria-label="Trip 6B"`), "the second run has no row of its own")
	assert.NotContains(t, html, `href="/admin/trips/2"`)

	// A trip the same vehicle ran both times names it once.
	trips[1].VehicleID, trips[1].VehicleLabel = trips[0].VehicleID, trips[0].VehicleLabel
	same := reporting.NewServiceReporter(&reportertest.Store{Trips: trips, Trails: trails}, func() *rider.Index { return ix }, reportertest.Settings)
	same.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	data, _ = driverView(t, same, 1, "date=2026-09-02&range=day")
	rows = data["Trips"].([]driverTripRow)
	require.Len(t, rows, 3)
	assert.Equal(t, "Bus Asha", rows[0].Vehicle)
	assert.Equal(t, 2, rows[0].Starts)
}
