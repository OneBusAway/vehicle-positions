package store_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAlerts_OffRouteFromStore runs the off-route alert over a real trip: the
// trip start AuthorizeLocation puts on each report must be the one ListTrips
// gives the trip, or no trip is ever off route.
func TestAlerts_OffRouteFromStore(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "R1", "T1")
	require.NoError(t, err)
	w := alerting.NewAlertWatcher(store, alertingtest.OffRouteSettings)
	w.SetWatchingSince(trip.StartTime)
	ix := ridertest.PlainFixtureIndex(t)
	w.WatchRoutes(func() *rider.Index { return ix })
	report := func(pos rider.LatLon, at time.Time) {
		t.Helper()
		loc := &model.LocationReport{DriverID: strconv.FormatInt(userID, 10), VehicleID: "bus-trip-1", TripID: "T1", RouteID: "R1", Latitude: pos.Lat, Longitude: pos.Lon}
		require.NoError(t, store.AuthorizeLocation(ctx, loc))
		w.Report(loc, at)
	}

	// The database and the test can disagree on the clock by a little, so
	// everything is timed from the trip's own start.
	report(ridertest.AlongT1(10, 3), trip.StartTime.Add(10*time.Second))
	firstOff := trip.StartTime.Add(20 * time.Second)
	report(ridertest.AlongT1(100, 200), firstOff)
	lastOff := firstOff.Add(alertingtest.OffRouteSettings.OffRouteAfter + time.Second)
	report(ridertest.AlongT1(400, 200), lastOff)

	got, err := w.List(ctx, lastOff)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
	assert.Equal(t, trip.ID, got[0].Trip.ID)
	assert.Equal(t, firstOff.UTC(), got[0].Since)

	_, err = store.EndTrip(ctx, trip.ID, userID, nil)
	require.NoError(t, err)
	got, err = w.List(ctx, lastOff)
	require.NoError(t, err)
	assert.Empty(t, got, "an ended trip has no alerts")
}
