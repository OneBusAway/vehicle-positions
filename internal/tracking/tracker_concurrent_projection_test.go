package tracking

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

func TestTracker_UpdateAuthorizedUsesLatestProjectionHint(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	trip := ridertest.MustTrip(t, ix, "T3")
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()

	pauseNext := make(chan struct{}, 1)
	projecting := make(chan struct{})
	resume := make(chan struct{})
	tracker.SetTripLocator(NewTripLocator(func() *rider.Index {
		select {
		case <-pauseNext:
			close(projecting)
			select {
			case <-resume:
			case <-t.Context().Done():
			}
		default:
		}
		return ix
	}, rider.DefaultThresholds().MaxShapeDistance))

	now := time.Now()
	report := func(pos rider.LatLon, elapsed time.Duration) *model.LocationReport {
		return &model.LocationReport{
			VehicleID: "bus-1",
			TripID:    trip.ID,
			Latitude:  pos.Lat,
			Longitude: pos.Lon,
			Timestamp: now.Add(elapsed).Unix(),
		}
	}
	tracker.MarkTripStarted("bus-1", 0)
	require.True(t, tracker.UpdateAuthorized(report(trip.Shape.PointAt(0), 0), now))

	pauseNext <- struct{}{}
	finished := make(chan bool, 1)
	go func() {
		finished <- tracker.UpdateAuthorized(report(ridertest.LoopClosingCorner(trip), 2*time.Second), now)
	}()
	select {
	case <-projecting:
	case <-time.After(5 * time.Second):
		t.Fatal("terminal report did not reach the locator")
	}

	// The approach report arrives while the terminal report has already
	// read the earlier hint from the first visit to this stop.
	require.True(t, tracker.UpdateAuthorized(report(trip.Shape.PointAt(trip.Shape.Length-40), time.Second), now))
	close(resume)
	select {
	case applied := <-finished:
		require.True(t, applied)
	case <-time.After(5 * time.Second):
		t.Fatal("terminal report did not finish")
	}

	active := tracker.ActiveVehicles()
	require.Len(t, active, 1)
	require.Equal(t, now.Add(2*time.Second).Unix(), active[0].Timestamp)
	require.Equal(t, "LP1", active[0].StopID)
	require.Equal(t, 4, active[0].StopSequence)
	require.True(t, active[0].StoppedAt)
}
