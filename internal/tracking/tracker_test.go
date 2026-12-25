package tracking

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

func TestTracker_Update(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	loc := &model.LocationReport{
		VehicleID:    "bus-1",
		VehicleLabel: "Bus 1",
		TripID:       "route-5",
		Latitude:     -1.29,
		Longitude:    36.82,
		Bearing:      float64ptr(180),
		Speed:        float64ptr(8.5),
		Accuracy:     float64ptr(12.0),
		Timestamp:    1000000,
	}
	tracker.Update(loc)

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, "bus-1", active[0].VehicleID)
	assert.Equal(t, "Bus 1", active[0].VehicleLabel)
	assert.Equal(t, "route-5", active[0].TripID)
	assert.Equal(t, -1.29, active[0].Latitude)
	assert.Equal(t, 36.82, active[0].Longitude)
	require.NotNil(t, active[0].Bearing)
	assert.Equal(t, 180.0, *active[0].Bearing)
	require.NotNil(t, active[0].Speed)
	assert.Equal(t, 8.5, *active[0].Speed)
	require.NotNil(t, active[0].Accuracy)
	assert.Equal(t, 12.0, *active[0].Accuracy)
	assert.Equal(t, int64(1000000), active[0].Timestamp)
}

func TestTracker_UpdateOverwrites(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1.0, Longitude: 2.0, Timestamp: 1})
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 3.0, Longitude: 4.0, Timestamp: 2})

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, 3.0, active[0].Latitude)
	assert.Equal(t, 4.0, active[0].Longitude)
}

func TestTracker_MultipleVehicles(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: 1})
	tracker.Update(&model.LocationReport{VehicleID: "bus-2", Latitude: 3, Longitude: 4, Timestamp: 2})

	active := tracker.ActiveVehicles()
	assert.Len(t, active, 2)
}

func TestTracker_Staleness(t *testing.T) {
	tracker := NewTracker(1 * time.Millisecond)
	defer tracker.Stop()

	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: 1})
	time.Sleep(5 * time.Millisecond)

	active := tracker.ActiveVehicles()
	assert.Len(t, active, 0, "stale vehicle should not appear in active list")
}

func TestTracker_Concurrent(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	var wg sync.WaitGroup

	for i := 0; i < 100; i++ {
		wg.Add(2)
		go func(id int) {
			defer wg.Done()
			tracker.Update(&model.LocationReport{
				VehicleID: "bus-1",
				Latitude:  float64(id),
				Longitude: float64(id),
				Timestamp: int64(id),
			})
		}(i)
		go func() {
			defer wg.Done()
			tracker.ActiveVehicles()
		}()
	}

	wg.Wait()
	active := tracker.ActiveVehicles()
	assert.Len(t, active, 1)
}

func TestTracker_ConcurrentWithCleanup(t *testing.T) {
	tracker := NewTracker(5 * time.Millisecond)
	defer tracker.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			tracker.Update(&model.LocationReport{
				VehicleID: fmt.Sprintf("bus-%d", id),
				Timestamp: 1,
			})
			tracker.ActiveVehicles()
		}(i)
	}
	wg.Wait()
}

func TestNewTracker_PanicsOnInvalidMaxAge(t *testing.T) {
	assert.PanicsWithValue(t, "maxAge must be positive", func() {
		NewTracker(0)
	}, "NewTracker(0) should panic")

	assert.PanicsWithValue(t, "maxAge must be positive", func() {
		NewTracker(-1 * time.Second)
	}, "NewTracker with negative duration should panic")
}

func TestTracker_Cleanup(t *testing.T) {
	maxAge := 10 * time.Millisecond
	tracker := NewTracker(maxAge)
	defer tracker.Stop()

	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Timestamp: 1})

	assert.Eventually(t, func() bool {
		tracker.mu.RLock()
		defer tracker.mu.RUnlock()
		return len(tracker.vehicles) == 0
	}, 100*time.Millisecond, 5*time.Millisecond, "stale vehicle should be deleted from internal map")
}

func TestTracker_StopIsIdempotent(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	tracker.Stop()
	assert.NotPanics(t, func() { tracker.Stop() })
}

