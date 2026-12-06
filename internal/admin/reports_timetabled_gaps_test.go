package admin

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
)

// TestReportsPage_KeptDaysBeforeTimetabledGapsAreWorkedOutAgain: a day kept
// by a server that measured gaps on frequencies.txt trips alone, version 3,
// is worked out again and kept with route 6's gaps.
func TestReportsPage_KeptDaysBeforeTimetabledGapsAreWorkedOutAgain(t *testing.T) {
	r, store := reportertest.NewTimetableReporter(t)
	reportsView(t, r, "date=2026-09-02&range=day")
	kept := store.Days["2026-09-02"]
	require.Equal(t, reportertest.TotalsVersion, kept.Totals.Version)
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

	again := reporting.NewServiceReporter(store, r.Index, reportertest.Settings)
	again.SetClock(r.Now)
	days, err := again.StoredDays(context.Background(), reportingtest.ReportDay, reportingtest.ReportDay)
	require.NoError(t, err)
	assert.Empty(t, days, "a day kept before timetabled gaps is not read as kept")

	reportsView(t, again, "date=2026-09-02&range=day")
	assert.Equal(t, reads+1, store.Reads, "worked out again")
	assert.Equal(t, saves+1, store.Saves, "and kept again")
	assert.Equal(t, want, store.Days["2026-09-02"].Totals)
	require.NotEmpty(t, store.Days["2026-09-02"].Totals.Routes[i].Gaps, "with route 6's gaps")
}
