package tracking_test

import (
	"fmt"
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

// TestTracker_ArrivalsAfterAQuietSpell: what the tracker hands out of a
// vehicle that has not reported for a while has no arrival ahead of it in the
// past. The report is at 12:08:30 by the phone's clock and puts the vehicle at
// ST2, reached at 12:08:00; three minutes later ST3 and RT2, expected at
// 12:10:00 and 12:10:01, are expected now, a second apart, each that much
// later than predicted. RT3 at 12:20:00 is still ahead.
func TestTracker_ArrivalsAfterAQuietSpell(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	at := trackingtest.Clock(day, 12, 8, 30)
	predicted := []tracking.PredictedArrival{
		{StopID: "ST2", StopSequence: 2, Time: trackingtest.Clock(day, 12, 8, 0), Delay: 30 * time.Second},
		{StopID: "ST3", StopSequence: 3, Time: trackingtest.Clock(day, 12, 10, 0), Delay: time.Minute},
		{StopID: "RT2", StopSequence: 4, Time: trackingtest.Clock(day, 12, 10, 1), Delay: 2 * time.Minute},
		{StopID: "RT3", StopSequence: 5, Time: trackingtest.Clock(day, 12, 20, 0), Delay: 3 * time.Minute},
	}
	predict := func(*rider.TripInfo, time.Time, *time.Location, float64, time.Time, time.Duration) []tracking.PredictedArrival {
		return predicted
	}
	// The server's clock is a day ahead of the phone's: only the time since
	// the report counts.
	serverNow := at.Add(24 * time.Hour)
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.SetClock(func() time.Time { return serverNow })
	tracker.SetTripLocator(tracking.NewTripLocator(func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance).PredictingArrivals(predict))
	require.True(t, tracker.UpdateAuthorized(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 500, at), serverNow))
	require.True(t, tracker.ActiveVehicles()[0].StoppedAt, "at ST2, 500 m along")

	asPredicted := []string{"ST2#2 12:08:00 30s", "ST3#3 12:10:00 1m0s", "RT2#4 12:10:01 2m0s", "RT3#5 12:20:00 3m0s"}
	assert.Equal(t, asPredicted, arrivalsOn(tracker.ActiveVehicles()[0].PredictedArrivals, ix.Timezone()), "just reported")

	serverNow = serverNow.Add(3*time.Minute + 200*time.Millisecond)
	assert.Equal(t, []string{"ST2#2 12:08:00 30s", "ST3#3 12:11:31 2m31s", "RT2#4 12:11:32 3m31s", "RT3#5 12:20:00 3m0s"},
		arrivalsOn(tracker.ActiveVehicles()[0].PredictedArrivals, ix.Timezone()), "quiet for 3:00.2, so not before 12:11:31")

	// What the tracker holds is still what was predicted.
	serverNow = serverNow.Add(-3*time.Minute - 200*time.Millisecond)
	assert.Equal(t, asPredicted, arrivalsOn(tracker.ActiveVehicles()[0].PredictedArrivals, ix.Timezone()))
}

// TestTracker_ArrivalsAfterAQuietSpellHeadingToAStop: the arrival at the stop
// a vehicle is heading to can be the report's own second, when the predictor
// holds it to the present or the time left rounds to nothing. The vehicle has
// not been seen there, so while it is quiet that arrival moves with the
// present like any other ahead of it. Only one at a stop the report put the
// vehicle at stays.
func TestTracker_ArrivalsAfterAQuietSpellHeadingToAStop(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	at := trackingtest.Clock(day, 12, 8, 30)
	predicted := []tracking.PredictedArrival{
		{StopID: "ST3", StopSequence: 3, Time: at, Delay: -90 * time.Second},
		{StopID: "RT2", StopSequence: 4, Time: trackingtest.Clock(day, 12, 13, 31), Delay: -89 * time.Second},
	}
	predict := func(*rider.TripInfo, time.Time, *time.Location, float64, time.Time, time.Duration) []tracking.PredictedArrival {
		return predicted
	}
	serverNow := at
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.SetClock(func() time.Time { return serverNow })
	tracker.SetTripLocator(tracking.NewTripLocator(func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance).PredictingArrivals(predict))
	// Half way from ST2 (500 m) to ST3 (1001 m).
	require.True(t, tracker.UpdateAuthorized(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, at), serverNow))
	require.False(t, tracker.ActiveVehicles()[0].StoppedAt)

	serverNow = serverNow.Add(3 * time.Minute)

	assert.Equal(t, []string{"ST3#3 12:11:30 1m30s", "RT2#4 12:13:31 -1m29s"},
		arrivalsOn(tracker.ActiveVehicles()[0].PredictedArrivals, ix.Timezone()))
}

// arrivalsOn is each arrival as "stop#sequence clock delay", the clock on tz.
func arrivalsOn(arrivals []tracking.PredictedArrival, tz *time.Location) []string {
	out := make([]string, 0, len(arrivals))
	for _, a := range arrivals {
		out = append(out, fmt.Sprintf("%s#%d %s %v", a.StopID, a.StopSequence, a.Time.In(tz).Format(time.TimeOnly), a.Delay))
	}
	return out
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
