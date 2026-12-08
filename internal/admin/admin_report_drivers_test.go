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
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/web"
)

// driversView is the Drivers view of the four weeks of
// reportingtest.DriverMonthRuns, or of r when it is not nil.
func driversView(t *testing.T, r *reporting.ServiceReporter, query string) (map[string]interface{}, int) {
	t.Helper()
	if r == nil {
		r, _, _ = reportertest.NewDriverReporter(t)
	}
	q, err := url.ParseQuery(query)
	require.NoError(t, err)
	data, status, err := reportDriversView(context.Background(), r, &overviewReports{}, q)
	require.NoError(t, err)
	r.WaitForSaves()
	return data, status
}

// renderDriversContent renders the Drivers view's content block, without
// the layout around it.
func renderDriversContent(t *testing.T, data map[string]interface{}) string {
	t.Helper()
	tmpl, err := template.New("").Funcs(template.FuncMap{"asset": embeddedAssets(t).url}).ParseFS(web.Files, "templates/layout/parts.html", "templates/views/report_drivers.html")
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&buf, "content", data))
	return buf.String()
}

// driverRowOf is the row of the driver named name.
func driverRowOf(t *testing.T, data map[string]interface{}, name string) driverRow {
	t.Helper()
	for _, row := range data["Drivers"].([]driverRow) {
		if row.Name == name {
			return row
		}
	}
	require.FailNow(t, "no row for "+name)
	return driverRow{}
}

// driverTableRow is the table row of html that names name.
func driverTableRow(t *testing.T, html, name string) string {
	t.Helper()
	for _, row := range strings.Split(html, "<tr>")[1:] {
		if strings.Contains(row, ">"+name+"<") {
			return row
		}
	}
	require.FailNow(t, "no table row for "+name)
	return ""
}

func TestReportDriversView_FourWeeks(t *testing.T) {
	data, status := driversView(t, nil, "days=28")
	require.Equal(t, http.StatusOK, status)

	assert.Equal(t, "4 drivers ran 102 trips over the last 28 days", data["Headline"])
	assert.Contains(t, data["Lede"], "Each driver is set beside the other drivers")
	assert.Contains(t, data["Lede"], "Times are America/Los_Angeles time.")
	assert.Equal(t, "2026-09-03", data["Date"], "yesterday when no date is asked for")

	// 243 stops on time, 40 early and 20 late; 40 of 101 first stops left
	// early.
	assert.Equal(t, driverTiles{
		Drivers: 4, Compared: 3,
		Split:           reporting.OnTimeSplit{Known: true, Percent: 80, Early: 13, Late: 7},
		FirstEarlyShare: 40, FirstEarly: 40, FirstKnown: 101,
		Stops: 303,
	}, data["Tiles"])

	rows := data["Drivers"].([]driverRow)
	require.Len(t, rows, 4)
	assert.Equal(t, driverRow{
		Name: "Asha", URL: "/admin/reports/drivers/1?days=28", TripsRun: 40,
		OnTime: "100.0%", EarlyShare: "0.0%", LateShare: "0.0%", Unknown: "0.0%",
		Split:      reporting.OnTimeSplit{Known: true, Percent: 100},
		FirstEarly: 0, FirstKnown: 40,
		Against: driverAgainst{Compared: true, Points: "+33.3 points", Basis: "100.0% against 66.7%, above the others"},
	}, rows[0])
	brian := rows[1]
	assert.Equal(t, [2]int{40, 40}, [2]int{brian.FirstEarly, brian.FirstKnown})
	assert.Equal(t, driverAgainst{Compared: true, Points: "\u221222.2 points", Basis: "66.7% against 88.9%, below the others", Marked: true}, brian.Against)
	assert.Equal(t, driverAgainst{Compared: true, Points: "\u221216.6 points", Basis: "66.7% against 83.3%, below the others"}, rows[2].Against,
		"Chege is as far below, over too few trips to mark")
	assert.Equal(t, driverAgainst{Text: "No other driver to compare with", Sub: "on the same routes at the same hours"}, rows[3].Against)
}

