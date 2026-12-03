package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// demoReportDay is a Wednesday of the demo feed (docs/demo.md), whose three
// routes run from a timetable every 15 minutes around the clock.
var demoReportDay = time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)

// demoDayRuns drives most of the demo feed's trips on demoReportDay: each
// trip off schedule by its own amount, drifting along the way, some with the
// phone silent for a stretch, some run twice and some not at all, plus the
// next day's run of some of them, which the day must leave out.
func demoDayRuns(t *testing.T, ix *rider.Index) ([]model.TripSummary, map[int64][]model.LocationPoint) {
	t.Helper()
	date := demoReportDay.Format(model.GtfsDateLayout)
	dayStart, err := rider.ServiceDayStart(date, ix.Timezone())
	require.NoError(t, err)
	var trips []model.TripSummary
	trails := make(map[int64][]model.LocationPoint)
	add := func(trip *rider.TripInfo, dayStart time.Time, legs []reportingtest.ReportLeg, silent bool) {
		id := int64(len(trips) + 1)
		points := reportingtest.DriveTrip(trip, dayStart, legs, nil)
		if silent {
			mid := (legs[0].At + legs[len(legs)-1].At) / 2
			points = reportingtest.WithoutFixes(points, dayStart, mid-3*time.Minute, mid+3*time.Minute)
		}
		trips = append(trips, model.TripSummary{
			ID: id, VehicleID: fmt.Sprintf("bus-%d", id), VehicleLabel: fmt.Sprintf("Bus %d", id),
			DriverName: "Driver", RouteID: trip.RouteID, GtfsTripID: trip.ID,
			StartTime: dayStart.Add(legs[0].At), Status: "completed",
		})
		trails[id] = points
	}
	i := 0
	for _, route := range ix.Routes() {
		for _, trip := range ix.TripsOnRoute(route.ID, date) {
			i++
			if i%6 == 0 {
				continue
			}
			offset := time.Duration((i*37)%13-4)*time.Minute + time.Duration((i*17)%60)*time.Second
			drift := time.Duration(i%5-2) * 20 * time.Second
			legs := []reportingtest.ReportLeg{{At: trip.StopTimes[0].Departure + offset - 2*time.Minute, Along: trip.StopTimes[0].AlongShape}}
			for k, stop := range trip.StopTimes {
				shift := offset + time.Duration(k)*drift
				legs = append(legs, reportingtest.ReportLeg{At: stop.Arrival + shift, Along: stop.AlongShape}, reportingtest.ReportLeg{At: stop.Departure + shift, Along: stop.AlongShape})
			}
			add(trip, dayStart, legs, i%7 == 3)
			if i%11 == 5 {
				add(trip, dayStart, legs, false)
			}
			if i%9 == 0 {
				add(trip, dayStart.AddDate(0, 0, 1), legs, false)
			}
		}
	}
	return trips, trails
}

