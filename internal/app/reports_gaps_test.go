package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

func newGapReporter(t *testing.T) (*serviceReporter, *fakeReportStore, *rider.Index) {
	t.Helper()
	ix := reportingtest.GapFixtureIndex(t)
	trips, trails := reportingtest.GapFixtureTrips(t, ix)
	store := &fakeReportStore{trips: trips, trails: trails}
	r := newServiceReporter(store, func() *rider.Index { return ix }, testReportSettings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	return r, store, ix
}

// routeGapsJSON is the route's gaps as the API encodes them.
func routeGapsJSON(t *testing.T, route reporting.RouteReport) string {
	t.Helper()
	encoded, err := json.Marshal(route)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &fields))
	gaps, ok := fields["gaps"]
	require.True(t, ok, "route %s has no gaps field", route.RouteID)
	return string(gaps)
}

// TestServiceReporter_HeadwayGaps: the report gives each direction of a
// route run from frequencies.txt the gaps judged between its vehicles, and
// every route an empty list when none of its trips is.
func TestServiceReporter_HeadwayGaps(t *testing.T) {
	r, _, _ := newGapReporter(t)
	rep, err := r.report(context.Background(), "2026-09-02")
	require.NoError(t, err)

	// North: 13 gaps judged, 8 at ST1 and 5 at ST2; C and D at ST1 and D at
	// ST2 bunched; H at ST1 and E at ST2 long; G at ST2 unknown. Extra wait
	// is sum(h^2) / 2 sum(h) less the same over the scheduled gaps:
	// 12819600 / 20520 - 10440000 / 20400 = 624.7 - 511.8 = 113 s. South: L
	// and M at ST3 and ST2, M bunched at both, O unknown at both; 1684800 /
	// 4320 - 3240000 / 7200 = 390 - 450 = -60 s, the gaps judged being
	// shorter than scheduled.
	assert.JSONEq(t, `[
		{"direction_id":0,"headsign":"North","gaps_judged":13,"bunched":3,"long_gaps":2,"unknown":1,"extra_wait_s":113,"scheduled_gap_s":600},
		{"direction_id":1,"headsign":"South","gaps_judged":4,"bunched":2,"long_gaps":0,"unknown":2,"extra_wait_s":-60,"scheduled_gap_s":900}
	]`, routeGapsJSON(t, reportRoute(t, rep, "R5")))

	for _, route := range rep.Routes {
		if route.RouteID != "R5" {
			assert.JSONEq(t, `[]`, routeGapsJSON(t, route), "route %s runs by timetable", route.RouteID)
		}
	}
}

// TestServiceReporter_HeadwayGapsLeaveTheRestAlone: measuring gaps changes
// nothing else in the day's report.
func TestServiceReporter_HeadwayGapsLeaveTheRestAlone(t *testing.T) {
	r, _, _ := newGapReporter(t)
	rep, err := r.report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	plain, _, _ := newFixtureReporter(t, reportingtest.ReportFixtureNow)
	want, err := plain.report(context.Background(), "2026-09-02")
	require.NoError(t, err)

	got := make([]reporting.RouteReport, 0, len(rep.Routes))
	for _, route := range rep.Routes {
		if route.RouteID != "R5" {
			got = append(got, route)
		}
	}
	assert.Equal(t, want.Routes, got)

	r5 := reportRoute(t, rep, "R5")
	assert.Equal(t, [2]int{6 + 6 + 2 + 6 + 4 + 1, 10 + 4 + 1}, [2]int{r5.TripsScheduled, r5.TripsRun},
		"GN's, GT's and GS's runs and GX; all ten of GN's runs on the day, I and J too, GS's four and W")
}

