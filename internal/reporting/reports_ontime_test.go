package reporting

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

func TestReportSettings_Verdict(t *testing.T) {
	cases := []struct {
		name      string
		deviation time.Duration
		want      StopVerdict
	}{
		{"one second past a minute early", -61 * time.Second, stopEarly},
		{"exactly a minute early", -60 * time.Second, stopOnTime},
		{"on schedule", 0, stopOnTime},
		{"exactly five minutes late", 300 * time.Second, stopOnTime},
		{"one second past five minutes late", 301 * time.Second, stopLate},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, testReportSettings.Verdict(tc.deviation))
		})
	}

	strict := ReportSettings{OnTimeEarly: 0, OnTimeLate: time.Minute}
	assert.Equal(t, stopEarly, strict.Verdict(-time.Second), "a zero early margin leaves no early tolerance")
	assert.Equal(t, stopOnTime, strict.Verdict(0))
}

func TestPassedAt(t *testing.T) {
	base := time.Date(2026, 9, 2, 15, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	fix := func(s int, along float64) PlacedFix { return PlacedFix{at: at(s), Along: along} }

	cases := []struct {
		name   string
		fixes  []PlacedFix
		target float64
		want   time.Time
		known  bool
	}{
		{"interpolated between the fixes either side", []PlacedFix{fix(0, 0), fix(10, 100), fix(20, 200)}, 130, at(13), true},
		{"a fix exactly at the target", []PlacedFix{fix(0, 0), fix(10, 100)}, 100, at(10), true},
		{"rounded to the second", []PlacedFix{fix(0, 0), fix(10, 30)}, 10, at(3), true},
		{"the first time it got there, not a later return", []PlacedFix{fix(0, 0), fix(10, 100), fix(20, 50), fix(30, 150)}, 75, at(8), true},
		{"the first fix already past it", []PlacedFix{fix(0, 200), fix(10, 300)}, 100, time.Time{}, false},
		{"no fix got there", []PlacedFix{fix(0, 0), fix(10, 90)}, 100, time.Time{}, false},
		{"no fixes", nil, 100, time.Time{}, false},
		{"exactly two minutes either side", []PlacedFix{fix(0, 0), fix(240, 200)}, 100, at(120), true},
		{"over two minutes since the fix before", []PlacedFix{fix(0, 0), fix(130, 100), fix(140, 200)}, 99, time.Time{}, false},
		{"over two minutes to the fix after", []PlacedFix{fix(0, 0), fix(10, 1), fix(140, 101)}, 2, time.Time{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, known := PassedAt(tc.fixes, tc.target)
			require.Equal(t, tc.known, known)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestLeftStopAt: a run has left a stop 30 m past it, or at the end of the
// shape when the stop is nearer the end than that.
func TestLeftStopAt(t *testing.T) {
	t1 := *ridertest.MustTrip(t, reportingtest.ReportFixtureIndex(t), "T1")
	t1.StopTimes = slices.Clone(t1.StopTimes)
	assert.InDelta(t, 530, LeftStopAt(&t1, 1), 0.001)
	t1.StopTimes[1].AlongShape = t1.Shape.Length - 10
	assert.InDelta(t, t1.Shape.Length, LeftStopAt(&t1, 1), 0.001)
}

func TestJudgedStops(t *testing.T) {
	stops := func(timepoints ...bool) []rider.StopTimeInfo {
		out := make([]rider.StopTimeInfo, 0, len(timepoints))
		for _, tp := range timepoints {
			out = append(out, rider.StopTimeInfo{Timepoint: tp})
		}
		return out
	}
	assert.Equal(t, []int{0, 1, 2}, JudgedStops(stops(true, true, true)), "every stop a timepoint")
	assert.Equal(t, []int{0, 2}, JudgedStops(stops(true, false, true)), "only the timepoints")
	assert.Equal(t, []int{0, 1, 2}, JudgedStops(stops(false, false, false)), "none marked: every stop")
	assert.Empty(t, JudgedStops(nil))
}

func TestPlaceFixes_LeavesOutFixesOffTheRoute(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	maxShapeDistance := testReportSettings.MaxShapeDistance
	at := func(along, east float64) rider.LatLon {
		return rider.OffsetMetres(t1.Shape.PointAt(along), 0, east)
	}
	accuracy := 50.0
	points := []model.LocationPoint{
		// Out of time order, as two driver trips of one run are merged.
		{Latitude: at(300, 0).Lat, Longitude: at(300, 0).Lon, Timestamp: 30},
		{Latitude: at(100, 0).Lat, Longitude: at(100, 0).Lon, Timestamp: 10},
		// 100 m off: past the off-route distance.
		{Latitude: at(200, 100).Lat, Longitude: at(200, 100).Lon, Timestamp: 20},
		// 100 m off too, but its own accuracy of 50 m takes the tolerance to 110 m.
		{Latitude: at(250, 100).Lat, Longitude: at(250, 100).Lon, Timestamp: 25, Accuracy: &accuracy},
	}

	fixes := PlaceFixes(t1, points, maxShapeDistance)
	require.Len(t, fixes, 3)
	assert.Equal(t, []int64{10, 25, 30}, []int64{fixes[0].at.Unix(), fixes[1].at.Unix(), fixes[2].at.Unix()})
	assert.InDelta(t, 100, fixes[0].Along, 0.5)
	assert.InDelta(t, 250, fixes[1].Along, 0.5)
	assert.InDelta(t, 300, fixes[2].Along, 0.5)
}

func TestEvaluateRuns_FixtureDay(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)

	seconds := func(s int) *time.Duration { d := time.Duration(s) * time.Second; return &d }
	want := map[string]RunEvaluation{
		// Waiting at the first stop before leaving on time is not early.
		"T1": {departure: seconds(6), arrival: seconds(-16), counts: stopCounts{onTime: 3}},
		"RE": {departure: seconds(-174), arrival: seconds(-586), counts: stopCounts{early: 3}},
		"RL": {departure: seconds(426), arrival: seconds(214), counts: stopCounts{late: 2, onTime: 1}},
		// Interpolated across the silence, ST2 would be on time at 13:07:03.
		"RG": {departure: seconds(6), arrival: seconds(-16), counts: stopCounts{onTime: 2, unknown: 1}},
		"RM": {departure: seconds(6), arrival: seconds(-16), counts: stopCounts{onTime: 3}},
		"T3": {departure: seconds(3), arrival: seconds(-6), counts: stopCounts{onTime: 4}},
		"OB": {departure: seconds(6), arrival: seconds(-6), counts: stopCounts{onTime: 5}},
	}
	require.Len(t, want, len(reportingtest.ReportFixtureRuns))
	for i, run := range reportingtest.ReportFixtureRuns {
		t.Run(run.TripID, func(t *testing.T) {
			trip := ridertest.MustTrip(t, ix, run.TripID)
			got := EvaluateRuns(trip, reportingtest.ReportDayStart, [][]model.LocationPoint{trails[trips[i].ID]}, testReportSettings)
			assert.Equal(t, want[run.TripID], got)
		})
	}
}

// TestEvaluateRuns_OutAndBackKeepsTheReturnLeg pins what the hint is for: on
// OB's way back every fix is nearer the outbound leg, and placed with no hint
// they would land there, leaving OB4 and OB5 never reached.
func TestEvaluateRuns_OutAndBackKeepsTheReturnLeg(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	ob := ridertest.MustTrip(t, ix, "OB")
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	var points []model.LocationPoint
	for _, tr := range trips {
		if tr.GtfsTripID == "OB" {
			points = trails[tr.ID]
		}
	}
	require.NotEmpty(t, points)

	returning := 0
	for _, p := range points {
		pos := rider.LatLon{Lat: p.Latitude, Lon: p.Longitude}
		if nearest := ob.Shape.Project(pos, nil); nearest.AlongShape < 1000 && time.Unix(p.Timestamp, 0).After(reportingtest.ReportDayStart.Add(reportingtest.HMS(14, 11, 0))) {
			returning++
		}
	}
	require.NotZero(t, returning, "the fixture's return leg must be nearer the outbound leg, or this test proves nothing")

	fixes := PlaceFixes(ob, points, testReportSettings.MaxShapeDistance)
	assert.Greater(t, fixes[len(fixes)-1].Along, ob.StopTimes[4].AlongShape-tracking.StoppedAtDistance)
}

func TestEvaluateRuns_Timepoints(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	rl := ridertest.MustTrip(t, ix, "RL")
	var points []model.LocationPoint
	for _, tr := range trips {
		if tr.GtfsTripID == "RL" {
			points = trails[tr.ID]
		}
	}

	// RL is late at ST1 and ST2 and on time at ST3: judged only at ST1 and
	// ST3, it is one of each.
	marked := *rl
	marked.StopTimes = slices.Clone(rl.StopTimes)
	marked.StopTimes[1].Timepoint = false
	got := EvaluateRuns(&marked, reportingtest.ReportDayStart, [][]model.LocationPoint{points}, testReportSettings)
	assert.Equal(t, stopCounts{late: 1, onTime: 1}, got.counts)
}

// TestEvaluateRuns_EndsShortOfTheLastStop: a bus that pulls in 15 m short of
// its terminal has reached it, though it never gets to the end of the shape.
func TestEvaluateRuns_EndsShortOfTheLastStop(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	legs := []reportingtest.ReportLeg{
		{At: reportingtest.HMS(7, 57, 0), Along: 0}, {At: reportingtest.HMS(8, 0, 0), Along: 0},
		{At: reportingtest.HMS(8, 1, 40), Along: 500}, {At: reportingtest.HMS(8, 8, 10), Along: 500},
		{At: reportingtest.HMS(8, 9, 50), Along: t1.StopTimes[2].AlongShape - 15}, {At: reportingtest.HMS(8, 15, 0), Along: t1.StopTimes[2].AlongShape - 15},
	}

	got := EvaluateRuns(t1, reportingtest.ReportDayStart, [][]model.LocationPoint{reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, legs, nil)}, testReportSettings)
	require.NotNil(t, got.arrival)
	assert.Equal(t, stopCounts{onTime: 3}, got.counts)
}

// TestEvaluateRuns_DoesNotJoinTwoVehicles: one vehicle stops reporting 400 m
// along and another starts 600 m along ten seconds later. Nobody was seen
// passing ST2 at 500 m, and a time worked out between the two vehicles would
// call it known.
func TestEvaluateRuns_DoesNotJoinTwoVehicles(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	first := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(7, 57, 0), Along: 0}, {At: reportingtest.HMS(8, 0, 0), Along: 0}, {At: reportingtest.HMS(8, 1, 20), Along: 400},
	}, nil)
	second := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(8, 1, 30), Along: 600}, {At: reportingtest.HMS(8, 2, 50), Along: t1.Shape.Length}, {At: reportingtest.HMS(8, 5, 0), Along: t1.Shape.Length},
	}, nil)

	got := EvaluateRuns(t1, reportingtest.ReportDayStart, [][]model.LocationPoint{first, second}, testReportSettings)
	require.NotNil(t, got.departure, "the first vehicle left ST1")
	require.NotNil(t, got.arrival, "the second vehicle reached ST3")
	// ST1 on time from the first vehicle, ST3 early from the second, and ST2
	// unknown.
	assert.Equal(t, stopCounts{onTime: 1, early: 1, unknown: 1}, got.counts)
}

