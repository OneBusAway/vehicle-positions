package storetest

import (
	"context"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/require"
)

// StartAlertTrip starts a trip on bus-trip-1, "Bus 1", on route R1 and GTFS
// trip T1. The trips, and with them their alerts, go when the test ends.
func StartAlertTrip(t *testing.T, store *store.Store) model.TripSummary {
	t.Helper()
	userID := SetupTripTestData(t, store)
	trip, err := store.StartTrip(context.Background(), userID, "bus-trip-1", "R1", "T1")
	require.NoError(t, err)
	return model.TripSummary{ID: trip.ID, VehicleID: "bus-trip-1", VehicleLabel: "Bus 1", RouteID: "R1", GtfsTripID: "T1", StartTime: trip.StartTime}
}