// TestNewDayTotals_HeadwayGaps: the kept totals keep each direction's gaps
// by the hour the later vehicle passed in, with the sums extra wait is worked
// out from, and the day's gaps by tenths of their scheduled gap.
func TestNewDayTotals_HeadwayGaps(t *testing.T) {
	r, _, _ := newGapReporter(t)
	rep, err := r.report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	encoded, err := json.Marshal(reporting.NewDayTotals(rep, testReportSettings))
	require.NoError(t, err)
	var totals struct {
		Version int `json:"version"`
		Routes  []struct {
			RouteID string          `json:"route_id"`
			Gaps    json.RawMessage `json:"gaps"`
		} `json:"routes"`
		GapRatios json.RawMessage `json:"gap_ratios"`
	}
	require.NoError(t, json.Unmarshal(encoded, &totals))
	assert.Equal(t, reporting.DayTotalsVersion, totals.Version)

	gaps := make(map[string]string)
	for _, route := range totals.Routes {
		gaps[route.RouteID] = string(route.Gaps)
	}
	require.Contains(t, gaps, "R5")
	// North at 07: B, C, D, H, E and F at ST1 and B, D, C and E at ST2. At
	// 08: G at ST1, judged, and at ST2, unknown. At 24, after midnight on
	// the service day's clock: J at both.
	assert.JSONEq(t, `[
		{"direction_id":0,"headsign":"North","hours":[
			{"hour":7,"gaps":10,"bunched":3,"long_gaps":2,"unknown":0,"sum_gap_s":5400,"sum_gap_sq":4168800,"sum_scheduled_s":6000,"sum_scheduled_sq":3600000},
			{"hour":8,"gaps":1,"bunched":0,"long_gaps":0,"unknown":1,"sum_gap_s":900,"sum_gap_sq":810000,"sum_scheduled_s":600,"sum_scheduled_sq":360000},
			{"hour":24,"gaps":2,"bunched":0,"long_gaps":0,"unknown":0,"sum_gap_s":3960,"sum_gap_sq":7840800,"sum_scheduled_s":3600,"sum_scheduled_sq":6480000}
		]},
		{"direction_id":1,"headsign":"South","hours":[
			{"hour":7,"gaps":4,"bunched":2,"long_gaps":0,"unknown":2,"sum_gap_s":2160,"sum_gap_sq":1684800,"sum_scheduled_s":3600,"sum_scheduled_sq":3240000}
		]}
	]`, gaps["R5"])
	for id, g := range gaps {
		if id != "R5" {
			assert.JSONEq(t, `[]`, g, "route %s", id)
		}
	}
	// 20% (2 minutes or 3 of 15): C, D and M twice. 70%: C at ST2. 100%: B,
	// E and F at ST1, B at ST2, L twice. 110%: J twice. 150%: G. 160%: H.
	// 210%: E at ST2.
	assert.JSONEq(t, `[
		{"tenth":2,"gaps":5},{"tenth":7,"gaps":1},{"tenth":10,"gaps":6},{"tenth":11,"gaps":2},
		{"tenth":15,"gaps":1},{"tenth":16,"gaps":1},{"tenth":21,"gaps":1}
	]`, string(totals.GapRatios))
}

