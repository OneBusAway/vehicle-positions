package reporting

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// gapLines are the gaps at the stops of one direction's trips worked out from
// runs: a line for each, naming the stop, when the later vehicle passed it on
// the service day's clock, and the gap and the scheduled gap, or unknown.
func gapLines(t *testing.T, trips []*rider.TripInfo, runs []model.TripSummary, trails map[int64][]model.LocationPoint) []string {
	t.Helper()
	byTrip, trailsByTrip := byGTFSTrip(runs, trails)
	lines := make([]string, 0)
	for key, stop := range directionStops(trips, reportingtest.ReportDayStart, byTrip, trailsByTrip, testReportSettings.MaxShapeDistance) {
		for _, g := range stop.gaps() {
			line := key.stopID + " " + reportingtest.ServiceClock(g.at.Sub(reportingtest.ReportDayStart))
			if g.Unknown {
				line += " unknown"
			} else {
				line += fmt.Sprintf(" %v of %v", g.Gap, g.Scheduled)
			}
			lines = append(lines, line)
		}
	}
	slices.Sort(lines)
	return lines
}

// byGTFSTrip keys runs and their trails by GTFS trip id, as
// BuildServiceReport takes them.
func byGTFSTrip(runs []model.TripSummary, trails map[int64][]model.LocationPoint) (map[string][]model.TripSummary, map[string][][]model.LocationPoint) {
	byTrip := make(map[string][]model.TripSummary)
	trailsByTrip := make(map[string][][]model.LocationPoint)
	for _, run := range runs {
		byTrip[run.GtfsTripID] = append(byTrip[run.GtfsTripID], run)
		trailsByTrip[run.GtfsTripID] = append(trailsByTrip[run.GtfsTripID], trails[run.ID])
	}
	return byTrip, trailsByTrip
}

