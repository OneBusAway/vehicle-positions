package tracking

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTracker_TripHandover_DelayedRemoveDoesNotDropNewTrip(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	tr.SetClock(func() time.Time { return now })

	// Trip A (server trip 101) reports.
	tr.MarkTripStarted("bus-1", 101)
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.6,
		Longitude:    -122.3,
		Timestamp:    now.Unix(),
		ServerTripID: 101,
	}, now))

	// Trip B (server trip 102) starts and reports before A's RemoveTrip runs.
	now = now.Add(5 * time.Second)
	tr.MarkTripStarted("bus-1", 102)
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.61,
		Longitude:    -122.31,
		Timestamp:    now.Unix(),
		ServerTripID: 102,
	}, now))

	// Delayed cleanup for A resumes.
	now = now.Add(1 * time.Second)
	tr.RemoveTrip("bus-1", 101)

	active := tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, int64(102), active[0].ServerTripID)
	assert.InDelta(t, 47.61, active[0].Latitude, 1e-6)

	// Subsequent report authorized for B must still be accepted.
	now = now.Add(5 * time.Second)
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.62,
		Longitude:    -122.32,
		Timestamp:    now.Unix(),
		ServerTripID: 102,
	}, now))
	active = tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.InDelta(t, 47.62, active[0].Latitude, 1e-6)
}

func TestTracker_TripHandover_FastPhoneClockDoesNotBlockNewTrip(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	tr.SetClock(func() time.Time { return now })

	// Trip A has a fast phone clock (+2 minutes ahead, within accepted skew).
	tr.MarkTripStarted("bus-1", 201)
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.6,
		Longitude:    -122.3,
		Timestamp:    now.Add(2 * time.Minute).Unix(),
		ServerTripID: 201,
	}, now))

	// Trip B starts on the same vehicle with an accurate (earlier) phone clock.
	now = now.Add(10 * time.Second)
	tr.MarkTripStarted("bus-1", 202)
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.65,
		Longitude:    -122.35,
		Timestamp:    now.Unix(),
		ServerTripID: 202,
	}, now))

	active := tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, int64(202), active[0].ServerTripID)
	assert.Equal(t, now.Unix(), active[0].Timestamp)
	assert.InDelta(t, 47.65, active[0].Latitude, 1e-6)
}

func TestTracker_TripHandover_OldReportDoesNotReplaceNewTrip(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	tr.SetClock(func() time.Time { return now })

	authAtA := now
	// Trip B starts and reports first.
	now = now.Add(5 * time.Second)
	tr.MarkTripStarted("bus-1", 302)
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.7,
		Longitude:    -122.4,
		Timestamp:    now.Unix(),
		ServerTripID: 302,
	}, now))

	// Delayed report from Trip A (even with a newer phone timestamp) finishes after handover.
	tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.6,
		Longitude:    -122.3,
		Timestamp:    now.Add(1 * time.Minute).Unix(),
		ServerTripID: 301,
	}, authAtA)

	active := tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, int64(302), active[0].ServerTripID)
	assert.InDelta(t, 47.7, active[0].Latitude, 1e-6)
}

func TestTracker_TripHandover_SameGTFSTripIDAndHintIsolation(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	tr.SetClock(func() time.Time { return now })

	// Trip B starts and sets a trip-start hint.
	tr.MarkTripStarted("bus-1", 402)
	// Delayed RemoveTrip for Trip A must not clear Trip B's hint.
	tr.RemoveTrip("bus-1", 401)

	tr.mu.RLock()
	h := tr.hint(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		StartDate:    "20260601",
		ServerTripID: 402,
	})
	tr.mu.RUnlock()
	require.NotNil(t, h)
	assert.Zero(t, *h)
}

func TestTracker_TripHandover_StartupSeededStateRemovedAndNextTripUnfenced(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	tr.SetClock(func() time.Time { return now })

	// Seeded at startup with ServerTripID == 0.
	tr.Update(&model.LocationReport{
		VehicleID: "bus-1",
		TripID:    "T1",
		RouteID:   "R1",
		Latitude:  47.6,
		Longitude: -122.3,
		Timestamp: now.Unix(),
	})
	require.Len(t, tr.ActiveVehicles(), 1)

	// Ending trip 101 drops the unknown-identity seeded state without fencing trip 102.
	now = now.Add(5 * time.Second)
	tr.RemoveTrip("bus-1", 101)
	assert.Empty(t, tr.ActiveVehicles())

	now = now.Add(1 * time.Second)
	tr.MarkTripStarted("bus-1", 102)
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.61,
		Longitude:    -122.31,
		Timestamp:    now.Unix(),
		ServerTripID: 102,
	}, now))
	active := tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, int64(102), active[0].ServerTripID)
}