// TestReportsPage_KeptDaysBeforeGapsAreWorkedOutAgain: a day kept by a
// server that counted headway runs but not their gaps, version 1, is worked
// out again and kept with its gaps.
func TestReportsPage_KeptDaysBeforeGapsAreWorkedOutAgain(t *testing.T) {
	r, store, _ := newGapReporter(t)
	reportsView(t, r, "date=2026-09-02&range=day")
	kept := store.days["2026-09-02"]
	require.Equal(t, reporting.DayTotalsVersion, kept.Totals.Version)
	want := kept.Totals

	old := kept
	old.Totals = reporting.DayTotals{Version: 1, Routes: make([]reporting.RouteDayTotals, 0), Arrivals: make([]reporting.ArrivalMinute, 0)}
	store.days["2026-09-02"] = old
	reads, saves := store.reads, store.saves

	again := newServiceReporter(store, r.index, testReportSettings)
	again.SetClock(r.Now)
	days, err := again.storedDays(context.Background(), reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	assert.Empty(t, days, "a day kept before gaps is not read as kept")

	reportsView(t, again, "date=2026-09-02&range=day")
	assert.Equal(t, reads+1, store.reads, "worked out again")
	assert.Equal(t, saves+1, store.saves, "and kept again")
	assert.Equal(t, want, store.days["2026-09-02"].Totals)
	encoded, err := json.Marshal(store.days["2026-09-02"].Totals)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"gaps":[{"direction_id":0`, "with route 5's gaps")
}

// forgottenTripRuns is a day north on route 5 whose Z was never ended: it
// leaves ST1 at 07:30 between A and B, its phone goes silent a minute later,
// short of ST2, and it is still running. P and Q run late at night, every
// 30 minutes. Every run leaves ST2 five minutes after ST1.
var forgottenTripRuns = []reportingtest.GapRun{
	{Name: "A", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(7, 20, 0), reportingtest.HMS(7, 25, 0))},
	{Name: "Z", TripID: "GN", Running: true, Legs: func(*rider.TripInfo) []reportingtest.ReportLeg {
		return []reportingtest.ReportLeg{{At: reportingtest.HMS(7, 29, 0), Along: 0}, {At: reportingtest.HMS(7, 30, 0), Along: 0}, {At: reportingtest.HMS(7, 31, 0), Along: 300}}
	}},
	{Name: "B", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(7, 40, 0), reportingtest.HMS(7, 45, 0))},
	{Name: "P", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(23, 40, 0), reportingtest.HMS(23, 45, 0))},
	{Name: "Q", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(24, 10, 0), reportingtest.HMS(24, 15, 0))},
}

// newForgottenTripReporter is a reporter over forgottenTripRuns alone, its
// clock at the fixture's now.
func newForgottenTripReporter(t *testing.T) (*serviceReporter, *fakeReportStore) {
	t.Helper()
	ix := reportingtest.GapFixtureIndex(t)
	trips, trails := reportingtest.GapTrips(t, ix, 1, forgottenTripRuns)
	store := &fakeReportStore{trips: trips, trails: trails}
	r := newServiceReporter(store, func() *rider.Index { return ix }, testReportSettings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	return r, store
}

// TestServiceReporter_HeadwayGapsAfterAForgottenTrip: Z could have left ST2
// no later than 09:11, GN's 10-minute run time and passingLateGrace after
// its last fix, so of ST2's gaps only A to B is unknown and the night's is
// judged, in the day's report and in its kept totals.
func TestServiceReporter_HeadwayGapsAfterAForgottenTrip(t *testing.T) {
	r, _ := newForgottenTripReporter(t)
	rep, err := r.report(context.Background(), "2026-09-02")
	require.NoError(t, err)

	// ST1: A to Z, Z to B and P to Q. ST2: A to B unknown, and P to Q.
	none := `"gaps_judged":0,"bunched":0,"long_gaps":0,"unknown":0,"extra_wait_s":null,"scheduled_gap_s":null`
	assert.JSONEq(t, `[
		{"direction_id":0,"headsign":"North","gaps_judged":4,"bunched":0,"long_gaps":0,"unknown":1,"extra_wait_s":0,"scheduled_gap_s":600},
		{"direction_id":1,"headsign":"South",`+none+`}
	]`, routeGapsJSON(t, reportRoute(t, rep, "R5")))

	encoded, err := json.Marshal(reporting.NewDayTotals(rep, testReportSettings))
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"gaps":[{"direction_id":0,"headsign":"North","hours":[`+
		`{"hour":7,"gaps":2,"bunched":0,"long_gaps":0,"unknown":1,"sum_gap_s":1200,"sum_gap_sq":720000,"sum_scheduled_s":1200,"sum_scheduled_sq":720000},`+
		`{"hour":24,"gaps":2,"bunched":0,"long_gaps":0,"unknown":0,"sum_gap_s":3600,"sum_gap_sq":6480000,"sum_scheduled_s":3600,"sum_scheduled_sq":6480000}]}`)
}

// TestReportsPage_KeptDaysBeforeTheLateGraceAreWorkedOutAgain: a day kept
// by a server that held a forgotten trip's passing open for the rest of the
// day, version 2, is worked out again and kept with the night's gap at ST2
// judged.
func TestReportsPage_KeptDaysBeforeTheLateGraceAreWorkedOutAgain(t *testing.T) {
	r, store := newForgottenTripReporter(t)
	reportsView(t, r, "date=2026-09-02&range=day")
	kept := store.days["2026-09-02"]
	require.Equal(t, reporting.DayTotalsVersion, kept.Totals.Version)
	want := kept.Totals

	// What version 2 kept: P to Q at ST2 unknown, as A to B is.
	old := kept
	old.Totals.Version = 2
	old.Totals.Routes = []reporting.RouteDayTotals{{RouteID: "R5", ShortName: "5", LongName: "Every ten", Hours: make([]reporting.HourTotals, 0),
		Gaps: []reporting.DirectionGapTotals{{DirectionID: ptr(0), Headsign: "North", Hours: []reporting.GapHourTotals{
			{Hour: 7, GapCounts: reporting.GapCounts{Gaps: 2, Unknown: 1, SumGapS: 1200, SumGapSq: 720000, SumScheduledS: 1200, SumScheduledSq: 720000}},
			{Hour: 24, GapCounts: reporting.GapCounts{Gaps: 1, Unknown: 1, SumGapS: 1800, SumGapSq: 3240000, SumScheduledS: 1800, SumScheduledSq: 3240000}},
		}}}}}
	old.Totals.GapRatios = []reporting.GapRatioCount{{Tenth: 10, Gaps: 3}}
	store.days["2026-09-02"] = old
	reads, saves := store.reads, store.saves

	again := newServiceReporter(store, r.index, testReportSettings)
	again.SetClock(r.Now)
	days, err := again.storedDays(context.Background(), reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	assert.Empty(t, days, "a day kept before the late grace is not read as kept")

	reportsView(t, again, "date=2026-09-02&range=day")
	assert.Equal(t, reads+1, store.reads, "worked out again")
	assert.Equal(t, saves+1, store.saves, "and kept again")
	assert.Equal(t, want, store.days["2026-09-02"].Totals)
	encoded, err := json.Marshal(store.days["2026-09-02"].Totals)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `{"hour":24,"gaps":2,"bunched":0,"long_gaps":0,"unknown":0,`, "with the night's gap at ST2 judged")
}
