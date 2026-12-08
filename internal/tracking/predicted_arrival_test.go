package tracking_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
)

// predictCall is what a locator asked its predictor.
type predictCall struct {
	trip     string
	dayStart time.Time
	tz       *time.Location
	along    float64
	at       time.Time
	delay    time.Duration
}

// TestTripLocator_PredictingArrivals: a locator with a predictor asks it, for
// each report it places with a known delay, with what it measured, and the
// tracker holds what it answers until the vehicle's next report.
func TestTripLocator_PredictingArrivals(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	var calls []predictCall
	predicted := []tracking.PredictedArrival{
		{StopID: "ST3", StopSequence: 3, Time: trackingtest.Clock(day, 12, 11, 0), Delay: time.Minute},
		{StopID: "RT2", StopSequence: 4, Time: trackingtest.Clock(day, 12, 16, 0), Delay: time.Minute},
	}
	predict := func(trip *rider.TripInfo, dayStart time.Time, tz *time.Location, along float64, at time.Time, delay time.Duration) []tracking.PredictedArrival {
		calls = append(calls, predictCall{trip.ID, dayStart, tz, along, at, delay})
		return predicted
	}
	plain := tracking.NewTripLocator(func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance)
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.SetTripLocator(plain.PredictingArrivals(predict))

	// Halfway from ST2 to ST3, where the timetable has T6 at 12:07:30, a
	// minute late.
	at := trackingtest.Clock(day, 12, 8, 30)
	require.True(t, tracker.UpdateAuthorized(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, at), time.Now()))

	require.Len(t, calls, 1)
	assert.Equal(t, "T6", calls[0].trip)
	assert.True(t, calls[0].dayStart.Equal(day))
	assert.Equal(t, ix.Timezone(), calls[0].tz)
	assert.InDelta(t, 750.5, calls[0].along, 0.5)
	assert.True(t, calls[0].at.Equal(at))
	// The timetable's time there is interpolated, to a nanosecond or so.
	assert.InDelta(t, 60, calls[0].delay.Seconds(), 1e-6)
	vehicles := tracker.ActiveVehicles()
	require.Len(t, vehicles, 1)
	assert.Equal(t, "ST3", vehicles[0].StopID)
	assert.Equal(t, predicted, vehicles[0].PredictedArrivals)

	// What the tracker hands out shares no memory with what it holds.
	vehicles[0].PredictedArrivals[0].StopID = "changed"
	assert.Equal(t, "ST3", tracker.ActiveVehicles()[0].PredictedArrivals[0].StopID)

	// A report whose delay is not known, a kilometre off the route, asks
	// nothing, and the predictions made from the report before it go.
	off := trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 800, at.Add(30*time.Second))
	off.Latitude += 0.01
	require.True(t, tracker.UpdateAuthorized(off, time.Now()))
	assert.Len(t, calls, 1)
	assert.Nil(t, tracker.ActiveVehicles()[0].PredictedArrivals)
}

func TestTripLocator_PredictsNothingWhereTheDelayIsNotKnown(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	asked := 0
	predict := func(*rider.TripInfo, time.Time, *time.Location, float64, time.Time, time.Duration) []tracking.PredictedArrival {
		asked++
		return []tracking.PredictedArrival{{StopID: "ST2"}}
	}
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.SetTripLocator(tracking.NewTripLocator(func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance).PredictingArrivals(predict))

	// Placed at ST1 before it has left: the stop is named, the delay is not.
	require.True(t, tracker.UpdateAuthorized(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 0, trackingtest.Clock(day, 11, 58, 0)), time.Now()))

	vehicles := tracker.ActiveVehicles()
	require.Len(t, vehicles, 1)
	require.Equal(t, "ST1", vehicles[0].StopID)
	require.Nil(t, vehicles[0].ScheduleDeviation)
	assert.Zero(t, asked)
	assert.Nil(t, vehicles[0].PredictedArrivals)
}

// A locator made without a predictor predicts nothing, and giving one to a
// copy leaves the locator it was copied from as it was.
func TestTripLocator_PredictingArrivalsLeavesTheLocatorItCopies(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	plain := tracking.NewTripLocator(func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance)
	asked := 0
	plain.PredictingArrivals(func(*rider.TripInfo, time.Time, *time.Location, float64, time.Time, time.Duration) []tracking.PredictedArrival {
		asked++
		return nil
	})
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.SetTripLocator(plain)

	require.True(t, tracker.UpdateAuthorized(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 8, 30)), time.Now()))

	vehicles := tracker.ActiveVehicles()
	require.Len(t, vehicles, 1)
	require.NotNil(t, vehicles[0].ScheduleDeviation)
	assert.Zero(t, asked)
	assert.Nil(t, vehicles[0].PredictedArrivals)
}