func TestReportDriversView_Rendered(t *testing.T) {
	data, _ := driversView(t, nil, "days=28")
	html := renderDriversContent(t, data)

	assert.Contains(t, html, `<h2 class="h1">4 drivers ran 102 trips over the last 28 days</h2>`)
	assert.Contains(t, html, "3 with enough trips to compare")
	assert.Contains(t, html, "40 of 101 departures more than 1 min ahead")
	assert.Contains(t, html, "0 of 303 stops")
	assert.Contains(t, html, "It is shown from 10 trips and 50 such stops, and marked when it is 10 points or more below over 30 trips or more.")

	brian := driverTableRow(t, html, "Brian")
	assert.Contains(t, brian, `<b class="num tone-warn" style="font-weight:500">`+"\u2212"+`22.2 points</b>`)
	assert.Contains(t, brian, "well below the others", "the mark is said, not only coloured")
	assert.Contains(t, brian, `40 <span class="muted">of 40</span>`)
	assert.Contains(t, brian, `aria-label="33% early, 67% on time, 0% late"`)
	chege := driverTableRow(t, html, "Chege")
	assert.Contains(t, chege, `<b class="num" style="font-weight:500">`+"\u2212"+`16.6 points</b>`)
	assert.NotContains(t, chege, "tone-warn")
	asha := driverTableRow(t, html, "Asha")
	assert.Contains(t, asha, `<b class="num" style="font-weight:500">&#43;33.3 points</b>`, "a driver above the others is not coloured")
	assert.Contains(t, driverTableRow(t, html, "Dalia"), `<span class="muted">No other driver to compare with</span><span class="sub">on the same routes at the same hours</span>`)
}

// TestReportDriversView_Against: what the cell says for each thing a
// comparison can find.
func TestReportDriversView_Against(t *testing.T) {
	share := func(p float64) *float64 { return &p }
	compared := func(own, others float64, marked bool) reporting.DriverComparison {
		return reporting.DriverComparison{
			Status: reporting.DriverCompared, OnTimePercent: share(own), OthersOnTimePercent: share(others),
			DifferencePoints: share(own - others), Marked: marked,
		}
	}
	tests := []struct {
		name string
		c    reporting.DriverComparison
		want driverAgainst
	}{
		{"above", compared(88, 82, false), driverAgainst{Compared: true, Points: "+6.0 points", Basis: "88.0% against 82.0%, above the others"}},
		{"below and marked", compared(71, 83, true), driverAgainst{Compared: true, Points: "\u221212.0 points", Basis: "71.0% against 83.0%, below the others", Marked: true}},
		{"one point", compared(83, 82, false), driverAgainst{Compared: true, Points: "+1.0 point", Basis: "83.0% against 82.0%, above the others"}},
		{"level", compared(82, 82, false), driverAgainst{Compared: true, Points: "Level", Basis: "82.0% against 82.0%, the same as the others"}},
		{"too few trips", reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 7, Stops: 60}, driverAgainst{Text: "Too few trips to compare", Sub: "7 trips to compare, 10 needed"}},
		{"one trip", reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 1, Stops: 3}, driverAgainst{Text: "Too few trips to compare", Sub: "1 trip to compare, 10 needed"}},
		{"too few stops", reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 12, Stops: 41}, driverAgainst{Text: "Too few trips to compare", Sub: "41 stops to compare, 50 needed"}},
		{"too few others", reporting.DriverComparison{Status: reporting.DriverTooFewOthers, Trips: 12, Stops: 60, OthersStops: 30}, driverAgainst{Text: "Too few trips by other drivers", Sub: "30 stops of theirs to compare, 50 needed"}},
		{"no other driver", reporting.DriverComparison{Status: reporting.DriverNoOthers}, driverAgainst{Text: "No other driver to compare with", Sub: "on the same routes at the same hours"}},
		{"nothing judged", reporting.DriverComparison{Status: reporting.DriverNothingJudged}, driverAgainst{Text: "No stop to compare", Sub: "none of their stops has a known time"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, newDriverAgainst(tt.c))
		})
	}
}