// TestServiceReporter_DemoDayIsUnchanged: on a feed with no frequencies.txt
// the day's report and its kept totals are exactly what they were before
// trips in frequencies.txt were counted by run, at c9c9b691. The route lines
// say it readably; the digest covers every trip's times, runs and verdicts,
// every hour of the totals and the arrival minutes. The gaps between vehicles
// came later and are measured only on trips in frequencies.txt and on
// timetables every 12 minutes or more often, so the feed, every 15 minutes,
// has none, and the digest takes the totals in the shape they had then.
func TestServiceReporter_DemoDayIsUnchanged(t *testing.T) {
	zip, err := os.ReadFile("../../demo/gtfs.zip")
	require.NoError(t, err)
	ix, err := rider.IndexFromBytes(zip, "demo", ridertest.CatalogNow)
	require.NoError(t, err)
	trips, trails := demoDayRuns(t, ix)
	store := &reportertest.Store{Trips: trips, Trails: trails}
	r := newServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return demoReportDay.AddDate(0, 0, 3) })

	rep, err := r.report(context.Background(), demoReportDay.Format(reporting.ReportDateLayout))
	require.NoError(t, err)
	totals := reporting.NewDayTotals(rep, reportertest.Settings)

	routes := make([]string, 0, len(rep.Routes))
	digest := sha256.New()
	for _, route := range rep.Routes {
		routes = append(routes, fmt.Sprintf("%s scheduled %d run %d stops %d/%d/%d/%d",
			route.RouteID, route.TripsScheduled, route.TripsRun, route.StopsOnTime, route.StopsEarly, route.StopsLate, route.StopsUnknown))
		for _, trip := range route.Trips {
			fmt.Fprintf(digest, "%s %d %d %v %v %v %d/%d/%d/%d\n", trip.GtfsTripID,
				trip.ScheduledDeparture.Unix(), trip.ScheduledArrival.Unix(), trip.Runs,
				deref(trip.DepartureDeviationS), deref(trip.ArrivalDeviationS),
				trip.StopsOnTime, trip.StopsEarly, trip.StopsLate, trip.StopsUnknown)
		}
	}
	type routeTotalsThen struct {
		RouteID   string                 `json:"route_id"`
		ShortName string                 `json:"short_name"`
		LongName  string                 `json:"long_name"`
		Hours     []reporting.HourTotals `json:"hours"`
	}
	then := make([]routeTotalsThen, 0, len(totals.Routes))
	for i, route := range totals.Routes {
		assert.Empty(t, rep.Routes[i].Gaps, route.RouteID)
		assert.Empty(t, route.Gaps, route.RouteID)
		then = append(then, routeTotalsThen{route.RouteID, route.ShortName, route.LongName, route.Hours})
	}
	assert.Empty(t, totals.GapRatios)
	for _, part := range []any{then, totals.Arrivals, totals.ArrivalsLeftOut, rep.ServiceEnds.Unix()} {
		b, err := json.Marshal(part)
		require.NoError(t, err)
		digest.Write(b)
	}

	assert.Equal(t, []string{
		"R1 scheduled 200 run 167 stops 572/291/425/215",
		"R2 scheduled 200 run 167 stops 584/298/405/216",
		"R3 scheduled 200 run 166 stops 755/455/574/42",
	}, routes)
	assert.Equal(t, "0330a9e9db2362ee60a87f8e188671539b6fe7b1c3e39fe4484ff237f7b2fad4", hex.EncodeToString(digest.Sum(nil)))
}

func deref(p *int) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

func newHeadwayReporter(t *testing.T) (*serviceReporter, *reportertest.Store, *rider.Index) {
	t.Helper()
	ix := reportingtest.HeadwayFixtureIndex(t)
	trips, trails := reportingtest.HeadwayFixtureTrips(t, ix)
	store := &reportertest.Store{Trips: trips, Trails: trails}
	r := newServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	return r, store, ix
}

func headwayDay(t *testing.T) (*reporting.ServiceReport, *rider.Index) {
	t.Helper()
	r, _, ix := newHeadwayReporter(t)
	rep, err := r.report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	return rep, ix
}

