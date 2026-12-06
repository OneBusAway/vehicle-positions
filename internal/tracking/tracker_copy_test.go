package tracking

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCopyOf: a copy holds the same value at another address, so changing one
// leaves the other as it was, and nil stays nil.
func TestCopyOf(t *testing.T) {
	assert.Nil(t, copyOf[float64](nil))

	bearing := 90.0
	got := copyOf(&bearing)
	require.NotNil(t, got)
	assert.NotSame(t, &bearing, got)
	assert.Equal(t, 90.0, *got)
	*got = 180
	assert.Equal(t, 90.0, bearing)
}

// TestTracker_UpdateKeepsNoPointerOfTheReport: the tracker copies what a
// report points to, so the caller changing its report afterwards changes
// nothing the tracker holds.
func TestTracker_UpdateKeepsNoPointerOfTheReport(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	defer tracker.Stop()
	bearing, speed, accuracy := 90.0, 8.0, 5.0
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: 1,
		Bearing: &bearing, Speed: &speed, Accuracy: &accuracy})

	bearing, speed, accuracy = 180, 0, 50

	got := tracker.ActiveVehicles()
	require.Len(t, got, 1)
	assert.Equal(t, 90.0, *got[0].Bearing)
	assert.Equal(t, 8.0, *got[0].Speed)
	assert.Equal(t, 5.0, *got[0].Accuracy)
}