// TestEvaluateRuns_TakesTheFirstRunToPassEachStop: T1 run on time and run
// again an hour later is on time, whichever run the store lists first.
func TestEvaluateRuns_TakesTheFirstRunToPassEachStop(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	onTime := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(7, 57, 0), reportingtest.HMS(8, 0, 0), reportingtest.HMS(8, 8, 10))(t1), nil)
	anHourLater := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(8, 57, 0), reportingtest.HMS(9, 0, 0), reportingtest.HMS(9, 8, 10))(t1), nil)

	for _, trails := range [][][]model.LocationPoint{{onTime, anHourLater}, {anHourLater, onTime}} {
		got := EvaluateRuns(t1, reportingtest.ReportDayStart, trails, testReportSettings)
		require.NotNil(t, got.departure)
		assert.Equal(t, 6*time.Second, *got.departure)
		assert.Equal(t, stopCounts{onTime: 3}, got.counts)
	}
}

// TestEvaluateRuns_ASecondVehicleFinishesTheTrip: the first vehicle breaks
// down past ST2 and a second one, starting short of where it stopped, takes
// the trip on to ST3 late. Each stop is judged on the vehicle that passed it.
func TestEvaluateRuns_ASecondVehicleFinishesTheTrip(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	brokeDown := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(7, 57, 0), Along: 0}, {At: reportingtest.HMS(8, 0, 0), Along: 0}, {At: reportingtest.HMS(8, 1, 40), Along: 500}, {At: reportingtest.HMS(8, 5, 0), Along: 500}, {At: reportingtest.HMS(8, 5, 40), Along: 700},
	}, nil)
	replacement := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(8, 20, 0), Along: 650}, {At: reportingtest.HMS(8, 21, 10), Along: t1.Shape.Length}, {At: reportingtest.HMS(8, 23, 0), Along: t1.Shape.Length},
	}, nil)

	got := EvaluateRuns(t1, reportingtest.ReportDayStart, [][]model.LocationPoint{brokeDown, replacement}, testReportSettings)
	require.NotNil(t, got.arrival)
	assert.Greater(t, *got.arrival, 10*time.Minute)
	assert.Equal(t, stopCounts{onTime: 2, late: 1}, got.counts)
}

