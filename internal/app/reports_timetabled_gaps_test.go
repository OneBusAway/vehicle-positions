package app

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// newTimetableReporter is a reporter over the report fixture's day with
// routes 6 and 7 run, its clock at the fixture's now.
func newTimetableReporter(t *testing.T) (*serviceReporter, *reportertest.Store) {
	t.Helper()
	ix := reportingtest.TimetableFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	more, moreTrails := reportingtest.GapTrips(t, ix, 200, reportingtest.TimetableDayRuns)
	for id, points := range moreTrails {
		trails[id] = points
	}
	store := &reportertest.Store{Trips: append(trips, more...), Trails: trails}
	r := newServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	return r, store
}

// TestServiceReporter_TimetabledGaps: a route run by timetable is measured
// where it runs every 12 minutes or more often, and its trips are still
// judged On time; a mixed route's timetable adds to its frequencies.txt
// trips. Routes 1 to 3 run hourly or less, so they have no gaps.
func TestServiceReporter_TimetabledGaps(t *testing.T) {
	r, _ := newTimetableReporter(t)
	rep, err := r.report(context.Background(), "2026-09-02")
	require.NoError(t, err)

	// Route 6, at ST1 and at ST2 alike: 6C 12 minutes against 10, 6D
	// bunched, 6E long and 6F 13 minutes against 12. Extra wait is
	// 4125600 / 10320 - 3196800 / 10080 = 399.8 - 317.1 = 83 s.
	assert.JSONEq(t, `[
		{"direction_id":0,"headsign":"North","gaps_judged":8,"bunched":2,"long_gaps":2,"unknown":0,"extra_wait_s":83,"scheduled_gap_s":600}
	]`, reportertest.RouteGapsJSON(t, reportertest.Route(t, rep, "R6")))
	r6 := reportertest.Route(t, rep, "R6")
	assert.Equal(t, 7, r6.TripsRun)
	assert.Equal(t, 21, r6.StopsOnTime+r6.StopsEarly+r6.StopsLate+r6.StopsUnknown, "each of the seven trips judged On time at its three stops")

	// Route 7, at ST1 and at ST2 alike: 7B, F2 and 7D 4 or 5 minutes and 7C
	// 11 minutes, long, against every 6m40s, then F3 15 minutes against 20
	// once the timetable's last spacing is past. 2966400 / 9600 - 4160000 /
	// 11200 = 309 - 371.4 = -62 s.
	assert.JSONEq(t, `[
		{"direction_id":0,"headsign":"North","gaps_judged":10,"bunched":0,"long_gaps":2,"unknown":0,"extra_wait_s":-62,"scheduled_gap_s":400}
	]`, reportertest.RouteGapsJSON(t, reportertest.Route(t, rep, "R7")))

	for _, route := range rep.Routes {
		if route.RouteID != "R6" && route.RouteID != "R7" {
			assert.JSONEq(t, `[]`, reportertest.RouteGapsJSON(t, route), "route %s", route.RouteID)
		}
	}
}

// TestNewDayTotals_TimetabledGaps: the kept totals keep a timetabled
// direction's gaps as they keep a headway one's.
func TestNewDayTotals_TimetabledGaps(t *testing.T) {
	r, _ := newTimetableReporter(t)
	rep, err := r.report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	encoded, err := json.Marshal(reporting.NewDayTotals(rep, reportertest.Settings))
	require.NoError(t, err)
	var totals struct {
		Routes []struct {
			RouteID string          `json:"route_id"`
			Gaps    json.RawMessage `json:"gaps"`
		} `json:"routes"`
		GapRatios json.RawMessage `json:"gap_ratios"`
	}
	require.NoError(t, json.Unmarshal(encoded, &totals))
	gaps := make(map[string]string)
	for _, route := range totals.Routes {
		gaps[route.RouteID] = string(route.Gaps)
	}
	assert.JSONEq(t, `[{"direction_id":0,"headsign":"North","hours":[
		{"hour":7,"gaps":8,"bunched":2,"long_gaps":2,"unknown":0,"sum_gap_s":5160,"sum_gap_sq":4125600,"sum_scheduled_s":5040,"sum_scheduled_sq":3196800}
	]}]`, gaps["R6"])
	assert.JSONEq(t, `[{"direction_id":0,"headsign":"North","hours":[
		{"hour":8,"gaps":10,"bunched":0,"long_gaps":2,"unknown":0,"sum_gap_s":4800,"sum_gap_sq":2966400,"sum_scheduled_s":5600,"sum_scheduled_sq":4160000}
	]}]`, gaps["R7"])
	// 20%: 6D twice. 60%: F2 twice. 70%: 7B, 7D and F3 twice. 100%: 6F
	// twice. 120%: 6C twice. 160%: 6E and 7C twice.
	assert.JSONEq(t, `[
		{"tenth":2,"gaps":2},{"tenth":6,"gaps":2},{"tenth":7,"gaps":6},{"tenth":10,"gaps":2},{"tenth":12,"gaps":2},{"tenth":16,"gaps":4}
	]`, string(totals.GapRatios))
}

// TestReportsPage_KeptDaysBeforeTimetabledGapsAreWorkedOutAgain: a day kept
// by a server that measured gaps on frequencies.txt trips alone, version 3,
// is worked out again and kept with route 6's gaps.
func TestReportsPage_KeptDaysBeforeTimetabledGapsAreWorkedOutAgain(t *testing.T) {
	r, store := newTimetableReporter(t)
	reportsView(t, r, "date=2026-09-02&range=day")
	kept := store.Days["2026-09-02"]
	require.Equal(t, reporting.DayTotalsVersion, kept.Totals.Version)
	want := kept.Totals

	// What version 3 kept: no gaps on route 6, which has no trip in
	// frequencies.txt.
	old := kept
	old.Totals.Version = 3
	old.Totals.Routes = slices.Clone(want.Routes)
	i := slices.IndexFunc(old.Totals.Routes, func(route reporting.RouteDayTotals) bool { return route.RouteID == "R6" })
	require.GreaterOrEqual(t, i, 0)
	old.Totals.Routes[i].Gaps = make([]reporting.DirectionGapTotals, 0)
	store.Days["2026-09-02"] = old
	reads, saves := store.Reads, store.Saves

	again := newServiceReporter(store, r.Index, reportertest.Settings)
	again.SetClock(r.Now)
	days, err := again.storedDays(context.Background(), reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	assert.Empty(t, days, "a day kept before timetabled gaps is not read as kept")

	reportsView(t, again, "date=2026-09-02&range=day")
	assert.Equal(t, reads+1, store.Reads, "worked out again")
	assert.Equal(t, saves+1, store.Saves, "and kept again")
	assert.Equal(t, want, store.Days["2026-09-02"].Totals)
	require.NotEmpty(t, store.Days["2026-09-02"].Totals.Routes[i].Gaps, "with route 6's gaps")
}