// TestDirectionStops_Gaps is the gap maths on GN, every 10 minutes from
// 07:00 to 08:00, from 19:00 to 20:00 and every 30 from 23:30 to 24:30,
// reaching ST2 five minutes after ST1. Its stops ST1 and ST2 are measured,
// and ST3, the last, is not. Each north run passes 30 m beyond a stop 6 s
// after leaving it.
func TestDirectionStops_Gaps(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	gn := ridertest.MustTrip(t, ix, "GN")
	run := func(name string, leave, leaveST2 time.Duration) reportingtest.GapRun {
		return reportingtest.GapRun{Name: name, TripID: "GN", Legs: reportingtest.North(leave, leaveST2)}
	}
	tests := []struct {
		name string
		runs []reportingtest.GapRun
		want []string
	}{
		{"on the gap",
			[]reportingtest.GapRun{run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0)), run("B", reportingtest.HMS(7, 10, 0), reportingtest.HMS(7, 15, 0))},
			[]string{"ST1 07:10:06 10m0s of 10m0s", "ST2 07:15:06 10m0s of 10m0s"}},
		{"bunched",
			[]reportingtest.GapRun{run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0)), run("B", reportingtest.HMS(7, 2, 0), reportingtest.HMS(7, 7, 0))},
			[]string{"ST1 07:02:06 2m0s of 10m0s", "ST2 07:07:06 2m0s of 10m0s"}},
		{"a wide gap",
			[]reportingtest.GapRun{run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0)), run("B", reportingtest.HMS(7, 25, 0), reportingtest.HMS(7, 30, 0))},
			[]string{"ST1 07:25:06 25m0s of 10m0s", "ST2 07:30:06 25m0s of 10m0s"}},
		{"the first passing of a stretch has no gap",
			[]reportingtest.GapRun{run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0))},
			[]string{}},
		{"ordered by time at each stop: B overtakes A while A waits at ST2",
			[]reportingtest.GapRun{run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 14, 0)), run("B", reportingtest.HMS(7, 3, 0), reportingtest.HMS(7, 8, 0))},
			[]string{"ST1 07:03:06 3m0s of 10m0s", "ST2 07:14:06 6m0s of 10m0s"}},
		{"B's phone is silent as it leaves ST2, so the gap it could fall in there is unknown",
			[]reportingtest.GapRun{
				run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0)),
				{Name: "B", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(7, 10, 0), reportingtest.HMS(7, 15, 0)), Silent: [2]time.Duration{reportingtest.HMS(7, 14, 0), reportingtest.HMS(7, 16, 30)}},
				run("C", reportingtest.HMS(7, 20, 0), reportingtest.HMS(7, 25, 0)),
			},
			[]string{"ST1 07:10:06 10m0s of 10m0s", "ST1 07:20:06 10m0s of 10m0s", "ST2 07:25:06 unknown"}},
		{"B's trail starts past ST1, so it left ST1 between its start and its first fix",
			[]reportingtest.GapRun{
				run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0)),
				{Name: "B", TripID: "GN", Silent: [2]time.Duration{reportingtest.HMS(7, 5, 59), reportingtest.HMS(7, 6, 40)}, Legs: func(trip *rider.TripInfo) []reportingtest.ReportLeg {
					return []reportingtest.ReportLeg{{At: reportingtest.HMS(7, 6, 0), Along: 0}, {At: reportingtest.HMS(7, 7, 40), Along: 500}, {At: reportingtest.HMS(7, 12, 0), Along: 500}, {At: reportingtest.HMS(7, 13, 40), Along: trip.Shape.Length}}
				}},
				run("C", reportingtest.HMS(7, 10, 0), reportingtest.HMS(7, 15, 0)),
			},
			[]string{"ST1 07:10:06 unknown", "ST2 07:12:06 7m0s of 10m0s", "ST2 07:15:06 3m0s of 10m0s"}},
		{"B turned short before ST2 and ended within two minutes of its last fix: it did not serve ST2",
			[]reportingtest.GapRun{
				run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0)),
				{Name: "B", TripID: "GN", End: reportingtest.HMS(7, 13, 0), Legs: func(*rider.TripInfo) []reportingtest.ReportLeg {
					return []reportingtest.ReportLeg{{At: reportingtest.HMS(7, 9, 0), Along: 0}, {At: reportingtest.HMS(7, 10, 0), Along: 0}, {At: reportingtest.HMS(7, 11, 0), Along: 300}}
				}},
				run("C", reportingtest.HMS(7, 20, 0), reportingtest.HMS(7, 25, 0)),
			},
			[]string{"ST1 07:10:06 10m0s of 10m0s", "ST1 07:20:06 10m0s of 10m0s", "ST2 07:25:06 20m0s of 10m0s"}},
		{"B's trail ends short of ST2 but its trip went on: it may have passed it",
			[]reportingtest.GapRun{
				run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0)),
				{Name: "B", TripID: "GN", End: reportingtest.HMS(7, 13, 1), Legs: func(*rider.TripInfo) []reportingtest.ReportLeg {
					return []reportingtest.ReportLeg{{At: reportingtest.HMS(7, 9, 0), Along: 0}, {At: reportingtest.HMS(7, 10, 0), Along: 0}, {At: reportingtest.HMS(7, 11, 0), Along: 300}}
				}},
				run("C", reportingtest.HMS(7, 20, 0), reportingtest.HMS(7, 25, 0)),
			},
			[]string{"ST1 07:10:06 10m0s of 10m0s", "ST1 07:20:06 10m0s of 10m0s", "ST2 07:25:06 unknown"}},
		{"B sent no fix at all: unknown from its start to its end",
			[]reportingtest.GapRun{
				run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0)),
				{Name: "B", TripID: "GN", NoFixes: true, Legs: func(*rider.TripInfo) []reportingtest.ReportLeg {
					return []reportingtest.ReportLeg{{At: reportingtest.HMS(7, 9, 0), Along: 0}, {At: reportingtest.HMS(7, 29, 0), Along: 0}}
				}},
				run("C", reportingtest.HMS(7, 20, 0), reportingtest.HMS(7, 25, 0)),
			},
			[]string{"ST1 07:20:06 unknown", "ST2 07:25:06 unknown"}},
		{"B is still running, waiting at ST1: it may pass either stop up to 100 minutes after its last fix",
			[]reportingtest.GapRun{
				run("A", reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0)),
				{Name: "B", TripID: "GN", Running: true, Legs: func(*rider.TripInfo) []reportingtest.ReportLeg {
					return []reportingtest.ReportLeg{{At: reportingtest.HMS(7, 4, 0), Along: 0}, {At: reportingtest.HMS(7, 6, 0), Along: 0}}
				}},
				run("C", reportingtest.HMS(7, 10, 0), reportingtest.HMS(7, 15, 0)),
				run("D", reportingtest.HMS(7, 20, 0), reportingtest.HMS(7, 25, 0)),
			},
			[]string{"ST1 07:10:06 unknown", "ST1 07:20:06 unknown", "ST2 07:15:06 unknown", "ST2 07:25:06 unknown"}},
		{"window edges: in from the stretch's start, out from its end a headway after the window's",
			[]reportingtest.GapRun{
				run("before", reportingtest.HMS(6, 55, 0), reportingtest.HMS(7, 0, 0)),
				run("first", reportingtest.HMS(6, 59, 54), reportingtest.HMS(7, 4, 54)),
				run("late", reportingtest.HMS(7, 50, 0), reportingtest.HMS(7, 55, 0)),
				run("last", reportingtest.HMS(8, 0, 0), reportingtest.HMS(8, 5, 0)),
				run("after", reportingtest.HMS(8, 9, 54), reportingtest.HMS(8, 14, 54)),
			},
			[]string{"ST1 07:50:06 50m6s of 10m0s", "ST1 08:00:06 10m0s of 10m0s", "ST2 07:55:06 50m6s of 10m0s", "ST2 08:05:06 10m0s of 10m0s"}},
		{"two runs before any service is due have no gap",
			[]reportingtest.GapRun{run("A", reportingtest.HMS(6, 40, 0), reportingtest.HMS(6, 45, 0)), run("B", reportingtest.HMS(6, 50, 0), reportingtest.HMS(6, 55, 0))},
			[]string{}},
		{"the evening's first run is not a gap after the morning's last",
			[]reportingtest.GapRun{run("A", reportingtest.HMS(7, 50, 0), reportingtest.HMS(7, 55, 0)), run("B", reportingtest.HMS(19, 0, 0), reportingtest.HMS(19, 5, 0))},
			[]string{}},
		{"a run that crosses midnight, on the service day's clock, in the 23:30 window's last headway",
			[]reportingtest.GapRun{run("I", reportingtest.HMS(23, 58, 0), reportingtest.HMS(24, 3, 0)), run("J", reportingtest.HMS(24, 31, 0), reportingtest.HMS(24, 36, 0))},
			[]string{"ST1 24:31:06 33m0s of 30m0s", "ST2 24:36:06 33m0s of 30m0s"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runs, trails := reportingtest.GapTrips(t, ix, 1, tc.runs)
			assert.Equal(t, tc.want, gapLines(t, []*rider.TripInfo{gn}, runs, trails))
		})
	}
}