func TestTracker_TripHandover_StartupSeededStatePreservesSameTripOrdering(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	tr.SetClock(func() time.Time { return now })

	// Seeded at startup with ServerTripID == 0 at T+30s.
	tr.Update(&model.LocationReport{
		VehicleID: "bus-1",
		TripID:    "T1",
		RouteID:   "R1",
		Latitude:  47.65,
		Longitude: -122.35,
		Timestamp: now.Add(30 * time.Second).Unix(),
	})

	// Older retry for the same ongoing trip (now learning ServerTripID 101) must be dropped.
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.6,
		Longitude:    -122.3,
		Timestamp:    now.Unix(),
		ServerTripID: 101,
	}, now))
	active := tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.InDelta(t, 47.65, active[0].Latitude, 1e-6)

	// Newer live report for trip 101 is accepted, and an even older positive-ID retry is dropped.
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.68,
		Longitude:    -122.38,
		Timestamp:    now.Add(60 * time.Second).Unix(),
		ServerTripID: 101,
	}, now))
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.66,
		Longitude:    -122.36,
		Timestamp:    now.Add(45 * time.Second).Unix(),
		ServerTripID: 101,
	}, now))
	active = tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.InDelta(t, 47.68, active[0].Latitude, 1e-6)
	assert.Equal(t, int64(101), active[0].ServerTripID)
}

func TestTracker_TripHandover_StartMarkerIsolationAndDelayedStartCallbacks(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	tr.SetClock(func() time.Time { return now })

	// 1. B's start marker exists; old report from A finishes before A's delayed cleanup.
	tr.MarkTripStarted("bus-1", 502)
	authAtA := now
	tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.6,
		Longitude:    -122.3,
		Timestamp:    now.Unix(),
		ServerTripID: 501,
	}, authAtA)

	// B's start marker must still be intact.
	tr.mu.RLock()
	ts, ok := tr.tripStarted["bus-1"]
	tr.mu.RUnlock()
	require.True(t, ok)
	assert.Equal(t, int64(502), ts.serverTripID)

	// 2. Delayed MarkTripStarted from A must not overwrite B's pending marker.
	tr.MarkTripStarted("bus-1", 501)
	tr.mu.RLock()
	ts, ok = tr.tripStarted["bus-1"]
	tr.mu.RUnlock()
	require.True(t, ok)
	assert.Equal(t, int64(502), ts.serverTripID)

	// 3. Once B reports, a delayed MarkTripStarted for B must not re-arm the start marker.
	now = now.Add(5 * time.Second)
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.62,
		Longitude:    -122.32,
		Timestamp:    now.Unix(),
		ServerTripID: 502,
	}, now))
	tr.MarkTripStarted("bus-1", 502)
	tr.mu.RLock()
	_, rearmed := tr.tripStarted["bus-1"]
	tr.mu.RUnlock()
	assert.False(t, rearmed)
}

func TestTracker_TripHandover_ReportAuthorizedBeforeDelayedCleanupStillAccepted(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	tr.SetClock(func() time.Time { return now })

	// B starts and authorizes a report before A's delayed RemoveTrip runs.
	tr.MarkTripStarted("bus-1", 602)
	authAtB := now
	now = now.Add(2 * time.Second)
	tr.RemoveTrip("bus-1", 601)

	// B's report was authorized before A's cleanup finished and must still be accepted.
	require.True(t, tr.UpdateAuthorized(&model.LocationReport{
		VehicleID:    "bus-1",
		TripID:       "T1",
		RouteID:      "R1",
		Latitude:     47.63,
		Longitude:    -122.33,
		Timestamp:    authAtB.Unix(),
		ServerTripID: 602,
	}, authAtB))
	active := tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, int64(602), active[0].ServerTripID)
}
