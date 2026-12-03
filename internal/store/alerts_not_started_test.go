package store_test

import (
	"context"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAlerts_NotStartedFromStore runs the alert over a real trip: the trips the
// store lists as started must carry what the alert needs.
func TestAlerts_NotStartedFromStore(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.SetupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "R1", "T1")
	require.NoError(t, err)
	_, err = store.EndTrip(ctx, trip.ID, userID, nil)
	require.NoError(t, err)
	// The trip ran T1 a minute late on the test day.
	_, err = store.Pool().Exec(ctx, `UPDATE trips SET start_time = $1, end_time = $2 WHERE id = $3`,
		alertingtest.OnBlockDay(8, 1, 0), alertingtest.OnBlockDay(8, 12, 0), trip.ID)
	require.NoError(t, err)

	w := alerting.NewAlertWatcher(store, alertingtest.NotStartedSettings)
	ix := alertingtest.BlockFixtureIndex(t)
	w.WatchRoutes(func() *rider.Index { return ix })
	w.WatchBlocks(store)

	got, err := w.List(ctx, alertingtest.OnBlockDay(8, 36, 0))
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertNotStarted, got[0].Kind)
	assert.Equal(t, trip.ID, got[0].Trip.ID)
	assert.Equal(t, "bus-trip-1", got[0].Trip.VehicleID)
	assert.Equal(t, "Bus 1", got[0].Trip.VehicleLabel)
	assert.Equal(t, "Trip Driver", got[0].Trip.DriverName)
	assert.Equal(t, "T7", got[0].NextTrip.GtfsTripID)
}