func TestReportDriversView_AWeek(t *testing.T) {
	data, status := driversView(t, nil, "date=2026-09-03")
	require.Equal(t, http.StatusOK, status)

	assert.Equal(t, "4 drivers ran 27 trips over the last 7 days", data["Headline"])
	assert.Equal(t, driverAgainst{Text: "Too few trips to compare", Sub: "30 stops to compare, 50 needed"}, driverRowOf(t, data, "Asha").Against)
	assert.Equal(t, 0, data["Tiles"].(driverTiles).Compared)
	assert.Contains(t, renderDriversContent(t, data), "0 with enough trips to compare")
}

func TestReportDriversView_ADay(t *testing.T) {
	data, status := driversView(t, nil, "date=2026-09-02&range=day")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "4 drivers ran 7 trips on Wednesday 2 September", data["Headline"])
	assert.Equal(t, true, data["OneDay"])
	dalia := driverRowOf(t, data, "Dalia")
	assert.Equal(t, 2, dalia.TripsRun)
	assert.Equal(t, [2]int{0, 1}, [2]int{dalia.FirstEarly, dalia.FirstKnown}, "her run of 7F has no first stop judged")

	data, _ = driversView(t, nil, "date=2026-09-03&range=day")
	assert.Equal(t, "3 drivers ran 5 trips yesterday", data["Headline"])
}

func TestReportDriversView_NobodyDrove(t *testing.T) {
	data, status := driversView(t, nil, "date=2026-08-30&range=day")
	require.Equal(t, http.StatusOK, status)

	assert.Equal(t, "No driver ran a scheduled trip on Sunday 30 August", data["Headline"])
	assert.Equal(t, "Times are America/Los_Angeles time.", data["Lede"])
	html := renderDriversContent(t, data)
	assert.Contains(t, html, `<p class="card-note">No driver ran a scheduled trip on this day.</p>`)
	assert.NotContains(t, html, "<table")
	assert.Contains(t, html, "No first stop had a report")
	// The last tile counts every stop, with a report or without, so with
	// none it does not say none was judged, as the on-time tile does.
	assert.Contains(t, html, `<span class="tile-label">On time</span><span class="tile-value muted">None</span><span class="tile-note">No stop was judged</span>`)
	assert.Contains(t, html, `<span class="tile-label">Stops with no report</span><span class="tile-value muted">None</span><span class="tile-note">No stop was counted</span>`)
}

func TestReportDriversView_Today(t *testing.T) {
	r, _, _ := reportertest.NewDriverReporter(t)
	r.SetClock(func() time.Time { return time.Date(2026, 9, 2, 19, 0, 0, 0, time.UTC) })

	data, status := driversView(t, r, "date=2026-09-02&range=day")
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "4 drivers have run 7 trips so far today", data["Headline"])
	assert.Nil(t, data["NextURL"], "nothing has run after today")

	r.SetClock(func() time.Time { return time.Date(2026, 9, 5, 19, 0, 0, 0, time.UTC) })
	data, _ = driversView(t, r, "date=2026-09-05&range=day")
	assert.Equal(t, "No driver has run a scheduled trip yet today", data["Headline"])
}

func TestDriversHeadline_OneDriver(t *testing.T) {
	one := []reporting.DriverPeriod{{TripsRun: 1}}
	assert.Equal(t, "1 driver ran 1 trip yesterday", driversHeadline(one, "yesterday", false))
	assert.Equal(t, "1 driver has run 1 trip so far today", driversHeadline(one, "today", true))
}

