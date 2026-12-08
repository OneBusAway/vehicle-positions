package admin

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// runningT1 is fixture trip 1, T1, still running at 08:01, a minute after it
// left ST1: ST2 (due 08:05) and ST3 (08:10) are ahead of it.
func runningT1(t *testing.T, ix *rider.Index) (model.TripSummary, []model.LocationPoint) {
	t.Helper()
	trip, points := fixtureTrip(t, ix, 1)
	var sofar []model.LocationPoint
	for _, p := range points {
		if p.Timestamp <= reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 1, 0)).Unix() {
			sofar = append(sofar, p)
		}
	}
	trip.Status = "active"
	return trip, sofar
}

// t1Predicted is what a predictor might say of T1 at 08:01: at ST1, which it
// has passed, now, then ST2 45 s late and ST3 a minute and a half late, to
// the nearest second.
func t1Predicted() []tracking.PredictedArrival {
	day := reportingtest.ReportDayStart
	return []tracking.PredictedArrival{
		{StopID: "ST1", StopSequence: 1, Time: day.Add(reportingtest.HMS(8, 1, 0)), Delay: time.Minute},
		{StopID: "ST2", StopSequence: 2, Time: day.Add(reportingtest.HMS(8, 5, 45)), Delay: 45 * time.Second},
		{StopID: "ST3", StopSequence: 3, Time: day.Add(reportingtest.HMS(8, 11, 30)), Delay: 89*time.Second + 600*time.Millisecond},
	}
}

// TestTripDetail_ExpectedAtStopsAhead: a stop ahead of a running trip that has
// a predicted arrival shows it, with how far it is from the timetable, and the
// card says where it comes from. A stop passed keeps what the trail says.
func TestTripDetail_ExpectedAtStopsAhead(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trip, sofar := runningT1(t, ix)
	d := newTripDetail(trip, sofar, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)

	d.expect(t1Predicted())

	require.Len(t, d.Stops, 3)
	assert.True(t, d.Expected)
	assert.Equal(t, "08:00:06", d.Stops[0].Passed)
	assert.Empty(t, d.Stops[0].Expected, "a stop passed is not expected")
	assert.Equal(t, "08:05:45", d.Stops[1].Expected)
	assert.Equal(t, "0:45 late", d.Stops[1].ExpectedDelay.Text)
	assert.Equal(t, "08:11:30", d.Stops[2].Expected)
	assert.Equal(t, "1:30 late", d.Stops[2].ExpectedDelay.Text)

	body := renderTripDetailContent(t, d)
	assert.Contains(t, body, `<th><span class="hide-phone">Passed or expected</span><span class="only-phone">Passed</span></th>`,
		"the column holds both, and its header says so where there is room; on a phone each expected time says so itself")
	assert.Contains(t, body, `<span class="muted">expected 08:05:45</span>`)
	assert.Contains(t, body, `<span class="muted">1:30 late</span>`)
	assert.Contains(t, body, `<p class="card-note">Scheduled 08:00 to 08:10. Expected times are predicted from how long vehicles have taken between these stops before.</p>`)
	assert.NotContains(t, body, "not yet")
}

// TestTripDetail_NothingExpected: with no predictions, on an ended trip and on
// a trip with no timetable, the page is as it was before there were any.
func TestTripDetail_NothingExpected(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trip, sofar := runningT1(t, ix)

	none := newTripDetail(trip, sofar, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	none.expect(nil)
	want := newTripDetail(trip, sofar, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.Equal(t, want, none)
	body := renderTripDetailContent(t, none)
	assert.Contains(t, body, `<span class="muted">not yet</span>`)
	assert.Contains(t, body, `<th>Passed</th>`)
	assert.NotContains(t, body, "Expected times")

	trip.Status = "completed"
	ended := newTripDetail(trip, sofar, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	ended.expect(t1Predicted())
	assert.False(t, ended.Expected, "an ended trip expects nothing")

	headway := ridertest.FrequencyFixtureIndex(t)
	summary := model.TripSummary{ID: 5, VehicleID: "bus-1", RouteID: "R1", GtfsTripID: "T1", StartTime: reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 17, 0)), Status: "active"}
	untimed := newTripDetail(summary, nil, headway, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	untimed.expect(t1Predicted())
	assert.False(t, untimed.Expected, "a trip with no timetable has no delay to predict from")
}