// TestEvaluateRuns_ATripRunOnceIsItsRun: a driver alone on a trip is judged
// as the trip is, a stop with no report included, so the drivers of a day
// add up to its routes.
func TestEvaluateRuns_ATripRunOnceIsItsRun(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	for i, run := range reportingtest.ReportFixtureRuns {
		trip := ridertest.MustTrip(t, ix, run.TripID)
		whole, each := evaluateRuns(trip, reportingtest.ReportDayStart, [][]model.LocationPoint{trails[trips[i].ID]}, []int64{1}, testReportSettings)
		assert.Equal(t, []RunEvaluation{whole}, each, run.TripID)
	}

	// A driver who ended the trip past ST2 with nobody to take it on: ST3 is
	// a stop of theirs with no report.
	t1 := ridertest.MustTrip(t, ix, "T1")
	endedShort := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(7, 57, 0), Along: 0}, {At: reportingtest.HMS(8, 0, 0), Along: 0}, {At: reportingtest.HMS(8, 1, 40), Along: 500}, {At: reportingtest.HMS(8, 5, 0), Along: 500}, {At: reportingtest.HMS(8, 5, 40), Along: 700},
	}, nil)
	_, each := evaluateRuns(t1, reportingtest.ReportDayStart, [][]model.LocationPoint{endedShort}, []int64{1}, testReportSettings)
	require.Len(t, each, 1)
	assert.Equal(t, stopCounts{onTime: 2, unknown: 1}, each[0].counts)
}