// TestRunServiceDate_Frequencies: a run of a trip in frequencies.txt is dated
// by the window that holds its start, not by the pattern of its stop times.
func TestRunServiceDate_Frequencies(t *testing.T) {
	ix := reportingtest.HeadwayFixtureIndex(t)
	la := ix.Timezone()
	cases := []struct {
		name   string
		trip   string
		start  time.Time
		want   string
		wantOK bool
	}{
		{"in the morning window", "HW", time.Date(2026, 9, 2, 6, 1, 0, 0, la), "20260902", true},
		{"thirteen hours after the pattern, in the evening window", "HW", time.Date(2026, 9, 2, 19, 2, 0, 0, la), "20260902", true},
		{"after midnight, in the window that runs to 26:00", "HW", time.Date(2026, 9, 3, 0, 5, 0, 0, la), "20260902", true},
		{"exact times", "HX", time.Date(2026, 9, 2, 9, 21, 0, 0, la), "20260902", true},
		{"a weekday trip on a Saturday", "HW", time.Date(2026, 9, 5, 6, 1, 0, 0, la), "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tracking.RunServiceDate(ix, ridertest.MustTrip(t, ix, tc.trip), tc.start)
			assert.Equal(t, tc.wantOK, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestServiceReporter_HeadwayTripsCountRuns: a trip in frequencies.txt counts
// the runs its windows schedule and the runs that ran, by headway or at exact
// times, and none of its stops is judged against its pattern's times.
func TestServiceReporter_HeadwayTripsCountRuns(t *testing.T) {
	rep, ix := headwayDay(t)
	dayStart := reportingtest.ReportDayStart.In(ix.Timezone())

	r4 := reportertest.Route(t, rep, "R4")
	assert.Equal(t, 25+3, r4.TripsScheduled, "HW's 12, 8 and 5 runs and HX's 3")
	assert.Equal(t, 7+1, r4.TripsRun)
	assert.Equal(t, [4]int{0, 0, 0, 0}, [4]int{r4.StopsOnTime, r4.StopsEarly, r4.StopsLate, r4.StopsUnknown})
	assert.Nil(t, r4.OnTimePercent)
	assert.Nil(t, r4.UnknownPercent)

	hw := reportertest.Trip(t, r4, "HW")
	assert.Len(t, hw.Runs, 7, "the next morning's run is the next day's")
	assert.Nil(t, hw.DepartureDeviationS)
	assert.Nil(t, hw.ArrivalDeviationS)
	assert.Equal(t, [4]int{0, 0, 0, 0}, [4]int{hw.StopsOnTime, hw.StopsEarly, hw.StopsLate, hw.StopsUnknown})
	assert.Nil(t, hw.OnTimePercent)
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(6, 0, 0)), hw.ScheduledDeparture, 0, "the first run's departure")
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(25, 40, 0)), hw.ScheduledArrival, 0, "the 25:30 run's arrival")
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(25, 40, 0)), rep.ServiceEnds, 0, "the day is not settled before its last run ends")

	window := func(from, to time.Duration, every time.Duration, exact bool) reporting.FrequencyWindow {
		return reporting.FrequencyWindow{Start: dayStart.Add(from), End: dayStart.Add(to), HeadwayS: int(every / time.Second), ExactTimes: exact}
	}
	require.NotNil(t, hw.Frequencies)
	assert.Equal(t, []reporting.FrequencyWindow{
		window(reportingtest.HMS(6, 0, 0), reportingtest.HMS(8, 0, 0), 10*time.Minute, false),
		window(reportingtest.HMS(19, 0, 0), reportingtest.HMS(21, 0, 0), 15*time.Minute, false),
		window(reportingtest.HMS(23, 30, 0), reportingtest.HMS(26, 0, 0), 30*time.Minute, false),
	}, hw.Frequencies.Windows)
	assert.Equal(t, [2]int{25, 7}, [2]int{hw.Frequencies.RunsScheduled, hw.Frequencies.RunsRun})

	hx := reportertest.Trip(t, r4, "HX")
	require.Len(t, hx.Runs, 1)
	require.NotNil(t, hx.Frequencies)
	assert.Equal(t, []reporting.FrequencyWindow{window(reportingtest.HMS(9, 0, 0), reportingtest.HMS(10, 0, 0), 20*time.Minute, true)}, hx.Frequencies.Windows)
	assert.Equal(t, [2]int{3, 1}, [2]int{hx.Frequencies.RunsScheduled, hx.Frequencies.RunsRun})
	assert.Equal(t, [4]int{0, 0, 0, 0}, [4]int{hx.StopsOnTime, hx.StopsEarly, hx.StopsLate, hx.StopsUnknown},
		"81 minutes after its pattern, but no timetable to be late against")
	assert.Nil(t, hx.DepartureDeviationS)
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 0, 0)), hx.ScheduledDeparture, 0, "its first run's, not its pattern's 08:00")
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 50, 0)), hx.ScheduledArrival, 0, "the 09:40 run's arrival")

	encoded, err := json.Marshal(hx.Frequencies)
	require.NoError(t, err)
	assert.JSONEq(t, `{"windows":[{"start":"2026-09-02T09:00:00-07:00","end":"2026-09-02T10:00:00-07:00","headway_s":1200,"exact_times":true}],"runs_scheduled":3,"runs_run":1}`, string(encoded))
}

