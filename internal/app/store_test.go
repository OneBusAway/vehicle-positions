package app

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// The tracker is seeded from GetRecentLocations at startup, so a label that
// does not survive this round trip drops out of the feed after a restart until
// the vehicle's next report. A vehicle with no label must stay unlabelled.
func TestStore_GetRecentLocations_ReturnsVehicleLabel(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearTripTestData(t, store)
	t.Cleanup(func() { storetest.ClearTripTestData(t, store) })
	ctx := context.Background()

	_, err := store.UpsertVehicle(ctx, "bus-labelled", "Bus 42", "")
	require.NoError(t, err)
	now := time.Now().Unix()
	for _, id := range []string{"bus-labelled", "bus-unlabelled"} {
		require.NoError(t, store.SaveLocation(ctx, &model.LocationReport{VehicleID: id, Latitude: 1, Longitude: 2, Timestamp: now}))
	}
	storetest.OnActiveTrips(t, store)

	locs, err := store.GetRecentLocations(ctx, time.Now().Add(-5*time.Minute))
	require.NoError(t, err)
	labels := make(map[string]string, len(locs))
	for _, loc := range locs {
		labels[loc.VehicleID] = loc.VehicleLabel
	}
	assert.Equal(t, map[string]string{"bus-labelled": "Bus 42", "bus-unlabelled": ""}, labels)

	// main seeds the tracker by passing each of these rows to Update.
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	for _, loc := range locs {
		tracker.Update(loc)
	}
	published := make(map[string]*string)
	for _, e := range servedFeed(t, tracker).Entity {
		published[e.GetId()] = e.Vehicle.Vehicle.Label
	}
	assert.Equal(t, map[string]*string{"bus-labelled": proto.String("Bus 42"), "bus-unlabelled": nil}, published)
}

// A driver who knows only the route is the case that degrades worst: route_id is
// the only thing a consumer can match on, and losing it leaves the feed with
// nothing to put in a TripDescriptor at all.
func TestStore_GetRecentLocations_ReturnsRouteOnlyTripContext(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	_, err := store.Pool().Exec(ctx, "DELETE FROM location_points")
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, "DELETE FROM vehicles")
	require.NoError(t, err)

	loc := &model.LocationReport{
		VehicleID: "bus-route-only",
		RouteID:   "R1",
		StartDate: "20260906",
		Latitude:  1.0,
		Longitude: 2.0,
		Timestamp: time.Now().Unix(),
	}
	require.NoError(t, store.SaveLocation(ctx, loc))

	storetest.OnActiveTrips(t, store)
	locs, err := store.GetRecentLocations(ctx, time.Now().Add(-5*time.Minute))
	require.NoError(t, err)
	require.Len(t, locs, 1)
	require.Empty(t, locs[0].TripID)

	// The seeded report must still produce a TripDescriptor, which is what
	// the feed omits when both trip_id and route_id are empty. main seeds the
	// tracker by passing each of these rows to Update.
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.Update(locs[0])
	feed := servedFeed(t, tracker)
	require.Len(t, feed.Entity, 1)
	trip := feed.Entity[0].Vehicle.Trip
	require.NotNil(t, trip, "a seeded route-only vehicle must still carry a TripDescriptor")
	assert.Equal(t, "R1", trip.GetRouteId())
	assert.Equal(t, "20260906", trip.GetStartDate())
}