// TestEvaluateRuns_EachDriverOfASharedTrip: the vehicle that broke down past
// ST2 is judged at ST1 and ST2 and the one that took the trip on at ST3.
// Neither has a stop with no report for the part the other drove.
func TestEvaluateRuns_EachDriverOfASharedTrip(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	brokeDown := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(7, 57, 0), Along: 0}, {At: reportingtest.HMS(8, 0, 0), Along: 0}, {At: reportingtest.HMS(8, 1, 40), Along: 500}, {At: reportingtest.HMS(8, 5, 0), Along: 500}, {At: reportingtest.HMS(8, 5, 40), Along: 700},
	}, nil)
	replacement := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(8, 20, 0), Along: 650}, {At: reportingtest.HMS(8, 21, 10), Along: t1.Shape.Length}, {At: reportingtest.HMS(8, 23, 0), Along: t1.Shape.Length},
	}, nil)

	whole, each := evaluateRuns(t1, reportingtest.ReportDayStart, [][]model.LocationPoint{brokeDown, replacement}, []int64{1, 2}, testReportSettings)
	assert.Equal(t, stopCounts{onTime: 2, late: 1}, whole.counts)
	require.Len(t, each, 2)
	assert.Equal(t, stopCounts{onTime: 2}, each[0].counts)
	require.NotNil(t, each[0].departure, "the first vehicle left ST1")
	assert.Equal(t, 6*time.Second, *each[0].departure)
	assert.Nil(t, each[0].arrival)
	assert.Equal(t, stopCounts{late: 1}, each[1].counts)
	assert.Nil(t, each[1].departure, "the second vehicle never left ST1")
	require.NotNil(t, each[1].arrival)
}

