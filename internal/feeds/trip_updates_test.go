package feeds

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
)

// TestTripUpdates_DelayIsRoundedToTheSecond: GTFS-RT counts a delay in whole
// seconds, rounded as the admin live answer rounds the same deviation, and the
// stop's arrival time is its time in the timetable plus that delay, to the
// second, even when the GTFS parser interpolated the stop's time to a fraction
// of one.
func TestTripUpdates_DelayIsRoundedToTheSecond(t *testing.T) {
	tests := []struct {
		deviation time.Duration
		want      int32
	}{
		{90*time.Second + 400*time.Millisecond, 90},
		{90*time.Second + 600*time.Millisecond, 91},
		{-(30*time.Second + 600*time.Millisecond), -31},
	}
	for _, tc := range tests {
		v := measuredVehicle("bus-1")
		v.ScheduleDeviation = &tc.deviation
		scheduled := v.ScheduledArrival.Add(300 * time.Millisecond)
		v.ScheduledArrival = &scheduled
		feed := buildTripUpdates([]*tracking.VehicleState{v})
		require.Len(t, feed.GetEntity(), 1)
		tu := feed.GetEntity()[0].GetTripUpdate()
		assert.Equal(t, tc.want, tu.GetDelay(), tc.deviation)
		arrival := tu.GetStopTimeUpdate()[0].GetArrival()
		assert.Equal(t, tc.want, arrival.GetDelay(), tc.deviation)
		assert.Equal(t, scheduled.Unix()+int64(tc.want), arrival.GetTime(), tc.deviation)
	}
}

// measuredVehicle is a driver vehicle on a timetabled trip, placed heading to
// its second stop, due there at 08:05 Pacific, two minutes late: one the trip
// updates feed publishes.
func measuredVehicle(vehicleID string) *tracking.VehicleState {
	scheduled := time.Date(2026, 9, 2, 15, 5, 0, 0, time.UTC)
	return &tracking.VehicleState{
		VehicleID: vehicleID, TripID: "T1", RouteID: "R1", StartDate: "20260902",
		Latitude: 47.6, Longitude: -122.33, Timestamp: time.Now().Unix(),
		StopID: "ST2", StopSequence: 2, ScheduleDeviation: trackingtest.Dur(2 * time.Minute), ScheduledArrival: &scheduled,
	}
}

// TestBuildTripUpdates_Excluded: a vehicle is published only with a trip_id
// on a timetabled trip, a measured delay and a stop, with its time in the
// timetable, to carry it. Without any one of them it stays out, rather than
// going out as on time.
func TestBuildTripUpdates_Excluded(t *testing.T) {
	tests := []struct {
		name string
		edit func(v *tracking.VehicleState)
	}{
		{"unknown deviation", func(v *tracking.VehicleState) { v.ScheduleDeviation = nil }},
		{"route only", func(v *tracking.VehicleState) { v.TripID = "" }},
		{"a trip in frequencies.txt", func(v *tracking.VehicleState) { v.FrequencyBased, v.StartTime = true, "12:00:00" }},
		{"no stop", func(v *tracking.VehicleState) { v.StopID, v.StopSequence = "", 0 }},
		{"no scheduled arrival", func(v *tracking.VehicleState) { v.ScheduledArrival = nil }},
		{"non-positive timestamp", func(v *tracking.VehicleState) { v.Timestamp = 0 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			excluded := measuredVehicle("excluded")
			tc.edit(excluded)
			feed := buildTripUpdates([]*tracking.VehicleState{measuredVehicle("kept"), excluded})
			require.Len(t, feed.GetEntity(), 1)
			assert.Equal(t, "kept", feed.GetEntity()[0].GetId())
		})
	}
}