// TestReportDriversView_Links: the period, the days either side, the CSV
// and the switch to the routes all keep the days shown.
func TestReportDriversView_Links(t *testing.T) {
	data, _ := driversView(t, nil, "date=2026-08-20&days=28")
	assert.Equal(t, []analyticsLink{
		{Label: "Day", URL: "/admin/reports/drivers?date=2026-08-20&range=day"},
		{Label: "7 days", URL: "/admin/reports/drivers?date=2026-08-20"},
		{Label: "28 days", URL: "/admin/reports/drivers?date=2026-08-20&days=28", Current: true},
	}, data["Range"])
	assert.Equal(t, "/admin/reports/drivers?date=2026-07-23&days=28", data["PrevURL"])
	assert.Equal(t, "/admin/reports/drivers?date=2026-09-04&days=28", data["NextURL"], "no later than today")
	assert.Equal(t, "/api/v1/admin/reports/drivers?date=2026-08-20&days=28&format=csv", data["CSVURL"])
	assert.Equal(t, []analyticsLink{
		{Label: "Routes", URL: "/admin/reports?date=2026-08-20&days=28"},
		{Label: "Drivers", URL: "/admin/reports/drivers?date=2026-08-20&days=28", Current: true},
	}, data["Views"])
	assert.Equal(t, "28", data["DaysParam"])

	html := renderDriversContent(t, data)
	assert.Contains(t, html, `<form class="range-bar" method="get" action="/admin/reports/drivers">`)
	assert.Contains(t, html, `<input type="hidden" name="days" value="28">`)
	assert.Contains(t, html, `<a href="/admin/reports/drivers?date=2026-08-20&amp;days=28" aria-current="true">Drivers</a>`)
	assert.Contains(t, html, `href="/api/v1/admin/reports/drivers?date=2026-08-20&amp;days=28&amp;format=csv"`)

	// With no date asked for, the switch and the period name none either.
	data, _ = driversView(t, nil, "")
	assert.Equal(t, "/admin/reports/drivers?range=day", data["Range"].([]analyticsLink)[0].URL)
	assert.Equal(t, "/admin/reports", data["Views"].([]analyticsLink)[0].URL)
	assert.Equal(t, "/admin/reports/drivers", data["Views"].([]analyticsLink)[1].URL)
	assert.Equal(t, "/admin/reports/drivers?date=2026-08-27", data["PrevURL"])
	assert.Equal(t, "/api/v1/admin/reports/drivers?date=2026-09-03&days=7&format=csv", data["CSVURL"])

	data, _ = driversView(t, nil, "date=2026-09-02&range=day")
	assert.Contains(t, renderDriversContent(t, data), `<input type="hidden" name="range" value="day">`)
	assert.Equal(t, "/admin/reports?date=2026-09-02&range=day", data["Views"].([]analyticsLink)[0].URL)
}

func TestParseDriverReportQuery(t *testing.T) {
	tests := []struct {
		query string
		want  driverReportQuery
	}{
		{"", driverReportQuery{Days: 7}},
		{"days=28", driverReportQuery{Days: 28}},
		{"days=14", driverReportQuery{Days: 7}},
		{"days=28&range=day", driverReportQuery{Days: 1}},
		{"date=2026-09-02&days=7", driverReportQuery{Date: "2026-09-02", Days: 7}},
		{"sort=difference", driverReportQuery{Days: 7, Sort: "difference"}},
		{"sort=on_time&days=28", driverReportQuery{Days: 28, Sort: "on_time"}},
		{"sort=first_early&range=day", driverReportQuery{Days: 1, Sort: "first_early"}},
		{"sort=rank", driverReportQuery{Days: 7}},
	}
	for _, tt := range tests {
		q, err := url.ParseQuery(tt.query)
		require.NoError(t, err)
		assert.Equal(t, tt.want, parseDriverReportQuery(q), tt.query)
	}
}

func TestReportDriversView_ADateThatCannotBeRead(t *testing.T) {
	data, status := driversView(t, nil, "date=13-11-2026&days=28")
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "That date could not be read", data["Headline"])

	html := renderDriversContent(t, data)
	assert.Contains(t, html, `<div class="banner banner-error" role="alert" id="date-error">`)
	assert.Contains(t, html, "Date must be YYYY-MM-DD.")
	assert.Contains(t, html, `value="13-11-2026"`, "the date typed is still in the box")
	assert.Contains(t, html, `<input type="hidden" name="days" value="28">`, "and Show with it put right keeps the four weeks")
	assert.Contains(t, html, `aria-invalid="true"`)
	assert.Contains(t, html, `<a href="/admin/reports?days=28">Routes</a>`, "the way back to the routes does not carry the bad date")
	assert.NotContains(t, html, "<table")
}

