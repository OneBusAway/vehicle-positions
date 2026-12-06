package reporting

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// untimedST1 is the gap fixture's trip id with ST1 no timepoint.
func untimedST1(t *testing.T, ix *rider.Index, id string) *rider.TripInfo {
	t.Helper()
	trip := *ridertest.MustTrip(t, ix, id)
	trip.StopTimes = slices.Clone(trip.StopTimes)
	trip.StopTimes[0].Timepoint = false
	return &trip
}

// TestRouteGaps_RunsOfATripWithNoStopMeasured: route 5 north with ST1 no
// timepoint, so GN is measured at ST2 alone, and GT's only timepoint ST2, its
// last stop, so no stop of GT is measured. GT's runs Q and S are listed all
// the same, by when they started, between GN's P and R, which are listed by
// when they left ST2: when each left not known, with no gap and nothing
// judged. P and R keep their passings, and R's gap is the one judged.
func TestRouteGaps_RunsOfATripWithNoStopMeasured(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	runs, trails := reportingtest.GapTrips(t, ix, 1, []reportingtest.GapRun{
		{Name: "P", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(19, 0, 0), reportingtest.HMS(19, 5, 0))},
		{Name: "Q", TripID: "GT", Legs: reportingtest.North(reportingtest.HMS(19, 8, 0), reportingtest.HMS(19, 13, 0))},
		{Name: "R", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(19, 10, 0), reportingtest.HMS(19, 15, 0))},
		{Name: "S", TripID: "GT", Legs: reportingtest.North(reportingtest.HMS(19, 18, 0), reportingtest.HMS(19, 23, 0))},
	})
	byTrip, trailsByTrip := byGTFSTrip(runs, trails)
	rep := &ServiceReport{Date: "2026-09-02", Location: ix.Timezone()}

	gaps := routeGaps(rep, []*rider.TripInfo{untimedST1(t, ix, "GN"), untimedST1(t, ix, "GT")}, reportingtest.ReportDayStart, byTrip, trailsByTrip, testReportSettings)
	require.Len(t, gaps, 1)
	d := gaps[0]
	require.Len(t, d.Runs, 4, "each run once")
	assert.Equal(t, int64(1), d.Runs[0].ID)
	assert.Equal(t, "19:05:06", reportingtest.ServiceClock(d.Runs[0].Left.Sub(reportingtest.ReportDayStart)), "P left ST2")
	assert.Equal(t, RunGaps{ID: 2, Served: true}, d.Runs[1], "Q started at 19:07")
	assert.Equal(t, int64(3), d.Runs[2].ID)
	assert.Equal(t, "19:15:06", reportingtest.ServiceClock(d.Runs[2].Left.Sub(reportingtest.ReportDayStart)), "R left ST2")
	assert.Equal(t, 1, d.Runs[2].Judged)
	assert.Equal(t, RunGaps{ID: 4, Served: true}, d.Runs[3], "S started at 19:17")
	assert.Equal(t, 1, d.GapsJudged)
}

// TestRouteGaps_RunsOfATripWithNoStopMeasuredThatEnded: GT measured at no
// stop, as in TestRouteGaps_RunsOfATripWithNoStopMeasured. X waited at ST1,
// GT's first stop, and ended there a minute after its last fix, so it did
// not serve it, as runPassing says of a run that ended before a stop. Y left
// ST1 and ended short of ST2, GT's last stop: it left, at a time not known.
// Z drove as X did on GT drawn through its stops, which is not placed, so
// whether it left is not known. Each is listed by when it started.
func TestRouteGaps_RunsOfATripWithNoStopMeasuredThatEnded(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	waits := func(arrive, end time.Duration) func(*rider.TripInfo) []reportingtest.ReportLeg {
		return func(*rider.TripInfo) []reportingtest.ReportLeg {
			return []reportingtest.ReportLeg{{At: arrive, Along: 0}, {At: end, Along: 0}}
		}
	}
	runs, trails := reportingtest.GapTrips(t, ix, 1, []reportingtest.GapRun{
		{Name: "X", TripID: "GT", Legs: waits(reportingtest.HMS(19, 8, 0), reportingtest.HMS(19, 10, 0))},
		{Name: "Y", TripID: "GT", Legs: func(*rider.TripInfo) []reportingtest.ReportLeg {
			return []reportingtest.ReportLeg{{At: reportingtest.HMS(19, 18, 0), Along: 0}, {At: reportingtest.HMS(19, 19, 0), Along: 0}, {At: reportingtest.HMS(19, 20, 0), Along: 300}}
		}},
		{Name: "Z", TripID: "GT", Legs: waits(reportingtest.HMS(19, 28, 0), reportingtest.HMS(19, 30, 0))},
	})
	drawn := untimedST1(t, ix, "GT")
	drawn.ID, drawn.ShapeFromStops = "GT-drawn", true
	runs[2].GtfsTripID = drawn.ID
	byTrip, trailsByTrip := byGTFSTrip(runs, trails)
	rep := &ServiceReport{Date: "2026-09-02", Location: ix.Timezone()}

	gaps := routeGaps(rep, []*rider.TripInfo{untimedST1(t, ix, "GT"), drawn}, reportingtest.ReportDayStart, byTrip, trailsByTrip, testReportSettings)
	require.Len(t, gaps, 1)
	assert.Equal(t, []RunGaps{{ID: 1}, {ID: 2, Served: true}, {ID: 3, Served: true}}, gaps[0].Runs)
}
