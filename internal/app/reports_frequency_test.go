package app

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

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

// TestReportsPage_HeadwayRouteDay: a route's day lists a headway trip's runs
// under how often it runs, when, and how many of its runs ran, and not with
// the timetabled trips: it has no timetable.
func TestReportsPage_HeadwayRouteDay(t *testing.T) {
	r, _, _ := reportertest.NewHeadwayReporter(t)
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
	rep, ix := reportertest.HeadwayDay(t)
	v := newOverviewView(overviewInput{now: reportingtest.ReportDayStart.Add(reportingtest.HMS(7, 0, 0)), ix: ix, today: rep})
	assert.Equal(t, 7, v.TripsScheduled, "HW's runs from 06:00 to 07:00; no timetabled trip leaves before 08:00")
}

// TestReportsPage_KeptDaysOfAnOlderShapeAreWorkedOutAgain: a day kept before
// the totals counted headway trips by run says nothing of its version, and is
// worked out again and replaced, as a day judged by another on-time window is.
func TestReportsPage_KeptDaysOfAnOlderShapeAreWorkedOutAgain(t *testing.T) {
	r, store, _ := reportertest.NewHeadwayReporter(t)
	reportsView(t, r, "date=2026-09-02&range=day")
	kept := store.Days["2026-09-02"]
	require.Equal(t, reportertest.TotalsVersion, kept.Totals.Version)
	want := kept.Totals

	old := kept
	old.Totals.Version = 0
	old.Totals.Routes = []reporting.RouteDayTotals{{RouteID: "R4", Hours: []reporting.HourTotals{{Hour: 6, Scheduled: 2, Run: 1, Late: 3}}}}
	store.Days["2026-09-02"] = old
	reads, saves := store.Reads, store.Saves

	again := reporting.NewServiceReporter(store, r.Index, reportertest.Settings)
	again.SetClock(r.Now)
	days, err := again.StoredDays(context.Background(), reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	assert.Empty(t, days, "an older version is not read as kept")

	reportsView(t, again, "date=2026-09-02&range=day")
	assert.Equal(t, reads+1, store.Reads, "worked out again")
	assert.Equal(t, saves+1, store.Saves, "and kept again")
	assert.Equal(t, want, store.Days["2026-09-02"].Totals)
}
