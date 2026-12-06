package reporting_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
)

// TestServiceReporter_TimetabledGaps: a route run by timetable is measured
// where it runs every 12 minutes or more often, and its trips are still
// judged On time; a mixed route's timetable adds to its frequencies.txt
// trips. Routes 1 to 3 run hourly or less, so they have no gaps.
func TestServiceReporter_TimetabledGaps(t *testing.T) {
	r, _ := reportertest.NewTimetableReporter(t)
	rep, err := r.Report(context.Background(), "2026-09-02")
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
	r, _ := reportertest.NewTimetableReporter(t)
	rep, err := r.Report(context.Background(), "2026-09-02")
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