// TestEvaluateRuns_ATripRunTwiceIsJudgedForBoth: the trip is on time, as its
// first run was, and the driver who ran it again an hour later was late at
// every stop.
func TestEvaluateRuns_ATripRunTwiceIsJudgedForBoth(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	onTime := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(7, 57, 0), reportingtest.HMS(8, 0, 0), reportingtest.HMS(8, 8, 10))(t1), nil)
	anHourLater := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(8, 57, 0), reportingtest.HMS(9, 0, 0), reportingtest.HMS(9, 8, 10))(t1), nil)

	whole, each := evaluateRuns(t1, reportingtest.ReportDayStart, [][]model.LocationPoint{anHourLater, onTime}, []int64{1, 2}, testReportSettings)
	assert.Equal(t, stopCounts{onTime: 3}, whole.counts)
	require.Len(t, each, 2)
	assert.Equal(t, stopCounts{late: 3}, each[0].counts)
	assert.Equal(t, stopCounts{onTime: 3}, each[1].counts)
}

// TestEvaluateRuns_ASharedTripKeepsASilenceInsideARun: a phone silent past
// ST2 between two stops it reported at is a stop with no report of that
// driver's, shared trip or not.
func TestEvaluateRuns_ASharedTripKeepsASilenceInsideARun(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	silent := reportingtest.WithoutFixes(
		reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(7, 57, 0), reportingtest.HMS(8, 0, 0), reportingtest.HMS(8, 8, 10))(t1), nil),
		reportingtest.ReportDayStart, reportingtest.HMS(8, 6, 50), reportingtest.HMS(8, 9, 20))
	anHourLater := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(8, 57, 0), reportingtest.HMS(9, 0, 0), reportingtest.HMS(9, 8, 10))(t1), nil)

	_, each := evaluateRuns(t1, reportingtest.ReportDayStart, [][]model.LocationPoint{silent, anHourLater}, []int64{1, 2}, testReportSettings)
	require.Len(t, each, 2)
	assert.Equal(t, stopCounts{onTime: 2, unknown: 1}, each[0].counts)
	assert.Equal(t, stopCounts{late: 3}, each[1].counts)
}

// TestEvaluateRuns_ASharedTripIsCutOnEveryStopPassed: with ST2 the trip's
// only timepoint, a phone silent as it passes ST2 was still seen leaving ST1
// and reaching ST3, so ST2 is inside the part that driver drove and is a
// stop of theirs with no report. A vehicle that stopped short of ST2 has no
// stop: ST2 is outside the part it drove.
func TestEvaluateRuns_ASharedTripIsCutOnEveryStopPassed(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	marked := *t1
	marked.StopTimes = slices.Clone(t1.StopTimes)
	marked.StopTimes[0].Timepoint, marked.StopTimes[1].Timepoint, marked.StopTimes[2].Timepoint = false, true, false
	require.Equal(t, []int{1}, JudgedStops(marked.StopTimes))

	silent := reportingtest.WithoutFixes(
		reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(7, 57, 0), reportingtest.HMS(8, 0, 0), reportingtest.HMS(8, 8, 10))(t1), nil),
		reportingtest.ReportDayStart, reportingtest.HMS(8, 6, 50), reportingtest.HMS(8, 9, 20))
	stoppedShort := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(8, 27, 0), Along: 0}, {At: reportingtest.HMS(8, 30, 0), Along: 0}, {At: reportingtest.HMS(8, 31, 20), Along: 400},
	}, nil)
	anHourLater := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(8, 57, 0), reportingtest.HMS(9, 0, 0), reportingtest.HMS(9, 8, 10))(t1), nil)

	_, each := evaluateRuns(&marked, reportingtest.ReportDayStart, [][]model.LocationPoint{silent, stoppedShort, anHourLater}, []int64{1, 2, 3}, testReportSettings)
	require.Len(t, each, 3)
	require.NotNil(t, each[0].departure, "seen leaving ST1")
	require.NotNil(t, each[0].arrival, "and reaching ST3")
	assert.Equal(t, stopCounts{unknown: 1}, each[0].counts)
	require.NotNil(t, each[1].departure, "seen leaving ST1")
	assert.Equal(t, stopCounts{}, each[1].counts)
	assert.Equal(t, stopCounts{late: 1}, each[2].counts)
}