// TestDirectionStops_ForgottenTrip: B leaves ST1 and its phone goes silent a
// minute later, short of ST2. A run on its way would have left ST2 within
// GN's 10-minute run time and passingLateGrace of that last fix, so a trip
// left running, or ended hours later, holds the gaps at ST2 unknown only
// until then, while a run late on its way still holds them until it ended.
// In the evening stretch P leaves ST2 at 19:05:00, C at 19:06:00 and D at
// 19:15:06; P leaves ST1 before the stretch there, so ST1's first gap is C
// to D.
func TestDirectionStops_ForgottenTrip(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	gn := ridertest.MustTrip(t, ix, "GN")
	evening := []reportingtest.GapRun{
		{Name: "P", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(18, 59, 0), reportingtest.HMS(19, 4, 54))},
		{Name: "C", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(19, 0, 0), reportingtest.HMS(19, 5, 54))},
		{Name: "D", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(19, 10, 0), reportingtest.HMS(19, 15, 0))},
	}
	// silentAfter leaves ST1 at leave and is last seen a minute later, 300 m
	// along, short of ST2.
	silentAfter := func(leave time.Duration) func(*rider.TripInfo) []reportingtest.ReportLeg {
		return func(*rider.TripInfo) []reportingtest.ReportLeg {
			return []reportingtest.ReportLeg{{At: leave - time.Minute, Along: 0}, {At: leave, Along: 0}, {At: leave + time.Minute, Along: 300}}
		}
	}
	tests := []struct {
		name string
		b    reportingtest.GapRun
		want []string
	}{
		{"last seen at 17:26 and left running: ST2 is unknown up to 19:06, 100 minutes on, and judged after",
			reportingtest.GapRun{Legs: silentAfter(reportingtest.HMS(17, 25, 0)), Running: true},
			[]string{"ST1 19:10:06 10m0s of 10m0s", "ST2 19:06:00 unknown", "ST2 19:15:06 9m6s of 10m0s"}},
		{"last seen at 17:26 and ended at 22:00: the same",
			reportingtest.GapRun{Legs: silentAfter(reportingtest.HMS(17, 25, 0)), End: reportingtest.HMS(22, 0, 0)},
			[]string{"ST1 19:10:06 10m0s of 10m0s", "ST2 19:06:00 unknown", "ST2 19:15:06 9m6s of 10m0s"}},
		{"last seen at 17:36 and ended at 19:15, late on its way: ST2 is unknown up to its end",
			reportingtest.GapRun{Legs: silentAfter(reportingtest.HMS(17, 35, 0)), End: reportingtest.HMS(19, 15, 0)},
			[]string{"ST1 19:10:06 10m0s of 10m0s", "ST2 19:06:00 unknown", "ST2 19:15:06 unknown"}},
		{"last seen at 19:05:30 and ended within two minutes of it: it turned short and did not serve ST2",
			reportingtest.GapRun{Legs: silentAfter(reportingtest.HMS(19, 4, 30)), End: reportingtest.HMS(19, 7, 0)},
			[]string{"ST1 19:04:36 4m30s of 10m0s", "ST1 19:10:06 5m30s of 10m0s", "ST2 19:06:00 1m0s of 10m0s", "ST2 19:15:06 9m6s of 10m0s"}},
		{"sent no fix from its start at 17:26 and left running: both stops are unknown up to 19:06",
			reportingtest.GapRun{NoFixes: true, Running: true, Legs: func(*rider.TripInfo) []reportingtest.ReportLeg {
				return []reportingtest.ReportLeg{{At: reportingtest.HMS(17, 26, 0), Along: 0}, {At: reportingtest.HMS(17, 30, 0), Along: 0}}
			}},
			[]string{"ST1 19:10:06 unknown", "ST2 19:06:00 unknown", "ST2 19:15:06 9m6s of 10m0s"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := tc.b
			b.Name, b.TripID = "B", "GN"
			runs, trails := reportingtest.GapTrips(t, ix, 1, append([]reportingtest.GapRun{b}, evening...))
			assert.Equal(t, tc.want, gapLines(t, []*rider.TripInfo{gn}, runs, trails))
		})
	}
}

