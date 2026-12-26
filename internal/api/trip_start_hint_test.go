package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startNextTrip ends bus-1's trip and starts its next one, tripID, through the
// handlers, as a driver app does between two runs of a block.
func startNextTrip(t *testing.T, tracker *tracking.Tracker, tripID string) {
	t.Helper()
	// End/start the trip strictly before ReportOn's time.Now() authorization
	// timestamp so coarse system clocks cannot tie removedAt with authorizedAt.
	removed := time.Now().Add(-time.Second)
	tracker.SetClock(func() time.Time { return removed })
	defer tracker.SetClock(time.Now)

	end := HandleEndTrip(&mockTripEnder{vehicleID: "bus-1"}, tracker)
	require.Equal(t, http.StatusOK, tripRequest(t, end, "42", EndTripRequest{TripID: 1}).Code)
	require.Empty(t, tracker.ActiveVehicles(), "ending the trip takes the vehicle out of the feed")

	starter := &mockTripStarter{trip: &store.TripResponse{ID: 2, UserID: 42, VehicleID: "bus-1", GtfsTripID: tripID, Status: "active"}}
	start := HandleStartTrip(starter, nil, tracker)
	require.Equal(t, http.StatusCreated, tripRequest(t, start, "42", StartTripRequest{VehicleID: "bus-1", GtfsTripID: tripID}).Code)
}

// On T3's loop the terminal is both the first and the last stop. Ending a run
// takes the vehicle out of the tracker, so the next run's first fix there has
// no place to start from; nearer the closing pass, it would be STOPPED_AT the
// last stop, and the hint would keep it there through the layover.
func TestTracker_NewTripAfterEndTripStartsAtItsFirstStop(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t3 := ridertest.MustTrip(t, ix, "T3")
	tracker := trackingtest.NewPlacingTracker(t, ix)

	trackingtest.ReportOn(t, tracker, "T3", "20260902", t3.Shape.PointAt(t3.Shape.Length-30))
	finished := trackingtest.ReportOn(t, tracker, "T3", "20260902", ridertest.LoopClosingCorner(t3))
	require.Equal(t, 4, finished.StopSequence, "the run ends at its last stop")

	startNextTrip(t, tracker, "T5")

	started := trackingtest.ReportOn(t, tracker, "T5", "20260902", ridertest.LoopOpeningCorner(t3))
	assert.Equal(t, "LP1", started.StopID)
	assert.Equal(t, 1, started.StopSequence, "a new trip starts at its first stop, not its last")
	assert.True(t, started.StoppedAt)

	// Only the first report starts from the start of the shape: after it the
	// vehicle's own place is the hint, and it drives the loop round to the
	// last stop.
	sequences := []int{trackingtest.ReportOn(t, tracker, "T5", "20260902", ridertest.LoopClosingCorner(t3)).StopSequence}
	for _, along := range []float64{300, 700, 1100, 1500, 1800, 1950} {
		sequences = append(sequences, trackingtest.ReportOn(t, tracker, "T5", "20260902", t3.Shape.PointAt(along)).StopSequence)
	}
	sequences = append(sequences, trackingtest.ReportOn(t, tracker, "T5", "20260902", ridertest.LoopClosingCorner(t3)).StopSequence)
	assert.Equal(t, []int{1, 2, 2, 3, 3, 4, 4, 4}, sequences)
}

// The same on T6, an out-and-back whose return leg ends 15 m east of where the
// outbound leg starts. The next run's first fix at the terminal, 9 m east of
// ST1, is nearer the return leg's end: without the start of the shape as its
// hint, the vehicle was put at RT1, the trip's last stop, and kept on the
// return leg while it drove the outbound one.
func TestTracker_NewOutAndBackRunAfterEndTripStaysOutbound(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	tracker := trackingtest.NewPlacingTracker(t, ix)

	finished := trackingtest.ReportOn(t, tracker, "T6", "20260902", t6.Shape.PointAt(t6.Shape.Length))
	require.Equal(t, "RT1", finished.StopID)

	startNextTrip(t, tracker, "T6")

	var got []string
	for _, pos := range []rider.LatLon{
		rider.OffsetMetres(t6.Shape.Points[0], 0, 9),
		t6.Shape.PointAt(100),
		t6.Shape.PointAt(300),
	} {
		got = append(got, trackingtest.ReportOn(t, tracker, "T6", "20260903", pos).StopID)
	}
	assert.Equal(t, []string{"ST1", "ST2", "ST2"}, got, "the next run starts outbound, from its first stop")
}

// A start the store refuses, here because another driver is on the vehicle,
// starts no trip: the running trip's next fix at the loop's terminal is still
// at its last stop, not sent back to its first.
func TestHandleStartTrip_RefusedStartKeepsTheRunningTripsPlace(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t3 := ridertest.MustTrip(t, ix, "T3")
	tracker := trackingtest.NewPlacingTracker(t, ix)

	require.Equal(t, 4, trackingtest.ReportOn(t, tracker, "T3", "20260902", t3.Shape.PointAt(t3.Shape.Length-30)).StopSequence)

	start := HandleStartTrip(&mockTripStarter{err: store.ErrVehicleBusy}, nil, tracker)
	require.Equal(t, http.StatusConflict, tripRequest(t, start, "43", StartTripRequest{VehicleID: "bus-1"}).Code)

	assert.Equal(t, 4, trackingtest.ReportOn(t, tracker, "T3", "20260902", ridertest.LoopClosingCorner(t3)).StopSequence)
}
