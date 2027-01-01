package tracking_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
)

func TestScheduleDeviation(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6, t4 := ridertest.MustTrip(t, ix, "T6"), ridertest.MustTrip(t, ix, "T4")
	require.True(t, t4.ShapeFromStops, "T4 has no shape_id, so its shape is drawn through its stops")
	t7 := ridertest.MustTrip(t, ridertest.DwellFixtureIndex(t), "T7")
	untimed := ridertest.UntimedFixtureIndex(t)
	tb, te, tz := ridertest.MustTrip(t, untimed, "TB"), ridertest.MustTrip(t, untimed, "TE"), ridertest.MustTrip(t, untimed, "TZ")
	day := trackingtest.DeviationDayStart(t, ix)

	// T6 leaves ST2, 500 m along, at 12:05 and reaches ST3, 1001 m along, at
	// 12:10: halfway between them, 750.5 m, the timetable has it at 12:07:30.
	const between = 750.5
	tests := []struct {
		name  string
		trip  *rider.TripInfo
		along float64
		at    time.Time
		want  *time.Duration // nil: not known
	}{
		{"between stops, late", t6, between, trackingtest.Clock(day, 12, 13, 30), trackingtest.Dur(6 * time.Minute)},
		{"between stops, early", t6, between, trackingtest.Clock(day, 12, 5, 30), trackingtest.Dur(-2 * time.Minute)},
		{"between stops, on the timetable", t6, between, trackingtest.Clock(day, 12, 7, 30), trackingtest.Dur(time.Duration(0))},
		// A stop is a window from its arrival to its departure, from either
		// side of it within tracking.StoppedAtDistance.
		{"held at a stop until its departure", t7, 510, trackingtest.Clock(day, 12, 6, 0), trackingtest.Dur(time.Duration(0))},
		{"at a stop after its departure", t7, 490, trackingtest.Clock(day, 12, 8, 0), trackingtest.Dur(time.Minute)},
		{"at a stop before its arrival", t7, 510, trackingtest.Clock(day, 12, 4, 0), trackingtest.Dur(-time.Minute)},
		{"just left the first stop", t6, tracking.StoppedAtDistance + 1, trackingtest.Clock(day, 12, 0, 0), trackingtest.Dur(-time.Duration(float64(5*time.Minute) * (tracking.StoppedAtDistance + 1) / 500))},
		{"at the last stop, past its end", t6, t6.Shape.Length + tracking.StoppedAtDistance - 1, trackingtest.Clock(day, 12, 21, 0), trackingtest.Dur(time.Minute)},
		// Nothing is known before the vehicle leaves its first stop: a driver
		// waiting to leave is not early.
		{"not yet left the first stop", t6, tracking.StoppedAtDistance, trackingtest.Clock(day, 11, 50, 0), nil},
		{"past the last stop", t6, t6.Shape.Length + tracking.StoppedAtDistance + 1, trackingtest.Clock(day, 12, 21, 0), nil},
		{"a shape drawn through the stops", t4, 300, trackingtest.Clock(day, 10, 5, 0), nil},
		// Further off than MaxScheduleDeviation, either way, the vehicle is
		// on some other run.
		{"90 minutes late", t6, between, trackingtest.Clock(day, 13, 37, 30), trackingtest.Dur(90 * time.Minute)},
		{"over 90 minutes late", t6, between, trackingtest.Clock(day, 13, 37, 31), nil},
		{"90 minutes early", t6, between, trackingtest.Clock(day, 10, 37, 30), trackingtest.Dur(-90 * time.Minute)},
		{"over 90 minutes early", t6, between, trackingtest.Clock(day, 10, 37, 29), nil},
		{"at a stop, over 90 minutes late", t7, 510, trackingtest.Clock(day, 13, 37, 1), nil},
		{"at a stop, over 90 minutes early", t7, 510, trackingtest.Clock(day, 10, 34, 59), nil},
		// TB's ST2 is untimed: the parser puts it at 12:04:59.7, 500 m of the
		// 1001 from ST1 (12:00) to ST3 (12:10).
		{"heading to an untimed stop", tb, 250, trackingtest.Clock(day, 12, 4, 0), trackingtest.Dur(90*time.Second + 150*time.Millisecond)},
		{"at an untimed stop", tb, 500, trackingtest.Clock(day, 12, 6, 0), trackingtest.Dur(60*time.Second + 300*time.Millisecond)},
		// TE has no timed stop after ST1, so the parser leaves ST2 and ST3 at
		// 0. Measured against that, the vehicle would be 58 minutes late here
		// and 12 hours late between them.
		{"heading to a stop no time was found for", te, 40, trackingtest.Clock(day, 12, 0, 30), nil},
		{"between stops no time was found for", te, between, trackingtest.Clock(day, 12, 13, 30), nil},
		{"heading to a stop due the minute the trip leaves", tz, 100, trackingtest.Clock(day, 12, 0, 30), trackingtest.Dur(30 * time.Second)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tracking.ScheduleDeviation(tc.trip, day, tc.along, tc.at)
			if tc.want == nil {
				assert.False(t, ok, "got %v", got)
				return
			}
			require.True(t, ok)
			assert.InDelta(t, tc.want.Seconds(), got.Seconds(), 0.01)
		})
	}
}

