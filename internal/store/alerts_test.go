package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAlerts_FromStore runs the alerts over real active trips: the trip
// fields come from the database, and ending the trip clears its alert.
func TestAlerts_FromStore(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "R1", "T1")
	require.NoError(t, err)
	w := alerting.NewAlertWatcher(store, alertingtest.Settings)
	// The database and the test can disagree on the clock by a little, so
	// everything is timed from the trip's own start.
	w.SetWatchingSince(trip.StartTime)

	got, err := w.List(ctx, trip.StartTime.Add(alertingtest.Settings.QuietAfter-time.Second))
	require.NoError(t, err)
	assert.Empty(t, got, "a trip just started is not quiet yet")

	quietAt := trip.StartTime.Add(alertingtest.Settings.QuietAfter + time.Second)
	got, err = w.List(ctx, quietAt)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertQuiet, got[0].Kind)
	assert.Equal(t, trip.ID, got[0].Trip.ID)
	assert.Equal(t, "bus-trip-1", got[0].Trip.VehicleID)
	assert.Equal(t, "Bus 1", got[0].Trip.VehicleLabel)
	assert.Equal(t, "Trip Driver", got[0].Trip.DriverName)
	assert.Equal(t, "R1", got[0].Trip.RouteID)
	assert.Equal(t, "T1", got[0].Trip.GtfsTripID)

	_, err = store.EndTrip(ctx, trip.ID, userID, nil)
	require.NoError(t, err)
	got, err = w.List(ctx, quietAt)
	require.NoError(t, err)
	assert.Empty(t, got, "an ended trip has no alerts")
}