// A bad date with a day or a sort asked for keeps those too.
func TestReportDriversView_ABadDateKeepsTheDayAndTheSort(t *testing.T) {
	data, status := driversView(t, nil, "date=13-11-2026&range=day&sort=on_time")
	require.Equal(t, http.StatusBadRequest, status)
	html := renderDriversContent(t, data)
	assert.Contains(t, html, `<input type="hidden" name="range" value="day">`)
	assert.NotContains(t, html, `name="days"`)
	assert.Contains(t, html, `<input type="hidden" name="sort" value="on_time">`)
}

// TestReportDriversView_NoStopJudgedOnAPhone: a driver whose stops all went
// without a report has no on-time share, and the No report column is hidden
// on a phone, so the card says it under "no stop judged". A driver with no
// stop at all, on trips from the GTFS frequencies, has nothing to add.
func TestReportDriversView_NoStopJudgedOnAPhone(t *testing.T) {
	all := 100.0
	data, _ := driversView(t, nil, "days=28")
	data["Drivers"] = []driverRow{
		newDriverRow(reporting.DriverPeriod{DriverName: "Silent", TripsRun: 2, StopsUnknown: 6, UnknownPercent: &all}),
		newDriverRow(reporting.DriverPeriod{DriverName: "Looper", TripsRun: 3}),
	}
	html := renderDriversContent(t, data)

	silent := driverTableRow(t, html, "Silent")
	assert.Contains(t, silent, `no stop judged</span><span class="only-phone" style="display:block;margin-top:2px">100.0% no report</span>`)
	assert.Contains(t, silent, `<td class="num right muted hide-phone">100.0%</td>`, "the column a wide screen has")
	looper := driverTableRow(t, html, "Looper")
	assert.Contains(t, looper, "no stop judged")
	assert.NotContains(t, looper, "only-phone")
}

func TestReportDriversView_NoSchedule(t *testing.T) {
	_, store, _ := reportertest.NewDriverReporter(t)
	none := reporting.NewServiceReporter(store, func() *rider.Index { return nil }, reportertest.Settings)

	data, status := driversView(t, none, "")
	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Equal(t, "The schedule is not loaded", data["Headline"])
	html := renderDriversContent(t, data)
	assert.Contains(t, html, "The GTFS schedule has not loaded")
	assert.NotContains(t, html, "range-bar")
	assert.Zero(t, store.Reads)
}

// A driver's name is typed by an admin, and the page must show it as text.
func TestReportDriversView_ANameIsEscaped(t *testing.T) {
	r, store, _ := reportertest.NewDriverReporter(t)
	store.Names = map[int64]string{1: `<script>alert(1)</script>`, 2: "Brian", 3: "Chege", 4: "Dalia"}

	data, _ := driversView(t, r, "days=28")
	html := renderDriversContent(t, data)
	assert.NotContains(t, html, "<script>alert(1)</script>")
	assert.Contains(t, html, "&lt;script&gt;alert(1)&lt;/script&gt;")
}

func TestReportDriversView_ADatabaseErrorIsTheCallers(t *testing.T) {
	r, store, _ := reportertest.NewDriverReporter(t)
	store.NamesErr = assert.AnError

	_, _, err := reportDriversView(context.Background(), r, &overviewReports{}, url.Values{})
	assert.ErrorIs(t, err, assert.AnError)
}