func TestTracker_Status_Empty(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	s := tracker.Status()

	assert.Equal(t, 0, s.ActiveVehicles)
	assert.Equal(t, 0, s.TotalVehiclesTracked)
	assert.Nil(t, s.LastUpdate)
}

func TestTracker_Status_WithActiveVehicles(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: 100})
	tracker.Update(&model.LocationReport{VehicleID: "bus-2", Latitude: 3, Longitude: 4, Timestamp: 200})

	s := tracker.Status()

	assert.Equal(t, 2, s.ActiveVehicles)
	assert.Equal(t, 2, s.TotalVehiclesTracked)
	require.NotNil(t, s.LastUpdate)
	assert.False(t, s.LastUpdate.IsZero())
}

func TestTracker_Status_WithStaleVehicles(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	tracker.Update(&model.LocationReport{VehicleID: "old-bus", Latitude: 1, Longitude: 2, Timestamp: 100})
	tracker.mu.Lock()
	tracker.vehicles["old-bus"].UpdatedAt = time.Now().Add(-10 * time.Minute)
	tracker.mu.Unlock()

	tracker.Update(&model.LocationReport{VehicleID: "new-bus", Latitude: 3, Longitude: 4, Timestamp: 200})

	s := tracker.Status()

	assert.Equal(t, 1, s.ActiveVehicles)
	assert.Equal(t, 2, s.TotalVehiclesTracked)
	require.NotNil(t, s.LastUpdate)
}

func TestTracker_TotalSeen_SurvivesCleanup(t *testing.T) {
	tracker := NewTracker(10 * time.Millisecond)
	defer tracker.Stop()

	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: 1})
	tracker.Update(&model.LocationReport{VehicleID: "bus-2", Latitude: 3, Longitude: 4, Timestamp: 2})

	// Wait for cleanup to remove stale entries
	assert.Eventually(t, func() bool {
		tracker.mu.RLock()
		defer tracker.mu.RUnlock()
		return len(tracker.vehicles) == 0
	}, 100*time.Millisecond, 5*time.Millisecond, "cleanup should remove all stale vehicles")

	s := tracker.Status()
	assert.Equal(t, 0, s.ActiveVehicles)
	assert.Equal(t, 2, s.TotalVehiclesTracked, "totalSeen must survive cleanup")
}

func TestTracker_TotalSeen_DuplicateVehicleNotCounted(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: 1})
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 3, Longitude: 4, Timestamp: 2})
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 5, Longitude: 6, Timestamp: 3})

	s := tracker.Status()
	assert.Equal(t, 1, s.TotalVehiclesTracked, "repeated updates for same vehicle should count once")
}

func TestTracker_CleanupPreservesFreshVehicles(t *testing.T) {
	maxAge := 50 * time.Millisecond
	tracker := NewTracker(maxAge)
	defer tracker.Stop()

	tracker.Update(&model.LocationReport{VehicleID: "old-bus", Timestamp: 1})
	time.Sleep(60 * time.Millisecond)
	tracker.Update(&model.LocationReport{VehicleID: "new-bus", Timestamp: 2})

	assert.Eventually(t, func() bool {
		tracker.mu.RLock()
		defer tracker.mu.RUnlock()
		_, hasOld := tracker.vehicles["old-bus"]
		_, hasNew := tracker.vehicles["new-bus"]
		return !hasOld && hasNew
	}, 200*time.Millisecond, 5*time.Millisecond,
		"cleanup should remove old-bus but keep new-bus")
}

func TestTracker_Update_PreservesNilOptionalFields(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	loc := &model.LocationReport{
		VehicleID: "bus-1",
		Latitude:  1,
		Longitude: 2,
		Timestamp: 100,
	}

	tracker.Update(loc)

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Nil(t, active[0].Bearing)
	assert.Nil(t, active[0].Speed)
	assert.Nil(t, active[0].Accuracy)
}

func TestTracker_Update_PreservesExplicitZeroOptionalFields(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	zero := 0.0
	loc := &model.LocationReport{
		VehicleID: "bus-1",
		Latitude:  1,
		Longitude: 2,
		Bearing:   &zero,
		Speed:     &zero,
		Accuracy:  &zero,
		Timestamp: 100,
	}

	tracker.Update(loc)

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)

	require.NotNil(t, active[0].Bearing)
	assert.Equal(t, 0.0, *active[0].Bearing)

	require.NotNil(t, active[0].Speed)
	assert.Equal(t, 0.0, *active[0].Speed)

	require.NotNil(t, active[0].Accuracy)
	assert.Equal(t, 0.0, *active[0].Accuracy)
}