// TestEvaluateRuns_ADriversRunsOfATripAreOne: a driver who ended the trip
// past ST2 and started it again is alone on it, so the first run has the
// trip's figures and the second counts nothing more, not even a trip run.
// With another driver on the trip too, the two runs are still judged
// together: the stops of both, from ST1 to ST3.
func TestEvaluateRuns_ADriversRunsOfATripAreOne(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	ended := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(7, 57, 0), Along: 0}, {At: reportingtest.HMS(8, 0, 0), Along: 0}, {At: reportingtest.HMS(8, 1, 40), Along: 500}, {At: reportingtest.HMS(8, 5, 0), Along: 500}, {At: reportingtest.HMS(8, 5, 40), Along: 700},
	}, nil)
	startedAgain := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(8, 20, 0), Along: 650}, {At: reportingtest.HMS(8, 21, 10), Along: t1.Shape.Length}, {At: reportingtest.HMS(8, 23, 0), Along: t1.Shape.Length},
	}, nil)

	whole, each := evaluateRuns(t1, reportingtest.ReportDayStart, [][]model.LocationPoint{ended, startedAgain}, []int64{7, 7}, testReportSettings)
	assert.Equal(t, stopCounts{onTime: 2, late: 1}, whole.counts)
	assert.Equal(t, []RunEvaluation{whole, {repeat: true}}, each)
	assert.Equal(t, driverCounts{trips: 1, timetabled: 1, stops: stopCounts{onTime: 2, late: 1}, first: stopCounts{onTime: 1}}, runTally(each[0], testReportSettings))
	assert.Equal(t, driverCounts{}, runTally(each[1], testReportSettings))

	anHourLater := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(8, 57, 0), reportingtest.HMS(9, 0, 0), reportingtest.HMS(9, 8, 10))(t1), nil)
	for _, order := range []struct {
		trails  [][]model.LocationPoint
		drivers []int64
		first   int
	}{
		{[][]model.LocationPoint{ended, anHourLater, startedAgain}, []int64{7, 8, 7}, 0},
		{[][]model.LocationPoint{anHourLater, startedAgain, ended}, []int64{8, 7, 7}, 1},
	} {
		_, each := evaluateRuns(t1, reportingtest.ReportDayStart, order.trails, order.drivers, testReportSettings)
		require.Len(t, each, 3)
		for i, eval := range each {
			switch {
			case order.drivers[i] == 8:
				assert.Equal(t, stopCounts{late: 3}, eval.counts)
			case i == order.first:
				assert.Equal(t, stopCounts{onTime: 2, late: 1}, eval.counts, "the first of the driver's runs has both")
				assert.NotNil(t, eval.departure)
				assert.NotNil(t, eval.arrival)
			default:
				assert.Equal(t, RunEvaluation{repeat: true}, eval)
			}
		}
	}
}

