package store_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

// pendingBatchFor is a retained batch holding one verified point.
func pendingBatchFor(t *testing.T, rideID, riderID string) PendingRideBatch {
	t.Helper()
	records, err := json.Marshal([]RidePointRecord{{
		Latitude: 47.6, Longitude: -122.3, Timestamp: 1756800000,
		Outcome: "matched", Corroboration: "schedule", AlongShape: 10, DistanceToShape: 5,
	}})
	require.NoError(t, err)
	progress, err := json.Marshal(RideProgress{State: "verified", PointsTotal: 1, PointsMatched: 1})
	require.NoError(t, err)
	return PendingRideBatch{RideID: rideID, RiderID: riderID, Records: records, Progress: progress}
}

func TestStore_PendingRideBatchRoundTrip(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	r := registerTestRider(t, store)
	ride := startTestRide(t, store, r.ID)

	require.NoError(t, store.SavePendingRideBatch(ctx, pendingBatchFor(t, ride.ID, r.ID)))

	batches, err := store.ListPendingRideBatches(ctx)
	require.NoError(t, err)
	require.Len(t, batches, 1)
	assert.Equal(t, ride.ID, batches[0].RideID)
	assert.Equal(t, r.ID, batches[0].RiderID)
	assert.False(t, batches[0].RetainedAt.IsZero())

	// A retention retried for the same ride replaces the payload, not the row.
	require.NoError(t, store.SavePendingRideBatch(ctx, pendingBatchFor(t, ride.ID, r.ID)))
	batches, err = store.ListPendingRideBatches(ctx)
	require.NoError(t, err)
	assert.Len(t, batches, 1, "a second retention upserts")

	require.NoError(t, store.ClearPendingRideBatch(ctx, ride.ID))
	batches, err = store.ListPendingRideBatches(ctx)
	require.NoError(t, err)
	assert.Empty(t, batches)

	// Clearing again is not an error: the row may already be gone.
	require.NoError(t, store.ClearPendingRideBatch(ctx, ride.ID))
}

func TestStore_RecoverPendingRideBatches(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	r := registerTestRider(t, store)
	ride := startTestRide(t, store, r.ID)

	require.NoError(t, store.SavePendingRideBatch(ctx, pendingBatchFor(t, ride.ID, r.ID)))
	// A ride that no longer exists keeps no points: its row is dropped.
	require.NoError(t, store.SavePendingRideBatch(ctx, pendingBatchFor(t, uuid.NewString(), r.ID)))

	recovered, err := store.RecoverPendingRideBatches(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, recovered, "only the batch whose ride still exists is stored")

	// The points were stored through the normal path: the ride's progress
	// carries them.
	rides, err := store.ListRides(ctx, "", 100, 0)
	require.NoError(t, err)
	var got *Ride
	for i := range rides {
		if rides[i].ID == ride.ID {
			got = &rides[i]
		}
	}
	require.NotNil(t, got)
	assert.Equal(t, 1, got.PointsTotal, "the recovered batch's progress reached the ride")

	batches, err := store.ListPendingRideBatches(ctx)
	require.NoError(t, err)
	assert.Empty(t, batches, "both rows are cleared")

	// Nothing left to recover.
	recovered, err = store.RecoverPendingRideBatches(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, recovered)
}