// This test ensures that the ActiveVehicles method returns deep copies of the vehicle states
func TestTracker_ActiveVehicles_ReturnsDeepCopies(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	bearing := 10.0
	speed := 20.0
	accuracy := 30.0

	tracker.Update(&model.LocationReport{
		VehicleID: "bus-1",
		Latitude:  1,
		Longitude: 2,
		Bearing:   &bearing,
		Speed:     &speed,
		Accuracy:  &accuracy,
		Timestamp: 100,
	})

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)

	*active[0].Bearing = 100
	*active[0].Speed = 200
	*active[0].Accuracy = 300

	fresh := tracker.ActiveVehicles()
	require.Len(t, fresh, 1)

	require.NotNil(t, fresh[0].Bearing)
	assert.Equal(t, 10.0, *fresh[0].Bearing)

	require.NotNil(t, fresh[0].Speed)
	assert.Equal(t, 20.0, *fresh[0].Speed)

	require.NotNil(t, fresh[0].Accuracy)
	assert.Equal(t, 30.0, *fresh[0].Accuracy)
}

// TestTracker_ActiveVehicles_CopiesThePlaceAlongTheShape: the bunched alert
// reads each vehicle's place from these copies, and a copy changed must not
// move the vehicle's next projection hint.
func TestTracker_ActiveVehicles_CopiesThePlaceAlongTheShape(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.SetTripLocator(NewTripLocator(func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance))
	pos := ridertest.AlongT1(300, 0)
	require.True(t, tracker.UpdateAuthorized(&model.LocationReport{VehicleID: "bus-1", TripID: "T1", Latitude: pos.Lat, Longitude: pos.Lon, Timestamp: time.Now().Unix()}, time.Time{}))

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)
	require.NotNil(t, active[0].AlongShape)
	placed := *active[0].AlongShape
	require.InDelta(t, 300, placed, 2)
	*active[0].AlongShape = 900

	fresh := tracker.ActiveVehicles()
	require.Len(t, fresh, 1)
	require.NotNil(t, fresh[0].AlongShape)
	assert.Equal(t, placed, *fresh[0].AlongShape)
}

func TestTracker_UpdateStoresTripFields(t *testing.T) {
	tr := NewTracker(time.Minute)
	defer tr.Stop()
	tr.Update(&model.LocationReport{VehicleID: "bus-1", TripID: "trip-0830", RouteID: "5", StartDate: "20260906", Latitude: 1, Longitude: 1, Timestamp: time.Now().Unix()})
	v := tr.ActiveVehicles()
	require.Len(t, v, 1)
	assert.Equal(t, "trip-0830", v[0].TripID)
	assert.Equal(t, "5", v[0].RouteID)
	assert.Equal(t, "20260906", v[0].StartDate)
}

// TestTracker_UpdateAuthorized_RemovalWins: a vehicle deactivated while a report
// for it was being authorized and saved must stay out of the feed.
func TestTracker_UpdateAuthorized_RemovalWins(t *testing.T) {
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	loc := &model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}

	now := time.Now()
	tr.SetClock(func() time.Time { return now })
	authorizedAt := now
	tr.Remove("bus-1") // deactivated mid-report
	if tr.UpdateAuthorized(loc, authorizedAt) {
		t.Fatal("a report authorized before the removal was published")
	}
	if n := len(tr.ActiveVehicles()); n != 0 {
		t.Fatalf("the removed vehicle is back in the feed (%d active)", n)
	}

	// Reactivated since: a report authorized after the removal is published.
	reactivatedAt := now.Add(time.Nanosecond)
	if !tr.UpdateAuthorized(loc, reactivatedAt) {
		t.Fatal("a report authorized after the removal was dropped")
	}
	if n := len(tr.ActiveVehicles()); n != 1 {
		t.Fatalf("want 1 active vehicle, got %d", n)
	}
}

