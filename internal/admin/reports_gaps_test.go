package admin

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
)

// TestReportsPage_KeptDaysBeforeGapsAreWorkedOutAgain: a day kept by a
// server that counted headway runs but not their gaps, version 1, is worked
// out again and kept with its gaps.
func TestReportsPage_KeptDaysBeforeGapsAreWorkedOutAgain(t *testing.T) {
	r, store, _ := reportertest.NewGapReporter(t)
	reportsView(t, r, "date=2026-09-02&range=day")
	kept := store.Days["2026-09-02"]
	require.Equal(t, reportertest.TotalsVersion, kept.Totals.Version)
	want := kept.Totals

	old := kept
	old.Totals = reporting.DayTotals{Version: 1, Routes: make([]reporting.RouteDayTotals, 0), Arrivals: make([]reporting.ArrivalMinute, 0)}
	store.Days["2026-09-02"] = old
	reads, saves := store.Reads, store.Saves

	again := reporting.NewServiceReporter(store, r.Index, reportertest.Settings)
	again.SetClock(r.Now)
	days, err := again.StoredDays(context.Background(), reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	assert.Empty(t, days, "a day kept before gaps is not read as kept")

	reportsView(t, again, "date=2026-09-02&range=day")
	assert.Equal(t, reads+1, store.Reads, "worked out again")
	assert.Equal(t, saves+1, store.Saves, "and kept again")
	assert.Equal(t, want, store.Days["2026-09-02"].Totals)
	encoded, err := json.Marshal(store.Days["2026-09-02"].Totals)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"gaps":[{"direction_id":0`, "with route 5's gaps")
}

// TestReportsPage_KeptDaysBeforeTheLateGraceAreWorkedOutAgain: a day kept
// by a server that held a forgotten trip's passing open for the rest of the
// day, version 2, is worked out again and kept with the night's gap at ST2
// judged.
func TestReportsPage_KeptDaysBeforeTheLateGraceAreWorkedOutAgain(t *testing.T) {
	r, store := reportertest.NewForgottenTripReporter(t)
	reportsView(t, r, "date=2026-09-02&range=day")
	kept := store.Days["2026-09-02"]
	require.Equal(t, reportertest.TotalsVersion, kept.Totals.Version)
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
	store.Days["2026-09-02"] = old
	reads, saves := store.Reads, store.Saves

	again := reporting.NewServiceReporter(store, r.Index, reportertest.Settings)
	again.SetClock(r.Now)
	days, err := again.StoredDays(context.Background(), reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	assert.Empty(t, days, "a day kept before the late grace is not read as kept")

	reportsView(t, again, "date=2026-09-02&range=day")
	assert.Equal(t, reads+1, store.Reads, "worked out again")
	assert.Equal(t, saves+1, store.Saves, "and kept again")
	assert.Equal(t, want, store.Days["2026-09-02"].Totals)
	encoded, err := json.Marshal(store.Days["2026-09-02"].Totals)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `{"hour":24,"gaps":2,"bunched":0,"long_gaps":0,"unknown":0,`, "with the night's gap at ST2 judged")
}