// TestDirectionStops_PatternsShareAStop: GT turns short at ST2, so at ST1,
// which both patterns leave every 10 minutes, a vehicle is due every 5, and
// at ST2, which GT only reaches, every 10, with GT's run not in the order.
func TestDirectionStops_PatternsShareAStop(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	runs, trails := reportingtest.GapTrips(t, ix, 1, []reportingtest.GapRun{
		{Name: "P", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(19, 0, 0), reportingtest.HMS(19, 5, 0))},
		{Name: "Q", TripID: "GT", Legs: reportingtest.North(reportingtest.HMS(19, 6, 0), reportingtest.HMS(19, 11, 0))},
		{Name: "R", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(19, 10, 0), reportingtest.HMS(19, 15, 0))},
	})
	assert.Equal(t, []string{"ST1 19:06:06 6m0s of 5m0s", "ST1 19:10:06 4m0s of 5m0s", "ST2 19:15:06 10m0s of 10m0s"},
		gapLines(t, []*rider.TripInfo{ridertest.MustTrip(t, ix, "GN"), ridertest.MustTrip(t, ix, "GT")}, runs, trails))
}

// TestDirectionStops_MeasuredStops: where the feed marks timepoints only
// those are measured, and a trip whose shape was drawn through its stops is
// not placed, so its runs pass every stop unknown.
func TestDirectionStops_MeasuredStops(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	runs, trails := reportingtest.GapTrips(t, ix, 1, []reportingtest.GapRun{
		{Name: "A", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(7, 0, 0), reportingtest.HMS(7, 5, 0))},
		{Name: "B", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(7, 10, 0), reportingtest.HMS(7, 15, 0))},
		{Name: "C", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(7, 20, 0), reportingtest.HMS(7, 25, 0))},
	})

	timepoints := *ridertest.MustTrip(t, ix, "GN")
	timepoints.StopTimes = slices.Clone(timepoints.StopTimes)
	timepoints.StopTimes[1].Timepoint = false
	assert.Equal(t, []string{"ST1 07:10:06 10m0s of 10m0s", "ST1 07:20:06 10m0s of 10m0s"},
		gapLines(t, []*rider.TripInfo{&timepoints}, runs, trails), "ST2 is not a timepoint and ST3 is the last stop")
	assert.Equal(t, []string{"ST1 07:10:06 10m0s of 10m0s", "ST1 07:20:06 10m0s of 10m0s"},
		gapLines(t, []*rider.TripInfo{&timepoints, ridertest.MustTrip(t, ix, "GT")}, runs, trails),
		"GT judges ST2, but as its last stop, which is not measured")

	drawn := *ridertest.MustTrip(t, ix, "GN")
	drawn.ID, drawn.ShapeFromStops = "GN-drawn", true
	runs[1].GtfsTripID = drawn.ID
	assert.Equal(t, []string{"ST1 07:20:06 unknown", "ST2 07:25:06 unknown"},
		gapLines(t, []*rider.TripInfo{ridertest.MustTrip(t, ix, "GN"), &drawn}, runs, trails), "B ran the trip drawn through its stops")
}