func TestTracker_UpdateAuthorized_NoRemoval(t *testing.T) {
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	loc := &model.LocationReport{VehicleID: "bus-2", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	if !tr.UpdateAuthorized(loc, time.Now()) {
		t.Fatal("a report for a vehicle never removed was dropped")
	}
}

// TestTracker_ASeededReportCountsFromWhenItWasReceived: STALENESS_THRESHOLD
// is how long a vehicle stays in the feed after its last report. A report
// seeded at startup was received before the restart, so it stays that long
// from then: stamped with the restart's time, a vehicle silent since just
// before a restart stayed in the feed for nearly two thresholds.
func TestTracker_ASeededReportCountsFromWhenItWasReceived(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	received := time.Now().Add(-4 * time.Minute)
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", TripID: "T1", Latitude: 47.6, Longitude: -122.3,
		Timestamp: received.Unix(), ReceivedAt: received})
	tracker.Update(&model.LocationReport{VehicleID: "bus-gone", TripID: "T2", Latitude: 47.6, Longitude: -122.3,
		Timestamp: received.Unix(), ReceivedAt: time.Now().Add(-6 * time.Minute)})

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1, "the vehicle received over a threshold ago is out of the feed")
	assert.Equal(t, "bus-1", active[0].VehicleID)
	assert.True(t, active[0].UpdatedAt.Equal(received), "counted from when it was received, not from the restart")
}

// TestTracker_ALiveReportCountsFromNow: a live report carries no receipt
// time, and one from a clock ahead of the server's is taken as received now.
func TestTracker_ALiveReportCountsFromNow(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	before := time.Now()
	tracker.Update(&model.LocationReport{VehicleID: "bus-live", TripID: "T1", Latitude: 47.6, Longitude: -122.3, Timestamp: before.Unix()})
	tracker.Update(&model.LocationReport{VehicleID: "bus-ahead", TripID: "T2", Latitude: 47.6, Longitude: -122.3,
		Timestamp: before.Unix(), ReceivedAt: before.Add(time.Hour)})
	after := time.Now()

	active := tracker.ActiveVehicles()
	require.Len(t, active, 2)
	for _, v := range active {
		assert.False(t, v.UpdatedAt.Before(before), v.VehicleID)
		assert.False(t, v.UpdatedAt.After(after), v.VehicleID)
	}
}

// TestTracker_UpdateAuthorized_KeepsTheNewerReport: two reports from one
// vehicle can be handled at once, and the older can finish last. It must not
// put the vehicle back where it was, as the startup seed, which takes the
// latest by the fix's own timestamp, never does.
func TestTracker_UpdateAuthorized_KeepsTheNewerReport(t *testing.T) {
	tr := NewTracker(5 * time.Minute)
	defer tr.Stop()
	now := time.Now()
	newer := &model.LocationReport{VehicleID: "bus-1", Latitude: 3, Longitude: 4, Timestamp: now.Unix()}
	older := &model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: now.Unix() - 5}

	tr.UpdateAuthorized(newer, now)
	tr.UpdateAuthorized(older, now)

	active := tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, now.Unix(), active[0].Timestamp, "the feed went back to the older report")
	assert.Equal(t, 3.0, active[0].Latitude)
	assert.Equal(t, 4.0, active[0].Longitude)
}

func TestTracker_UpdateAuthorized_ExpiredFutureReportDoesNotBlockCorrected(t *testing.T) {
	tr := NewTracker(60 * time.Second)
	defer tr.Stop()
	now := time.Unix(1_700_000_000, 0)
	tr.SetClock(func() time.Time { return now })

	future := &model.LocationReport{VehicleID: "bus-1", Latitude: 47.6, Longitude: -122.3, Timestamp: now.Unix() + 90}
	require.True(t, tr.UpdateAuthorized(future, now))

	now = now.Add(61 * time.Second)
	require.Empty(t, tr.ActiveVehicles(), "future-dated report has expired before cleanup runs")

	corrected := &model.LocationReport{VehicleID: "bus-1", Latitude: 47.61, Longitude: -122.31, Timestamp: now.Unix()}
	require.True(t, tr.UpdateAuthorized(corrected, now))

	active := tr.ActiveVehicles()
	require.Len(t, active, 1, "expired cached entry must not block a fresh corrected report")
	assert.Equal(t, corrected.Timestamp, active[0].Timestamp)
	assert.Equal(t, corrected.Latitude, active[0].Latitude)
	assert.Equal(t, corrected.Longitude, active[0].Longitude)

	// While active, an older out-of-order report is still dropped (#837).
	older := &model.LocationReport{VehicleID: "bus-1", Latitude: 47.59, Longitude: -122.29, Timestamp: now.Unix() - 5}
	require.True(t, tr.UpdateAuthorized(older, now))
	active = tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, corrected.Timestamp, active[0].Timestamp)

	// After expiration and explicit cleanup, a subsequent report also publishes.
	now = now.Add(61 * time.Second)
	tr.cleanup()
	require.Empty(t, tr.ActiveVehicles())
	next := &model.LocationReport{VehicleID: "bus-1", Latitude: 47.62, Longitude: -122.32, Timestamp: now.Unix()}
	require.True(t, tr.UpdateAuthorized(next, now))
	active = tr.ActiveVehicles()
	require.Len(t, active, 1)
	assert.Equal(t, next.Timestamp, active[0].Timestamp)
}