// TestReportsPage_SwitchToDrivers: the page of routes links to the drivers
// of the same days, and a route's own page, which has no view by driver,
// does not.
func TestReportsPage_SwitchToDrivers(t *testing.T) {
	r, _, _ := reportertest.NewDriverReporter(t)

	data, _ := reportsView(t, r, "date=2026-09-02&days=28&metric=late")
	assert.Equal(t, []analyticsLink{
		{Label: "Routes", URL: "/admin/reports?date=2026-09-02&days=28&metric=late", Current: true},
		{Label: "Drivers", URL: "/admin/reports/drivers?date=2026-09-02&days=28"},
	}, data["Views"])
	html := renderReportsContent(t, data)
	assert.Contains(t, html, `<div class="seg" role="group" aria-label="View">`)
	assert.Contains(t, html, `<a href="/admin/reports/drivers?date=2026-09-02&amp;days=28">Drivers</a>`)

	data, _ = reportsView(t, r, "")
	assert.Equal(t, "/admin/reports/drivers", data["Views"].([]analyticsLink)[1].URL)
	data, _ = reportsView(t, r, "range=day")
	assert.Equal(t, "/admin/reports/drivers?range=day", data["Views"].([]analyticsLink)[1].URL)

	data, _ = reportsView(t, r, "date=2026-09-02&route_id=R6")
	assert.Nil(t, data["Views"])
	assert.NotContains(t, renderReportsContent(t, data), `aria-label="View"`)
}

// driverNames are the names of the view's rows, in their order.
func driverNames(data map[string]interface{}) []string {
	names := make([]string, 0)
	for _, row := range data["Drivers"].([]driverRow) {
		names = append(names, row.Name)
	}
	return names
}

// TestReportDriversView_Sorted: the drivers are in the order of their names
// until another is asked for, and each other order puts first the drivers a
// supervisor would look at first.
func TestReportDriversView_Sorted(t *testing.T) {
	tests := []struct {
		query string
		want  []string
		note  string
	}{
		{"days=28", []string{"Asha", "Brian", "Chege", "Dalia"}, ""},
		{"days=28&sort=rank", []string{"Asha", "Brian", "Chege", "Dalia"}, ""},
		// Brian is 22.2 points below and Chege 16.6; Dalia has nobody to be
		// set beside.
		{"days=28&sort=difference", []string{"Brian", "Chege", "Asha", "Dalia"}, "Furthest below the others first."},
		// Brian and Chege are both at 66.7%, and Asha and Dalia at 100%.
		{"days=28&sort=on_time", []string{"Brian", "Chege", "Asha", "Dalia"}, "Lowest share on time first."},
		// Only Brian leaves a first stop early.
		{"days=28&sort=first_early", []string{"Brian", "Asha", "Chege", "Dalia"}, "Most first stops left early first."},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			data, status := driversView(t, nil, tt.query)
			require.Equal(t, http.StatusOK, status)
			assert.Equal(t, tt.want, driverNames(data))
			assert.Equal(t, tt.note, data["SortNote"])

			html := renderDriversContent(t, data)
			at := 0
			for _, name := range tt.want {
				next := strings.Index(html, `>`+name+`</a>`)
				require.Greater(t, next, at, name)
				at = next
			}
			if tt.note != "" {
				assert.Contains(t, html, tt.note)
			}
			assert.NotContains(t, html, "<ol", "the rows are not numbered")
		})
	}
}

func TestSortDrivers(t *testing.T) {
	pct := func(p float64) *float64 { return &p }
	driver := func(name string, onTime, difference *float64, firstEarly, firstOnTime int) reporting.DriverPeriod {
		return reporting.DriverPeriod{
			DriverName: name, OnTimePercent: onTime,
			FirstStopsEarly: firstEarly, FirstStopsOnTime: firstOnTime,
			Comparison: reporting.DriverComparison{DifferencePoints: difference},
		}
	}
	// In the order of their names, as the report lists them.
	drivers := func() []reporting.DriverPeriod {
		return []reporting.DriverPeriod{
			driver("Ama", pct(90), pct(4), 0, 10),
			driver("Ben", nil, nil, 0, 0),
			driver("Cai", pct(70), pct(-12), 3, 7),
			driver("Dee", pct(70), nil, 1, 1),
			driver("Eli", pct(80), pct(-12), 3, 7),
			driver("Fay", pct(95), pct(0), 2, 18),
		}
	}
	tests := []struct {
		by   string
		want []string
	}{
		{"", []string{"Ama", "Ben", "Cai", "Dee", "Eli", "Fay"}},
		{"rank", []string{"Ama", "Ben", "Cai", "Dee", "Eli", "Fay"}},
		{"difference", []string{"Cai", "Eli", "Fay", "Ama", "Ben", "Dee"}},
		{"on_time", []string{"Cai", "Dee", "Eli", "Ama", "Fay", "Ben"}},
		// Dee left her one first stop early, Cai and Eli 3 of 10, Fay 2 of
		// 20, Ama none of 10; Ben has no first stop judged.
		{"first_early", []string{"Dee", "Cai", "Eli", "Fay", "Ama", "Ben"}},
	}
	for _, tt := range tests {
		t.Run(tt.by, func(t *testing.T) {
			got := drivers()
			sortDrivers(got, tt.by)
			names := make([]string, 0, len(got))
			for _, d := range got {
				names = append(names, d.DriverName)
			}
			assert.Equal(t, tt.want, names)
		})
	}
}