// TestRouteGaps_HoursInOrder: a direction's hours come out in order however
// its stops and hours are walked, which differs from one run to the next.
func TestRouteGaps_HoursInOrder(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	rep := &ServiceReport{Date: "2026-09-02", Location: ix.Timezone()}
	runs, trails := reportingtest.GapTrips(t, ix, 1, reportingtest.GapDayRuns)
	byTrip, trailsByTrip := byGTFSTrip(runs, trails)
	for range 20 {
		gaps := routeGaps(rep, []*rider.TripInfo{ridertest.MustTrip(t, ix, "GN")}, reportingtest.ReportDayStart, byTrip, trailsByTrip, testReportSettings)
		require.Len(t, gaps, 1)
		hours := make([]int, 0, len(gaps[0].Hours))
		for _, h := range gaps[0].Hours {
			hours = append(hours, h.Hour)
		}
		require.Equal(t, []int{7, 8, 24}, hours)
	}
}

func TestStopKeys(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	assert.Equal(t, []StopKey{{"LP1", 0}, {"LP2", 0}, {"LP3", 0}, {"LP1", 1}}, StopKeys(ridertest.MustTrip(t, ix, "T3").StopTimes),
		"the loop's last stop is its first visited again")
	assert.Equal(t, []StopKey{{"ST1", 0}, {"ST2", 0}, {"ST3", 0}}, StopKeys(ridertest.MustTrip(t, ix, "T1").StopTimes))
}