// TestTracker_OnlyVehicleOnTrip: one vehicle reporting a trip is the trip's;
// two at once, as on a headway route, are neither, and one gone stale leaves
// the other the only one.
func TestTracker_OnlyVehicleOnTrip(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	now := time.Now()
	tracker.Update(&model.LocationReport{VehicleID: "bus-a", TripID: "T1", Latitude: 47.6, Longitude: -122.3, Timestamp: now.Unix()})

	v, ok := tracker.OnlyVehicleOnTrip("T1")
	require.True(t, ok)
	assert.Equal(t, "bus-a", v.VehicleID)

	tracker.Update(&model.LocationReport{VehicleID: "bus-b", TripID: "T1", Latitude: 47.6, Longitude: -122.3, Timestamp: now.Unix()})
	_, ok = tracker.OnlyVehicleOnTrip("T1")
	assert.False(t, ok, "two vehicles on the trip")
	_, ok = tracker.VehicleOnTrip("T1")
	assert.True(t, ok, "the trip is still reported")

	tracker.mu.Lock()
	tracker.vehicles["bus-b"].UpdatedAt = now.Add(-6 * time.Minute)
	tracker.mu.Unlock()
	v, ok = tracker.OnlyVehicleOnTrip("T1")
	require.True(t, ok, "the stale one doesn't count")
	assert.Equal(t, "bus-a", v.VehicleID)

	_, ok = tracker.OnlyVehicleOnTrip("")
	assert.False(t, ok)
}

func TestTracker_ResolveTrip_ServiceDates(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	now := time.Now()
	tracker.SetClock(func() time.Time { return now })

	tracker.Update(&model.LocationReport{VehicleID: "bus-prev", TripID: "T1", StartDate: "20260301", Latitude: 47.6, Longitude: -122.3, Timestamp: now.Unix()})
	_, n := tracker.ResolveTrip("T1", "20260302")
	assert.Zero(t, n, "driver on another service date must not match requested date")

	tracker.Update(&model.LocationReport{VehicleID: "bus-undated", TripID: "T1", Latitude: 47.6, Longitude: -122.3, Timestamp: now.Unix() + 1})
	v, n := tracker.ResolveTrip("T1", "20260302")
	require.Equal(t, 1, n, "undated driver serves as fallback when no exact date exists")
	assert.Equal(t, "bus-undated", v.VehicleID)

	tracker.Update(&model.LocationReport{VehicleID: "bus-cur-1", TripID: "T1", StartDate: "20260302", Latitude: 47.6, Longitude: -122.3, Timestamp: now.Unix() + 2})
	v, n = tracker.ResolveTrip("T1", "20260302")
	require.Equal(t, 1, n, "exact service date must win over undated and previous-date drivers")
	assert.Equal(t, "bus-cur-1", v.VehicleID)

	tracker.Update(&model.LocationReport{VehicleID: "bus-cur-2", TripID: "T1", StartDate: "20260302", Latitude: 47.6, Longitude: -122.3, Timestamp: now.Unix() + 3})
	_, n = tracker.ResolveTrip("T1", "20260302")
	assert.Equal(t, 2, n, "two vehicles on the same service date must both count")
}

func float64ptr(v float64) *float64 {
	return &v
}

func stringptr(v string) *string {
	return &v
}