// TestServiceReporter_HeadwayTripsLeaveTheTimetabledOnesAlone: the other
// routes of the day are reported exactly as they are without route 4.
func TestServiceReporter_HeadwayTripsLeaveTheTimetabledOnesAlone(t *testing.T) {
	rep, _ := headwayDay(t)
	plain, _, _ := newFixtureReporter(t, reportingtest.ReportFixtureNow)
	want, err := plain.report(context.Background(), "2026-09-02")
	require.NoError(t, err)

	got := make([]reporting.RouteReport, 0, len(rep.Routes))
	for _, route := range rep.Routes {
		if route.RouteID != "R4" {
			got = append(got, route)
		}
	}
	assert.Equal(t, want.Routes, got)
	for _, route := range got {
		for _, trip := range route.Trips {
			assert.Nil(t, trip.Frequencies, trip.GtfsTripID)
		}
	}
	encoded, err := json.Marshal(reportertest.Trip(t, got[1], "T1"))
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"frequencies":null`)

	gotTotals, wantTotals := reporting.NewDayTotals(rep, reportertest.Settings), reporting.NewDayTotals(want, reportertest.Settings)
	assert.Equal(t, wantTotals.Arrivals, gotTotals.Arrivals, "a run with no timetable reaches its last stop neither early nor late")
	assert.Equal(t, wantTotals.ArrivalsLeftOut, gotTotals.ArrivalsLeftOut)
}

// TestNewDayTotals_HeadwayRunsByHour: the kept totals count a headway trip's
// runs in the hour each is scheduled to start, and each run that ran in the
// hour of the run it filled.
func TestNewDayTotals_HeadwayRunsByHour(t *testing.T) {
	rep, _ := headwayDay(t)
	totals := reporting.NewDayTotals(rep, reportertest.Settings)
	assert.Equal(t, reporting.DayTotalsVersion, totals.Version)
	for _, route := range totals.Routes {
		if route.RouteID != "R4" {
			continue
		}
		assert.Equal(t, []reporting.HourTotals{
			{Hour: 6, Scheduled: 6, Run: 3},
			{Hour: 7, Scheduled: 6, Run: 1},
			{Hour: 9, Scheduled: 3, Run: 1},
			{Hour: 19, Scheduled: 4, Run: 1},
			{Hour: 20, Scheduled: 4, Run: 1},
			{Hour: 23, Scheduled: 1},
			{Hour: 24, Scheduled: 2, Run: 1},
			{Hour: 25, Scheduled: 2},
		}, route.Hours)
		row := route.AllCounts()
		row.Gaps = reporting.GapCounts{}
		assert.Equal(t, reporting.ReportCounts{Scheduled: 28, Run: 8}, row, "the hours add up to the route's row")
		return
	}
	t.Fatal("R4 is not in the totals")
}

// TestReportsPage_HeadwayRouteDay: a route's day lists a headway trip's runs
// under how often it runs, when, and how many of its runs ran, and not with
// the timetabled trips: it has no timetable.
func TestReportsPage_HeadwayRouteDay(t *testing.T) {
	r, _, _ := newHeadwayReporter(t)
	data, status := reportsView(t, r, "date=2026-09-02&route_id=R4")
	require.Equal(t, 200, status)

	assert.Empty(t, data["Trips"], "both of its trips run from frequencies.txt")
	assert.Equal(t, true, data["HasFrequencies"])
	runs := data["RouteRuns"].(*reportRouteRuns)
	require.Len(t, runs.Directions, 1)
	assert.Equal(t, []reportHeadwayTrip{
		{GtfsTripID: "HW", Scheduled: "every 10 min, 06:00 to 08:00, then every 15 min, 19:00 to 21:00, then every 30 min, 23:30 to 02:00 next day", RunCount: "7 of 25 runs"},
		{GtfsTripID: "HX", Scheduled: "every 20 min, 09:00 to 10:00", RunCount: "1 of 3 runs"},
	}, runs.Directions[0].Schedules)
	assert.Len(t, runs.Directions[0].Runs, 8, "HW's seven runs on the day and HX's one")

	tiles := data["Tiles"].(analyticsTiles)
	assert.Equal(t, [2]int{8, 28}, [2]int{tiles.Ran, tiles.Scheduled})

	html := renderReportsContent(t, data)
	assert.NotContains(t, html, "Scheduled trips", "no timetabled trip to list")
	assert.NotContains(t, html, "no timetable")
	assert.Contains(t, html, `<span style="display:block">HX runs every 20 min, 09:00 to 10:00: 1 of 3 runs</span>`)
	assert.Contains(t, html, "A trip run from the GTFS frequencies is not judged on time; each run a driver started fills the scheduled run nearest it.")
	assert.NotContains(t, html, "A timetabled trip is listed", "the route has none")

	timetabled, _ := reportsView(t, r, "date=2026-09-02&route_id=R1")
	assert.Nil(t, timetabled["HasFrequencies"])
	assert.Nil(t, timetabled["RouteRuns"])
	assert.NotContains(t, renderReportsContent(t, timetabled), "A trip run from the GTFS frequencies")
}

func TestFrequencyWords(t *testing.T) {
	at := func(d time.Duration) time.Time { return reportingtest.ReportDayStart.Add(d) }
	loc := reportingtest.ReportFixtureIndex(t).Timezone()
	tests := []struct {
		name            string
		f               reporting.TripFrequencies
		scheduled, runs string
	}{
		{"a window", reporting.TripFrequencies{
			Windows:       []reporting.FrequencyWindow{{Start: at(reportingtest.HMS(6, 0, 0)), End: at(reportingtest.HMS(22, 0, 0)), HeadwayS: 1200}},
			RunsScheduled: 48, RunsRun: 41,
		}, "every 20 min, 06:00 to 22:00", "41 of 48 runs"},
		{"one run", reporting.TripFrequencies{
			Windows:       []reporting.FrequencyWindow{{Start: at(reportingtest.HMS(6, 0, 0)), End: at(reportingtest.HMS(6, 1, 0)), HeadwayS: 3600}},
			RunsScheduled: 1,
		}, "every 60 min, 06:00 to 06:01", "0 of 1 run"},
		{"headways to the second", reporting.TripFrequencies{
			Windows: []reporting.FrequencyWindow{
				{Start: at(reportingtest.HMS(6, 0, 0)), End: at(reportingtest.HMS(7, 0, 0)), HeadwayS: 400},
				{Start: at(reportingtest.HMS(7, 0, 0)), End: at(reportingtest.HMS(9, 0, 0)), HeadwayS: 450},
				{Start: at(reportingtest.HMS(20, 0, 0)), End: at(reportingtest.HMS(23, 0, 0)), HeadwayS: 5400},
			},
			RunsScheduled: 27, RunsRun: 27,
		}, "every 6 min 40 s, 06:00 to 07:00, then every 7 min 30 s, 07:00 to 09:00, then every 90 min, 20:00 to 23:00", "27 of 27 runs"},
		{"a window with no headway", reporting.TripFrequencies{
			Windows:       []reporting.FrequencyWindow{{Start: at(reportingtest.HMS(6, 0, 0)), End: at(reportingtest.HMS(7, 0, 0))}, {Start: at(reportingtest.HMS(23, 0, 0)), End: at(reportingtest.HMS(25, 0, 0)), HeadwayS: 900}},
			RunsScheduled: 9, RunsRun: 9,
		}, "once at 06:00, then every 15 min, 23:00 to 01:00 next day", "9 of 9 runs"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scheduled, runs := frequencyWords(&tc.f, loc, reportingtest.ReportDay)
			assert.Equal(t, tc.scheduled, scheduled)
			assert.Equal(t, tc.runs, runs)
		})
	}
}

// TestOverview_CountsHeadwayRunsDueSoFar: today's trips scheduled so far
// counts each of a headway trip's runs due by now, not the trip once.
func TestOverview_CountsHeadwayRunsDueSoFar(t *testing.T) {
	rep, ix := headwayDay(t)
	v := newOverviewView(overviewInput{now: reportingtest.ReportDayStart.Add(reportingtest.HMS(7, 0, 0)), ix: ix, today: rep})
	assert.Equal(t, 7, v.TripsScheduled, "HW's runs from 06:00 to 07:00; no timetabled trip leaves before 08:00")
}

// TestReportsPage_KeptDaysOfAnOlderShapeAreWorkedOutAgain: a day kept before
// the totals counted headway trips by run says nothing of its version, and is
// worked out again and replaced, as a day judged by another on-time window is.
func TestReportsPage_KeptDaysOfAnOlderShapeAreWorkedOutAgain(t *testing.T) {
	r, store, _ := newHeadwayReporter(t)
	reportsView(t, r, "date=2026-09-02&range=day")
	kept := store.Days["2026-09-02"]
	require.Equal(t, reporting.DayTotalsVersion, kept.Totals.Version)
	want := kept.Totals

	old := kept
	old.Totals.Version = 0
	old.Totals.Routes = []reporting.RouteDayTotals{{RouteID: "R4", Hours: []reporting.HourTotals{{Hour: 6, Scheduled: 2, Run: 1, Late: 3}}}}
	store.Days["2026-09-02"] = old
	reads, saves := store.Reads, store.Saves

	again := newServiceReporter(store, r.Index, reportertest.Settings)
	again.SetClock(r.Now)
	days, err := again.storedDays(context.Background(), reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	assert.Empty(t, days, "an older version is not read as kept")

	reportsView(t, again, "date=2026-09-02&range=day")
	assert.Equal(t, reads+1, store.Reads, "worked out again")
	assert.Equal(t, saves+1, store.Saves, "and kept again")
	assert.Equal(t, want, store.Days["2026-09-02"].Totals)
}