// TestReportDriversView_SortLinks: the order asked for is kept by the
// period, the days either side and the Show button, and belongs to this view
// alone.
func TestReportDriversView_SortLinks(t *testing.T) {
	data, _ := driversView(t, nil, "date=2026-08-20&days=28&sort=difference")
	assert.Equal(t, []analyticsLink{
		{Label: "Name", URL: "/admin/reports/drivers?date=2026-08-20&days=28"},
		{Label: "Against their routes", URL: "/admin/reports/drivers?date=2026-08-20&days=28&sort=difference", Current: true},
		{Label: "On time", URL: "/admin/reports/drivers?date=2026-08-20&days=28&sort=on_time"},
		{Label: "First stop early", URL: "/admin/reports/drivers?date=2026-08-20&days=28&sort=first_early"},
	}, data["Sorts"])
	assert.Equal(t, "/admin/reports/drivers?date=2026-08-20&sort=difference", data["Range"].([]analyticsLink)[1].URL)
	assert.Equal(t, "/admin/reports/drivers?date=2026-07-23&days=28&sort=difference", data["PrevURL"])
	assert.Equal(t, "/admin/reports/drivers?date=2026-09-04&days=28&sort=difference", data["NextURL"])
	assert.Equal(t, []analyticsLink{
		{Label: "Routes", URL: "/admin/reports?date=2026-08-20&days=28"},
		{Label: "Drivers", URL: "/admin/reports/drivers?date=2026-08-20&days=28&sort=difference", Current: true},
	}, data["Views"])
	assert.Equal(t, "/api/v1/admin/reports/drivers?date=2026-08-20&days=28&format=csv", data["CSVURL"], "the file is in the order of names")

	html := renderDriversContent(t, data)
	assert.Contains(t, html, `<input type="hidden" name="sort" value="difference">`)
	assert.Contains(t, html, `<div role="group" aria-label="Sort by"`)
	assert.Contains(t, html, `<a class="chip" href="/admin/reports/drivers?date=2026-08-20&amp;days=28&amp;sort=difference" aria-current="true">Against their routes</a>`)

	// With no date asked for the chips name none either, and with no order
	// asked for the form sends none.
	data, _ = driversView(t, nil, "")
	assert.Equal(t, "/admin/reports/drivers?sort=on_time", data["Sorts"].([]analyticsLink)[2].URL)
	assert.True(t, data["Sorts"].([]analyticsLink)[0].Current)
	assert.NotContains(t, renderDriversContent(t, data), `name="sort"`)

	// A day nobody drove on has nothing to put in order.
	data, _ = driversView(t, nil, "date=2026-08-30&range=day&sort=difference")
	assert.NotContains(t, renderDriversContent(t, data), `aria-label="Sort by"`)

	// A date that cannot be read keeps the order for the next one typed.
	data, _ = driversView(t, nil, "date=13-11-2026&sort=on_time")
	assert.Contains(t, renderDriversContent(t, data), `<input type="hidden" name="sort" value="on_time">`)
}
