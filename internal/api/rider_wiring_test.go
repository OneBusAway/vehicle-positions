package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReapedRidesArePersistedThroughFinishRide covers the path the reap ticker
// takes: Reap ends its sessions in place and leaves them registered, so each
// one is filed through finishRide under the reason the session ended with.
func TestReapedRidesArePersistedThroughFinishRide(t *testing.T) {
	env := newRiderTestEnv(t)
	_, tok := env.Register(t)
	ride := env.startRide(t, tok, map[string]any{"trip_id": "T1", "start_date": "20260902"})

	// The session's start time comes from the stored ride, which the fake
	// store stamps with the wall clock, so the reap clock follows it.
	reaped := env.svc.agg.Reap(time.Now().Add(20 * time.Minute))
	require.Equal(t, []string{ride.RideID}, reaped)

	// The reason passed in is not the one recorded: the session ended itself.
	_, err := env.svc.finishRide(context.Background(), ride.RideID, rider.EndIdle)
	require.NoError(t, err)
	stored := env.Store.Rides[ride.RideID]
	assert.Equal(t, "ended", stored.Status)
	assert.Equal(t, "idle", stored.EndReason)

	// Filed and unregistered: a later sweep has nothing left to retry.
	assert.Empty(t, env.svc.agg.Reap(time.Now().Add(21*time.Minute)))
	_, err = env.svc.finishRide(context.Background(), ride.RideID, rider.EndIdle)
	assert.ErrorIs(t, err, errRideNotActive)
}

// TestReapedRideIsRetriedWhenTheStoreFails pins the retry: a ride whose
// outcome could not be written stays registered and ended, so the next sweep
// returns it again and the write is tried once more.
func TestReapedRideIsRetriedWhenTheStoreFails(t *testing.T) {
	env := newRiderTestEnv(t)
	_, tok := env.Register(t)
	ride := env.startRide(t, tok, map[string]any{"trip_id": "T1", "start_date": "20260902"})

	require.Equal(t, []string{ride.RideID}, env.svc.agg.Reap(time.Now().Add(20*time.Minute)))
	env.Store.FailNext = errors.New("write failed")
	_, err := env.svc.finishRide(context.Background(), ride.RideID, rider.EndIdle)
	require.Error(t, err)
	assert.Equal(t, "active", env.Store.Rides[ride.RideID].Status, "nothing was written")

	// Still registered and still ended, so the next sweep offers it again.
	require.Equal(t, []string{ride.RideID}, env.svc.agg.Reap(time.Now().Add(21*time.Minute)))
	_, err = env.svc.finishRide(context.Background(), ride.RideID, rider.EndIdle)
	require.NoError(t, err)
	assert.Equal(t, "ended", env.Store.Rides[ride.RideID].Status)
	assert.Equal(t, "idle", env.Store.Rides[ride.RideID].EndReason)
}

func TestTrustedSources_LocalDriverCoversItsTrip(t *testing.T) {
	tracker := tracking.NewTracker(time.Minute)
	defer tracker.Stop()
	now := time.Now()
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", TripID: "T1", Latitude: 47.6, Longitude: -122.33, Timestamp: now.Unix()})

	feed := rider.NewTrustedFeed(nil, http.DefaultClient, 5*time.Minute)
	src := TrustedSources{Feed: feed, Tracker: tracker}
	assert.False(t, src.Configured(), "no external feed is configured")

	v, ok := src.Lookup(rider.TripKey{TripID: "T1", StartDate: "20260902"}, now)
	require.True(t, ok, "the driver half speaks for T1")
	assert.Equal(t, "bus-1", v.VehicleID)
	assert.Equal(t, rider.LatLon{Lat: 47.6, Lon: -122.33}, v.Pos)
	assert.Equal(t, now.Unix(), v.Timestamp.Unix())
	assert.True(t, src.Covers(rider.TripKey{TripID: "T1"}, now))
	assert.False(t, src.Covers(rider.TripKey{TripID: "T2"}, now))
	assert.False(t, TrustedSources{Feed: feed}.Covers(rider.TripKey{TripID: "T1"}, now), "nothing to consult without a tracker")
}

func TestTrustedSources_ServiceDateFiltering(t *testing.T) {
	now := time.Now()
	tracker := tracking.NewTracker(time.Minute)
	defer tracker.Stop()
	tracker.SetClock(func() time.Time { return now })

	feed := rider.NewTrustedFeed(nil, http.DefaultClient, 5*time.Minute)
	src := TrustedSources{Feed: feed, Tracker: tracker}
	keyToday := rider.TripKey{TripID: "T1", StartDate: "20260302"}

	// Driver tracked on previous service date must neither cover nor satisfy today.
	tracker.Update(&model.LocationReport{VehicleID: "bus-prev", TripID: "T1", StartDate: "20260301", Latitude: 47.6, Longitude: -122.33, Timestamp: now.Unix()})
	_, ok := src.Lookup(keyToday, now)
	assert.False(t, ok)
	assert.False(t, src.Covers(keyToday, now))

	// Adding an undated vehicle falls back when no exact-date match exists.
	tracker.Update(&model.LocationReport{VehicleID: "bus-undated", TripID: "T1", Latitude: 47.61, Longitude: -122.33, Timestamp: now.Unix()})
	v, ok := src.Lookup(keyToday, now)
	require.True(t, ok)
	assert.Equal(t, "bus-undated", v.VehicleID)
	assert.True(t, src.Covers(keyToday, now))

	// Adding an exact-date vehicle prefers exact match without ambiguity against yesterday or undated.
	tracker.Update(&model.LocationReport{VehicleID: "bus-today-1", TripID: "T1", StartDate: "20260302", Latitude: 47.62, Longitude: -122.33, Timestamp: now.Unix()})
	v, ok = src.Lookup(keyToday, now)
	require.True(t, ok)
	assert.Equal(t, "bus-today-1", v.VehicleID)
	assert.True(t, src.Covers(keyToday, now))

	// Adding a second vehicle on the requested date triggers #838 same-day ambiguity.
	tracker.Update(&model.LocationReport{VehicleID: "bus-today-2", TripID: "T1", StartDate: "20260302", Latitude: 47.63, Longitude: -122.33, Timestamp: now.Unix() + 1})
	_, ok = src.Lookup(keyToday, now)
	assert.False(t, ok, "two drivers on the requested service date must be ambiguous for Lookup")
	assert.True(t, src.Covers(keyToday, now), "trip on requested service date remains covered")
}
