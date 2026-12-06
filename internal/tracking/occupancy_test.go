package tracking

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

func TestTracker_OccupancyStatusFollowsLatestReport(t *testing.T) {
	tracker := NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	report := func(occupancy *string) string {
		t.Helper()
		loc := &model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), OccupancyStatus: occupancy}
		require.True(t, tracker.UpdateAuthorized(loc, time.Now()))
		active := tracker.ActiveVehicles()
		require.Len(t, active, 1)
		return active[0].OccupancyStatus
	}

	assert.Equal(t, "STANDING_ROOM_ONLY", report(stringptr("STANDING_ROOM_ONLY")))
	assert.Equal(t, "FULL", report(stringptr("FULL")), "a new value replaces the last")
	assert.Empty(t, report(nil), "a report that does not say clears it")

	// Update is how the tracker is seeded at startup.
	tracker.Update(&model.LocationReport{VehicleID: "bus-2", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), OccupancyStatus: stringptr("FEW_SEATS_AVAILABLE")})
	byID := make(map[string]string)
	for _, v := range tracker.ActiveVehicles() {
		byID[v.VehicleID] = v.OccupancyStatus
	}
	assert.Equal(t, "FEW_SEATS_AVAILABLE", byID["bus-2"], "a seeded vehicle publishes its latest report's value")
}
