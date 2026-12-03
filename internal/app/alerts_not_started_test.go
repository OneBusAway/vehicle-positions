package app

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// TestAlerts_NotStartedFromStore runs the alert over a real trip: the trips the
// store lists as started must carry what the alert needs.
func TestAlerts_NotStartedFromStore(t *testing.T) {
	store := newTestStore(t)
	userID := setupTripTestData(t, store)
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

// TestOpenAPI_AlertNextTrip holds the next_trip schema to the struct it
// documents.
func TestOpenAPI_AlertNextTrip(t *testing.T) {
	spec := loadOpenAPISpec(t)
	schema, ok := spec.mappings()["#/components/schemas/AlertNextTrip"]
	require.True(t, ok, "schema AlertNextTrip must exist")
	properties, ok := schema["properties"].(map[string]any)
	require.True(t, ok)

	documented := make([]string, 0, len(properties))
	for name := range properties {
		documented = append(documented, name)
	}
	marshalled := make([]string, 0)
	for _, field := range structJSONFields(t)["AlertNextTrip"] {
		marshalled = append(marshalled, field.name)
	}
	assert.ElementsMatch(t, marshalled, documented)
	assert.ElementsMatch(t, []any{"gtfs_trip_id", "route_id", "block_id"}, schema["required"])
}