// heldDeviation is what tracker holds for vehicleID as its schedule
// deviation, nil when none.
func heldDeviation(t *testing.T, tracker *tracking.Tracker, vehicleID string) *time.Duration {
	t.Helper()
	return heldVehicle(t, tracker, vehicleID).ScheduleDeviation
}

// heldVehicle is what tracker holds for vehicleID, as ActiveVehicles hands it
// out.
func heldVehicle(t *testing.T, tracker *tracking.Tracker, vehicleID string) *tracking.VehicleState {
	t.Helper()
	for _, v := range tracker.ActiveVehicles() {
		if v.VehicleID == vehicleID {
			return v
		}
	}
	require.FailNow(t, "vehicle not in the tracker", vehicleID)
	return nil
}

// TestTracker_ScheduleDeviationMovesWithEachReport: each accepted report sets
// the vehicle's deviation, and when its run is due at the stop it names, from
// where it put the vehicle, before anything asks for them, so neither the live
// answer nor the trip updates feed has to read the trail; and a report that
// says nothing clears both rather than leaving the last ones standing.
func TestTracker_ScheduleDeviationMovesWithEachReport(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	tracker := trackingtest.NewPlacingTracker(t, ix)
	report := func(loc *model.LocationReport) *tracking.VehicleState {
		t.Helper()
		require.True(t, tracker.UpdateAuthorized(loc, time.Now()))
		return heldVehicle(t, tracker, loc.VehicleID)
	}

	got := report(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 13, 30)))
	require.NotNil(t, got.ScheduleDeviation)
	assert.InDelta(t, (6 * time.Minute).Seconds(), got.ScheduleDeviation.Seconds(), 0.5)
	require.NotNil(t, got.ScheduledArrival)
	assert.Equal(t, trackingtest.Clock(day, 12, 10, 0), *got.ScheduledArrival, "T6 is due at ST3 at 12:10")
	// ActiveVehicles hands out a copy: changing it changes nothing held.
	*got.ScheduleDeviation, *got.ScheduledArrival = 0, time.Time{}
	held := heldVehicle(t, tracker, "bus-1")
	assert.InDelta(t, (6 * time.Minute).Seconds(), held.ScheduleDeviation.Seconds(), 0.5)
	assert.Equal(t, trackingtest.Clock(day, 12, 10, 0), *held.ScheduledArrival)

	// Three quarters of the way from ST2 (12:05) to ST3 (12:10) is 12:08:45.
	got = report(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 875.75, trackingtest.Clock(day, 12, 14, 15)))
	require.NotNil(t, got.ScheduleDeviation)
	assert.InDelta(t, (5*time.Minute + 30*time.Second).Seconds(), got.ScheduleDeviation.Seconds(), 0.5)

	offRoute := trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 1300, trackingtest.Clock(day, 12, 17, 0))
	pos := rider.OffsetMetres(t6.Shape.PointAt(1300), 0, 500)
	offRoute.Latitude, offRoute.Longitude = pos.Lat, pos.Lon
	got = report(offRoute)
	assert.Nil(t, got.ScheduleDeviation, "a vehicle off its route is not early or late on it")
	assert.Nil(t, got.ScheduledArrival)
}

