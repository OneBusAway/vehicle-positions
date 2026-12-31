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

func TestTracker_LoopDoesNotJumpPasses(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t3 := ridertest.MustTrip(t, ix, "T3")
	tracker := trackingtest.NewPlacingTracker(t, ix)

	var sequences []int
	for _, along := range []float64{0, 300, 700, 1100, 1500, 1800, 1950} {
		sequences = append(sequences, trackingtest.ReportOn(t, tracker, "T3", "20260902", t3.Shape.PointAt(along)).StopSequence)
	}
	end := trackingtest.ReportOn(t, tracker, "T3", "20260902", ridertest.LoopClosingCorner(t3))
	sequences = append(sequences, end.StopSequence)

	assert.Equal(t, []int{1, 2, 2, 3, 3, 4, 4, 4}, sequences,
		"the fix at the terminal is nearer the opening pass, and must not send the vehicle back to stop 1")
	assert.Equal(t, "LP1", end.StopID)
	assert.True(t, end.StoppedAt)
}

func TestTracker_OffRouteReportKeepsTheHint(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t3 := ridertest.MustTrip(t, ix, "T3")
	tracker := trackingtest.NewPlacingTracker(t, ix)

	require.Equal(t, 4, trackingtest.ReportOn(t, tracker, "T3", "20260902", t3.Shape.PointAt(t3.Shape.Length-30)).StopSequence)
	// The middle of the loop, about 250 m from every side of it.
	detour := trackingtest.ReportOn(t, tracker, "T3", "20260902", rider.OffsetMetres(t3.Shape.Points[0], 250, 248))
	assert.Empty(t, detour.StopID, "an off-route report names no stop")
	assert.Zero(t, detour.StopSequence)
	assert.False(t, detour.StoppedAt)

	back := trackingtest.ReportOn(t, tracker, "T3", "20260902", ridertest.LoopClosingCorner(t3))
	assert.Equal(t, 4, back.StopSequence, "the place before the detour is still the hint")
}

func TestTracker_TripChangeResetsTheHint(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t3 := ridertest.MustTrip(t, ix, "T3")

	cases := []struct {
		name, tripID, startDate string
	}{
		{"the next trip of the block", "T5", "20260902"},
		{"the same trip on the next service date", "T3", "20260903"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tracker := trackingtest.NewPlacingTracker(t, ix)
			trackingtest.ReportOn(t, tracker, "T3", "20260902", t3.Shape.PointAt(t3.Shape.Length-30))
			finished := trackingtest.ReportOn(t, tracker, "T3", "20260902", ridertest.LoopClosingCorner(t3))
			require.Equal(t, 4, finished.StopSequence, "the run ends at its last stop")

			// The next run starts where the last one ended, from a fix nearer
			// the closing pass than the opening one.
			started := trackingtest.ReportOn(t, tracker, tc.tripID, tc.startDate, ridertest.LoopOpeningCorner(t3))
			assert.Equal(t, "LP1", started.StopID)
			assert.Equal(t, 1, started.StopSequence, "a new trip starts at its first stop, not the old trip's last")
			assert.True(t, started.StoppedAt)
		})
	}
}

func TestTracker_SeedLeavesStopFieldsUnsetUntilNextReport(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	tracker := trackingtest.NewPlacingTracker(t, ix)

	pos := t1.Shape.PointAt(250)
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", TripID: "T1", Latitude: pos.Lat, Longitude: pos.Lon, Timestamp: time.Now().Unix()})
	seeded := tracker.ActiveVehicles()
	require.Len(t, seeded, 1)
	assert.Empty(t, seeded[0].StopID, "the startup seed places no vehicle")

	next := trackingtest.ReportOn(t, tracker, "T1", "", t1.Shape.PointAt(260))
	assert.Equal(t, "ST2", next.StopID, "the vehicle's next report places it")
	assert.Equal(t, 2, next.StopSequence)
}

// On T6 the return leg runs 15 m east of the outbound one, and 1450 m along
// is beside 567 m along the outbound pass. A vehicle placed from the start of
// the shape there lands on the outbound pass, heading for ST3, and the hint
// keeps it there.
func TestTracker_SeededVehicleOnReturnLegStaysOnIt(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	tracker := trackingtest.NewPlacingTracker(t, ix)

	pos := t6.Shape.PointAt(1400)
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", TripID: "T6", StartDate: "20260902",
		Latitude: pos.Lat, Longitude: pos.Lon, Timestamp: time.Now().Unix()})

	next := trackingtest.ReportOn(t, tracker, "T6", "20260902", t6.Shape.PointAt(1450))
	assert.Equal(t, "RT2", next.StopID, "a seeded vehicle has no place yet, not a place at the start of the shape")
	assert.Equal(t, 4, next.StopSequence)

	later := trackingtest.ReportOn(t, tracker, "T6", "20260902", t6.Shape.PointAt(1600))
	assert.Equal(t, "RT1", later.StopID)
	assert.Equal(t, 5, later.StopSequence)
}

func TestTracker_TripHandover_SeededReturnLegWithPositiveIDStaysOnReturnLeg(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	tracker := trackingtest.NewPlacingTracker(t, ix)

	now := time.Now()
	pos := t6.Shape.PointAt(1400)
	tracker.Update(&model.LocationReport{
		VehicleID: "bus-1",
		TripID:    "T6",
		StartDate: "20260902",
		Latitude:  pos.Lat,
		Longitude: pos.Lon,
		Timestamp: now.Unix(),
	})

	nextPos := t6.Shape.PointAt(1450)
	require.True(t, tracker.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T6",
		StartDate:    "20260902",
		Latitude:     nextPos.Lat,
		Longitude:    nextPos.Lon,
		Timestamp:    now.Add(5 * time.Second).Unix(),
		ServerTripID: 101,
	}, now))

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, "RT2", active[0].StopID)
	assert.Equal(t, 4, active[0].StopSequence)
}

func TestTracker_StaleVehicleOnReturnLegStaysOnIt(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")

	cases := []struct {
		name    string
		cleanup bool
	}{
		{"its stale place still held", false},
		{"its stale place cleaned up", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tracker := trackingtest.NewPlacingTracker(t, ix)
			outbound := trackingtest.ReportOn(t, tracker, "T6", "20260902", t6.Shape.PointAt(300))
			require.Equal(t, "ST2", outbound.StopID)

			tracker.SetClock(func() time.Time { return time.Now().Add(10 * time.Minute) })
			if tc.cleanup {
				tracker.Cleanup()
			}

			back := trackingtest.ReportOn(t, tracker, "T6", "20260902", t6.Shape.PointAt(1450))
			assert.Equal(t, "RT2", back.StopID, "a place from before the vehicle went stale is not its hint")
			assert.Equal(t, 4, back.StopSequence)
		})
	}
}

func TestTracker_NoLocatorLeavesStopFieldsUnset(t *testing.T) {
	t1 := ridertest.MustTrip(t, ridertest.LoadFixtureIndex(t), "T1")
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)

	v := trackingtest.ReportOn(t, tracker, "T1", "", t1.Shape.PointAt(250))
	assert.Empty(t, v.StopID)
}
