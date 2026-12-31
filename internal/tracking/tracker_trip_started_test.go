package tracking

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTracker_AnOldTripStartGivesNoHintBeforeCleanup: cleanup runs once every
// maxAge, so a start can be stale for up to another maxAge before it is
// dropped. A first report in that time is not placed from the start of the
// shape either, where on a loop or an out-and-back it could take the wrong
// pass.
func TestTracker_AnOldTripStartGivesNoHintBeforeCleanup(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.MarkTripStarted("bus-old", 1)
	tracker.MarkTripStarted("bus-new", 2)
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	tracker.tripStarted["bus-old"] = tripStartHint{serverTripID: 1, at: time.Now().Add(-6 * time.Minute)}

	assert.Nil(t, tracker.hint(&model.LocationReport{VehicleID: "bus-old", TripID: "T1"}), "no hint once the start is stale")
	hint := tracker.hint(&model.LocationReport{VehicleID: "bus-new", TripID: "T1"})
	require.NotNil(t, hint, "a start inside the window still counts")
	assert.Zero(t, *hint)
}

// TestTracker_CleanupDropsAnOldTripStart: a trip start with no report inside
// the staleness window is forgotten, so a first report that comes after a long
// silence is not placed from the start of the shape.
func TestTracker_CleanupDropsAnOldTripStart(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.MarkTripStarted("bus-old", 1)
	tracker.MarkTripStarted("bus-new", 2)
	tracker.mu.Lock()
	tracker.tripStarted["bus-old"] = tripStartHint{serverTripID: 1, at: time.Now().Add(-6 * time.Minute)}
	tracker.mu.Unlock()

	tracker.cleanup()

	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	assert.Nil(t, tracker.hint(&model.LocationReport{VehicleID: "bus-old", TripID: "T1"}), "no hint once the start is stale")
	hint := tracker.hint(&model.LocationReport{VehicleID: "bus-new", TripID: "T1"})
	require.NotNil(t, hint, "a start inside the window still counts")
	assert.Zero(t, *hint)
}