func TestTracker_ScheduleDeviationRun(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	at := trackingtest.Clock(day, 12, 13, 30)

	tests := []struct {
		name string
		loc  func() *model.LocationReport
		want *time.Duration
	}{
		{"the report's start_date", func() *model.LocationReport {
			return trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, at)
		}, trackingtest.Dur(6 * time.Minute)},
		{"no start_date: the run the trip's start is matched to", func() *model.LocationReport {
			loc := trackingtest.DeviationReport(t6, "bus-1", "", 750.5, at)
			loc.TripStartedAt = trackingtest.Clock(day, 12, 1, 0)
			return loc
		}, trackingtest.Dur(6 * time.Minute)},
		{"no start_date and no known start", func() *model.LocationReport {
			return trackingtest.DeviationReport(t6, "bus-1", "", 750.5, at)
		}, nil},
		{"a start_date the trip does not run on", func() *model.LocationReport {
			return trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationSaturday, 750.5, at)
		}, nil},
		{"past the last stop", func() *model.LocationReport {
			// 50 m on beyond T6's end, the way its last stretch heads: the
			// locator puts it past the end, not clamped onto the last stop.
			loc := trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, t6.Shape.Length, at)
			pos := rider.OffsetMetres(t6.Shape.PointAt(t6.Shape.Length), -50, 0)
			loc.Latitude, loc.Longitude = pos.Lat, pos.Lon
			return loc
		}, nil},
		{"no trip", func() *model.LocationReport {
			loc := trackingtest.DeviationReport(t6, "bus-1", "", 750.5, at)
			loc.TripID = ""
			return loc
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := trackingtest.NewPlacingTracker(t, ix)
			require.True(t, tracker.UpdateAuthorized(tc.loc(), time.Now()))
			got := heldDeviation(t, tracker, "bus-1")
			if tc.want == nil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.InDelta(t, tc.want.Seconds(), got.Seconds(), 0.5)
		})
	}

	t.Run("restored at startup", func(t *testing.T) {
		tracker := trackingtest.NewPlacingTracker(t, ix)
		tracker.Update(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, at))
		assert.Nil(t, heldDeviation(t, tracker, "bus-1"), "a vehicle restored at startup is placed by its next report")
	})
}

func TestTrackerTimesExactFrequencyRunsFromTheirDeparture(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(_ string, body []byte) []byte { return body },
		ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT1,14:00:00,15:00:00,600,1\nT1,16:00:00,17:00:00,600,0\n"})
	trip := ridertest.MustTrip(t, ix, "T1")
	day := trackingtest.DeviationDayStart(t, ix)
	tracker := trackingtest.NewPlacingTracker(t, ix)
	update := func(bus string, hour int) *tracking.VehicleState {
		at := trackingtest.Clock(day, hour, 18, 0)
		report := trackingtest.DeviationReport(trip, bus, trackingtest.DeviationServiceDate, trip.StopTimes[1].AlongShape, at)
		report.TripStartedAt = trackingtest.Clock(day, hour, 11, 0)
		require.True(t, tracker.UpdateAuthorized(report, time.Now()))
		return heldVehicle(t, tracker, bus)
	}
	exact := update("exact", 14)
	require.NotNil(t, exact.ScheduleDeviation)
	assert.Equal(t, 3*time.Minute, *exact.ScheduleDeviation)
	require.NotNil(t, exact.ScheduledArrival)
	assert.Equal(t, trackingtest.Clock(day, 14, 15, 0), *exact.ScheduledArrival)
	assert.Equal(t, trackingtest.DeviationServiceDate, exact.ScheduledDate)
	assert.Nil(t, update("headway", 16).ScheduleDeviation)
}
