package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTracker_CleanupDropsAnOldTripStart: a trip start with no report inside
// the staleness window is forgotten, so a first report that comes after a long
// silence is not placed from the start of the shape.
func TestTracker_CleanupDropsAnOldTripStart(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.MarkTripStarted("bus-old")
	tracker.MarkTripStarted("bus-new")
	tracker.mu.Lock()
	tracker.tripStarted["bus-old"] = time.Now().Add(-6 * time.Minute)
	tracker.mu.Unlock()

	tracker.cleanup()

	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	assert.Nil(t, tracker.hint(&LocationReport{VehicleID: "bus-old", TripID: "T1"}), "no hint once the start is stale")
	hint := tracker.hint(&LocationReport{VehicleID: "bus-new", TripID: "T1"})
	require.NotNil(t, hint, "a start inside the window still counts")
	assert.Zero(t, *hint)
}