func TestRunPassing(t *testing.T) {
	base := reportingtest.ReportDayStart.Add(reportingtest.HMS(7, 0, 0))
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	fix := func(s int, along float64) PlacedFix { return PlacedFix{at: at(s), Along: along} }
	ended := func(s int) *time.Time { e := at(s); return &e }
	// A run is held open for 20 minutes after its last fix.
	const open = 20 * time.Minute
	tests := []struct {
		name   string
		fixes  []PlacedFix
		end    *time.Time
		want   stopPassing
		served bool
	}{
		{"known, as passedAt works it out", []PlacedFix{fix(0, 0), fix(10, 50)}, ended(600), stopPassing{at: at(6)}, true},
		{"fixes too far apart either side: between them", []PlacedFix{fix(0, 0), fix(200, 100)}, ended(600), stopPassing{from: at(0), to: at(200)}, true},
		{"the trail starts past it: between the trip's start and its first fix", []PlacedFix{fix(60, 100), fix(70, 150)}, ended(600), stopPassing{from: at(-30), to: at(60)}, true},
		{"the trail ends short and the trip ended two minutes after: it did not serve it", []PlacedFix{fix(0, 0), fix(10, 20)}, ended(130), stopPassing{}, false},
		{"the trail ends short and the trip ended later: between its last fix and its end", []PlacedFix{fix(0, 0), fix(10, 20)}, ended(131), stopPassing{from: at(10), to: at(131)}, true},
		{"the trail ends short and the trip ended a second inside open: at its end", []PlacedFix{fix(0, 0), fix(10, 20)}, ended(1209), stopPassing{from: at(10), to: at(1209)}, true},
		{"the trail ends short and the trip ended a second after open: open after its last fix", []PlacedFix{fix(0, 0), fix(10, 20)}, ended(1211), stopPassing{from: at(10), to: at(1210)}, true},
		{"the trail ends short and the trip ended hours later: open after its last fix", []PlacedFix{fix(0, 0), fix(10, 20)}, ended(5 * 3600), stopPassing{from: at(10), to: at(1210)}, true},
		{"the trail ends short and the trip runs on: open after its last fix", []PlacedFix{fix(0, 0), fix(10, 20)}, nil, stopPassing{from: at(10), to: at(1210)}, true},
		{"no fixes, the trip ended: between its start and end", nil, ended(60), stopPassing{from: at(-30), to: at(60)}, true},
		{"no fixes, the trip ended hours later: open after its start", nil, ended(5 * 3600), stopPassing{from: at(-30), to: at(1170)}, true},
		{"no fixes, the trip runs on: open after its start", nil, nil, stopPassing{from: at(-30), to: at(1170)}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			run := model.TripSummary{StartTime: at(-30), EndTime: tc.end}
			got, served := runPassing(tc.fixes, 30, run, open)
			require.Equal(t, tc.served, served)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestStopPassing_Between(t *testing.T) {
	at := func(m int) time.Time { return reportingtest.ReportDayStart.Add(time.Duration(m) * time.Minute) }
	a, b := at(10), at(20)
	tests := []struct {
		name string
		p    stopPassing
		want bool
	}{
		{"inside", stopPassing{from: at(12), to: at(14)}, true},
		{"across both", stopPassing{from: at(5), to: at(25)}, true},
		{"ends as the gap starts", stopPassing{from: at(5), to: at(10)}, false},
		{"starts as the gap ends", stopPassing{from: at(20), to: at(25)}, false},
		{"ends a second into it", stopPassing{from: at(5), to: at(10).Add(time.Second)}, true},
		{"starts a second before it ends", stopPassing{from: at(20).Add(-time.Second), to: at(25)}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.p.between(a, b))
		})
	}
}

func TestGapCounts_Add(t *testing.T) {
	judged := func(gap, scheduled time.Duration) StopGap { return StopGap{Gap: gap, Scheduled: scheduled} }
	tests := []struct {
		name string
		gap  StopGap
		want GapCounts
	}{
		{"under a quarter of the scheduled gap is bunched", judged(149*time.Second, 10*time.Minute),
			GapCounts{Gaps: 1, Bunched: 1, SumGapS: 149, SumGapSq: 149 * 149, SumScheduledS: 600, SumScheduledSq: 360000}},
		{"exactly a quarter is not", judged(150*time.Second, 10*time.Minute),
			GapCounts{Gaps: 1, SumGapS: 150, SumGapSq: 22500, SumScheduledS: 600, SumScheduledSq: 360000}},
		{"two vehicles in the same second", judged(0, 10*time.Minute),
			GapCounts{Gaps: 1, Bunched: 1, SumScheduledS: 600, SumScheduledSq: 360000}},
		{"exactly half again is not long", judged(15*time.Minute, 10*time.Minute),
			GapCounts{Gaps: 1, SumGapS: 900, SumGapSq: 810000, SumScheduledS: 600, SumScheduledSq: 360000}},
		{"a second more is long", judged(15*time.Minute+time.Second, 10*time.Minute),
			GapCounts{Gaps: 1, LongGaps: 1, SumGapS: 901, SumGapSq: 811801, SumScheduledS: 600, SumScheduledSq: 360000}},
		{"unknown counts nothing else", StopGap{Unknown: true}, GapCounts{Unknown: 1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var c GapCounts
			c.add(tc.gap)
			assert.Equal(t, tc.want, c)
		})
	}

	var c GapCounts
	c.add(judged(2*time.Minute, 10*time.Minute))
	c.add(judged(18*time.Minute, 10*time.Minute))
	c.add(StopGap{Unknown: true})
	assert.Equal(t, GapCounts{Gaps: 2, Bunched: 1, LongGaps: 1, Unknown: 1, SumGapS: 1200, SumGapSq: 14400 + 1166400, SumScheduledS: 1200, SumScheduledSq: 720000}, c,
		"counts and sums add up")
}

func TestGapCounts_ExtraWait(t *testing.T) {
	ten := 10 * time.Minute
	tests := []struct {
		name string
		gaps []time.Duration
		want *int
	}{
		{"none judged", nil, nil},
		{"every gap as scheduled", []time.Duration{ten, ten}, ptr(0)},
		// (120^2 + 1080^2) / (2 * 1200) = 492, against 300 scheduled.
		{"a vehicle bunched behind another, then a long gap", []time.Duration{2 * time.Minute, 18 * time.Minute}, ptr(192)},
		// (700^2 + 500^2) / (2 * 1200) = 308.3.
		{"to the second", []time.Duration{700 * time.Second, 500 * time.Second}, ptr(8)},
		{"two vehicles in the same second: nobody waited", []time.Duration{0}, ptr(-300)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var c GapCounts
			for _, g := range tc.gaps {
				c.add(StopGap{Gap: g, Scheduled: ten})
			}
			c.add(StopGap{Unknown: true})
			assert.Equal(t, tc.want, c.ExtraWait())
		})
	}
}

func ptr(n int) *int { return &n }

func TestGapRatioTenth(t *testing.T) {
	ten := 10 * time.Minute
	tests := []struct {
		gap  time.Duration
		want int
	}{
		{0, 0},
		{59 * time.Second, 0},
		{time.Minute, 1},
		{ten, 10},
		{3*ten - time.Second, 29},
		{3 * ten, 30},
		{2 * time.Hour, 30},
	}
	for _, tc := range tests {
		t.Run(tc.gap.String(), func(t *testing.T) {
			assert.Equal(t, tc.want, gapRatioTenth(StopGap{Gap: tc.gap, Scheduled: ten}))
		})
	}
}

func TestMostOften(t *testing.T) {
	assert.Nil(t, mostOften(map[time.Duration]int{}))
	assert.Equal(t, ptr(600), mostOften(map[time.Duration]int{10 * time.Minute: 3, 15 * time.Minute: 1}))
	assert.Equal(t, ptr(300), mostOften(map[time.Duration]int{10 * time.Minute: 2, 5 * time.Minute: 2, 15 * time.Minute: 2, 20 * time.Minute: 1}),
		"the shortest of those seen as often")
}