// TestEvaluateRuns_ARunThatPlacedNoFixSharesNothing: a second driver who
// started the trip and sent nothing leaves the driver who drove it alone on
// it, with the trip's figures: ST3, which they never reached, is still a
// stop of theirs with no report. The run that sent nothing has no stop.
func TestEvaluateRuns_ARunThatPlacedNoFixSharesNothing(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	endedShort := reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, []reportingtest.ReportLeg{
		{At: reportingtest.HMS(7, 57, 0), Along: 0}, {At: reportingtest.HMS(8, 0, 0), Along: 0}, {At: reportingtest.HMS(8, 1, 40), Along: 500}, {At: reportingtest.HMS(8, 5, 0), Along: 500}, {At: reportingtest.HMS(8, 5, 40), Along: 700},
	}, nil)
	// A fix a kilometre east of the route is not placed on it.
	offRoute := []model.LocationPoint{{Latitude: t1.Shape.Points[0].Lat, Longitude: t1.Shape.Points[0].Lon + 0.01, Timestamp: reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 0, 0)).Unix()}}
	require.Empty(t, PlaceFixes(t1, offRoute, testReportSettings.MaxShapeDistance))

	for name, empty := range map[string][]model.LocationPoint{"no fix": nil, "no fix on the route": offRoute} {
		for _, emptyFirst := range []bool{false, true} {
			trails, at := [][]model.LocationPoint{endedShort, empty}, 0
			if emptyFirst {
				trails, at = [][]model.LocationPoint{empty, endedShort}, 1
			}
			whole, each := evaluateRuns(t1, reportingtest.ReportDayStart, trails, []int64{1, 2}, testReportSettings)
			require.Len(t, each, 2, name)
			assert.Equal(t, stopCounts{onTime: 2, unknown: 1}, whole.counts, name)
			assert.Equal(t, whole, each[at], name)
			assert.Equal(t, RunEvaluation{}, each[1-at], name)
		}
	}
}

// TestEvaluateRuns_ATripNobodyWasPlacedOn: two drivers who both sent nothing
// each have what one of them would alone, every stop with no report.
func TestEvaluateRuns_ATripNobodyWasPlacedOn(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	alone := RunEvaluation{counts: stopCounts{unknown: 3}}

	_, each := evaluateRuns(t1, reportingtest.ReportDayStart, [][]model.LocationPoint{nil}, []int64{1}, testReportSettings)
	assert.Equal(t, []RunEvaluation{alone}, each)
	_, each = evaluateRuns(t1, reportingtest.ReportDayStart, [][]model.LocationPoint{nil, nil}, []int64{1, 2}, testReportSettings)
	assert.Equal(t, []RunEvaluation{alone, alone}, each)
}

func TestEvaluateRuns_NoPoints(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	got := EvaluateRuns(ridertest.MustTrip(t, ix, "T1"), reportingtest.ReportDayStart, nil, testReportSettings)
	assert.Equal(t, RunEvaluation{counts: stopCounts{unknown: 3}}, got)
}

// TestEvaluateRuns_ShapeDrawnThroughStops: tracking.TripLocator does not place a
// vehicle on a shape drawn through the stops, and neither does the report, so
// a run of T4 driven exactly along that shape is unknown everywhere.
func TestEvaluateRuns_ShapeDrawnThroughStops(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t4 := ridertest.MustTrip(t, ix, "T4")
	require.True(t, t4.ShapeFromStops)
	points := reportingtest.DriveTrip(t4, reportingtest.ReportDayStart, reportingtest.StopLegs(reportingtest.HMS(9, 58, 0), reportingtest.HMS(10, 0, 0))(t4), nil)
	require.NotEmpty(t, points)

	got := EvaluateRuns(t4, reportingtest.ReportDayStart, [][]model.LocationPoint{points}, testReportSettings)
	assert.Equal(t, RunEvaluation{counts: stopCounts{unknown: 2}}, got)

	// Run by two drivers, each has what the one alone has: no vehicle is
	// placed on it, so nothing says which stops were whose.
	whole, each := evaluateRuns(t4, reportingtest.ReportDayStart, [][]model.LocationPoint{points, points}, []int64{1, 2}, testReportSettings)
	assert.Equal(t, got, whole)
	assert.Equal(t, []RunEvaluation{got, got}, each)
}

func TestStopCounts_Percentages(t *testing.T) {
	c := stopCounts{onTime: 9, early: 3, late: 2, unknown: 1}
	require.NotNil(t, c.onTimePercent())
	assert.Equal(t, 64.3, *c.onTimePercent(), "9 of the 14 known stops")
	require.NotNil(t, c.unknownPercent())
	assert.Equal(t, 6.7, *c.unknownPercent(), "1 of the 15 stops")

	allUnknown := stopCounts{unknown: 2}
	assert.Nil(t, allUnknown.onTimePercent(), "no stop known: no on-time share")
	assert.Equal(t, 100.0, *allUnknown.unknownPercent())

	assert.Nil(t, stopCounts{}.unknownPercent(), "nothing judged: no unknown share")
}