// TestRouteGaps_Directions: a route's trips are grouped by direction_id, or
// by headsign where the feed gives none, in that order; each direction with
// a headway trip is listed even with nothing run, and a route with only GX,
// a timetabled trip with no other within 12 minutes, has none.
func TestRouteGaps_Directions(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	rep := &ServiceReport{Date: "2026-09-02", Location: ix.Timezone()}
	headsign := func(id, sign string, direction int) *rider.TripInfo {
		trip := *ridertest.MustTrip(t, ix, "GN")
		trip.ID, trip.Headsign, trip.DirectionID = id, sign, direction
		return &trip
	}
	trips := []*rider.TripInfo{
		ridertest.MustTrip(t, ix, "GS"),
		headsign("GD", "Downtown", -1),
		ridertest.MustTrip(t, ix, "GN"),
		headsign("GV", "Northgate", 0),
		headsign("GA", "Airport", -1),
		ridertest.MustTrip(t, ix, "GX"),
	}
	none := `"gaps_judged":0,"bunched":0,"long_gaps":0,"unknown":0,"extra_wait_s":null,"scheduled_gap_s":null`
	// The directions are grouped in a map, so the order is worked out many
	// times over.
	for range 20 {
		gaps := routeGaps(rep, trips, reportingtest.ReportDayStart, nil, nil, testReportSettings)
		encoded, err := json.Marshal(gaps)
		require.NoError(t, err)
		require.JSONEq(t, `[
			{"direction_id":null,"headsign":"Airport",`+none+`},
			{"direction_id":null,"headsign":"Downtown",`+none+`},
			{"direction_id":0,"headsign":"North",`+none+`},
			{"direction_id":1,"headsign":"South",`+none+`}
		]`, string(encoded))
		for _, d := range gaps {
			require.NotNil(t, d.Hours, "kept as an empty list")
		}
	}

	assert.Empty(t, routeGaps(rep, []*rider.TripInfo{ridertest.MustTrip(t, ix, "GX")}, reportingtest.ReportDayStart, nil, nil, testReportSettings),
		"a route run only by a timetable less often than every 12 minutes")
}

// TestDirectionStops_Timetable is the gap maths on route 6, by timetable
// every 10 minutes from 07:00 to 07:30 and then at 07:42, 12 minutes later:
// frequent from 07:00 up to a spacing after 07:42 at ST1, and five minutes
// later at ST2. 6A at 06:30 and 6G at 07:55 have no departure within 12
// minutes of theirs, so they are On time's alone.
func TestDirectionStops_Timetable(t *testing.T) {
	ix := reportingtest.TimetableFixtureIndex(t)
	route6 := make([]*rider.TripInfo, 0, 7)
	for _, id := range []string{"6A", "6B", "6C", "6D", "6E", "6F", "6G"} {
		route6 = append(route6, ridertest.MustTrip(t, ix, id))
	}
	run := func(tripID string, leave time.Duration) reportingtest.GapRun {
		return reportingtest.GapRun{Name: tripID, TripID: tripID, Legs: reportingtest.North(leave, leave+5*time.Minute)}
	}
	tests := []struct {
		name string
		runs []reportingtest.GapRun
		want []string
	}{
		{"every 10 minutes, on time",
			[]reportingtest.GapRun{run("6B", reportingtest.HMS(7, 0, 0)), run("6C", reportingtest.HMS(7, 10, 0))},
			[]string{"ST1 07:10:06 10m0s of 10m0s", "ST2 07:15:06 10m0s of 10m0s"}},
		{"bunched",
			[]reportingtest.GapRun{run("6B", reportingtest.HMS(7, 0, 0)), run("6C", reportingtest.HMS(7, 8, 0)), run("6D", reportingtest.HMS(7, 10, 0))},
			[]string{"ST1 07:08:06 8m0s of 10m0s", "ST1 07:10:06 2m0s of 10m0s", "ST2 07:13:06 8m0s of 10m0s", "ST2 07:15:06 2m0s of 10m0s"}},
		{"12 minutes after 6E, 6F is frequent",
			[]reportingtest.GapRun{run("6E", reportingtest.HMS(7, 30, 0)), run("6F", reportingtest.HMS(7, 42, 0))},
			[]string{"ST1 07:42:06 12m0s of 12m0s", "ST2 07:47:06 12m0s of 12m0s"}},
		{"a vehicle on time is judged against the spacing up to its departure, not the 12 minutes after it",
			[]reportingtest.GapRun{run("6D", reportingtest.HMS(7, 20, 0)), run("6E", reportingtest.HMS(7, 30, 0))},
			[]string{"ST1 07:30:06 10m0s of 10m0s", "ST2 07:35:06 10m0s of 10m0s"}},
		{"6G, 13 minutes after 6F, is not in the order even leaving early inside the stretch",
			[]reportingtest.GapRun{run("6F", reportingtest.HMS(7, 42, 0)), run("6G", reportingtest.HMS(7, 50, 0))},
			[]string{}},
		{"6A, alone at 06:30, is not in the order even running late into it",
			[]reportingtest.GapRun{run("6B", reportingtest.HMS(7, 0, 0)), run("6A", reportingtest.HMS(7, 5, 0)), run("6C", reportingtest.HMS(7, 10, 0))},
			[]string{"ST1 07:10:06 10m0s of 10m0s", "ST2 07:15:06 10m0s of 10m0s"}},
		{"a late last vehicle is held to the last spacing, for one spacing",
			[]reportingtest.GapRun{run("6E", reportingtest.HMS(7, 30, 0)), run("6F", reportingtest.HMS(7, 53, 0))},
			[]string{"ST1 07:53:06 23m0s of 12m0s", "ST2 07:58:06 23m0s of 12m0s"}},
		{"after that, nothing is judged",
			[]reportingtest.GapRun{run("6E", reportingtest.HMS(7, 30, 0)), run("6F", reportingtest.HMS(7, 54, 0))},
			[]string{}},
		{"before the first departure, nothing is judged",
			[]reportingtest.GapRun{run("6B", reportingtest.HMS(6, 50, 0)), run("6C", reportingtest.HMS(6, 59, 0))},
			[]string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runs, trails := reportingtest.GapTrips(t, ix, 1, tc.runs)
			assert.Equal(t, tc.want, gapLines(t, route6, runs, trails))
		})
	}
}

// TestDirectionStops_MixedGroup: on route 7 the timetable every 10 minutes
// adds to 7F every 20, making every 6m40s while both run, and the runs of
// both are in the order. Once the timetable's last spacing is past, 7F
// alone is due.
func TestDirectionStops_MixedGroup(t *testing.T) {
	ix := reportingtest.TimetableFixtureIndex(t)
	route7 := []*rider.TripInfo{ridertest.MustTrip(t, ix, "7F"), ridertest.MustTrip(t, ix, "7B"), ridertest.MustTrip(t, ix, "7C"), ridertest.MustTrip(t, ix, "7D")}
	runs, trails := reportingtest.GapTrips(t, ix, 1, slices.DeleteFunc(slices.Clone(reportingtest.TimetableDayRuns), func(run reportingtest.GapRun) bool { return run.TripID[0] == '6' }))
	assert.Equal(t, []string{
		"ST1 08:05:06 5m0s of 6m40s", "ST1 08:16:06 11m0s of 6m40s", "ST1 08:20:06 4m0s of 6m40s", "ST1 08:25:06 5m0s of 6m40s", "ST1 08:40:06 15m0s of 20m0s",
		"ST2 08:10:06 5m0s of 6m40s", "ST2 08:21:06 11m0s of 6m40s", "ST2 08:25:06 4m0s of 6m40s", "ST2 08:30:06 5m0s of 6m40s", "ST2 08:45:06 15m0s of 20m0s",
	}, gapLines(t, route7, runs, trails))
}

// TestRouteGaps_FrequentTimetable: a direction run by timetable alone is
// listed when two of its departures from a stop it is measured at are 12
// minutes apart, even with nothing run, and not when they are 13.
func TestRouteGaps_FrequentTimetable(t *testing.T) {
	ix := reportingtest.TimetableFixtureIndex(t)
	rep := &ServiceReport{Date: "2026-09-02", Location: ix.Timezone()}
	none := `"gaps_judged":0,"bunched":0,"long_gaps":0,"unknown":0,"extra_wait_s":null,"scheduled_gap_s":null`
	gaps := routeGaps(rep, []*rider.TripInfo{ridertest.MustTrip(t, ix, "6E"), ridertest.MustTrip(t, ix, "6F")}, reportingtest.ReportDayStart, nil, nil, testReportSettings)
	encoded, err := json.Marshal(gaps)
	require.NoError(t, err)
	assert.JSONEq(t, `[{"direction_id":0,"headsign":"North",`+none+`}]`, string(encoded), "07:30 and 07:42")
	assert.Empty(t, routeGaps(rep, []*rider.TripInfo{ridertest.MustTrip(t, ix, "6F"), ridertest.MustTrip(t, ix, "6G")}, reportingtest.ReportDayStart, nil, nil, testReportSettings),
		"07:42 and 07:55")
}
