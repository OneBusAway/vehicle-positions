package feeds

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/feeds/feedstest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

func float64ptr(v float64) *float64 {
	return &v
}

func TestBuildFeed_Empty(t *testing.T) {
	feed := BuildFeed(nil, nil)

	require.NotNil(t, feed.Header)
	assert.Equal(t, "2.0", feed.Header.GetGtfsRealtimeVersion())
	assert.Equal(t, gtfsrt.FeedHeader_FULL_DATASET, feed.Header.GetIncrementality())
	assert.NotZero(t, feed.Header.GetTimestamp())
	assert.Empty(t, feed.Entity)
}

func TestBuildFeed_WithVehicles(t *testing.T) {
	now := time.Now().Unix()
	bus1Ts := now - 100
	bus2Ts := now

	vehicles := []*tracking.VehicleState{
		{
			VehicleID: "bus-1",
			TripID:    "trip-0830",
			RouteID:   "5",
			StartDate: "20260906",
			Latitude:  -1.29,
			Longitude: 36.82,
			Bearing:   float64ptr(180),
			Speed:     float64ptr(8.5),
			Timestamp: bus1Ts,
		},
		// bus-2 unchanged: no trip fields at all.
		{
			VehicleID: "bus-2",
			Latitude:  -1.30,
			Longitude: 36.83,
			Timestamp: bus2Ts,
		},
		{
			VehicleID: "bus-3",
			RouteID:   "7",
			Latitude:  -1.31,
			Longitude: 36.84,
			Timestamp: bus2Ts,
		},
	}

	feed := BuildFeed(vehicles, nil)

	require.Len(t, feed.Entity, 3)

	var bus1, bus2, bus3 *gtfsrt.FeedEntity
	for _, e := range feed.Entity {
		switch e.GetId() {
		case "bus-1":
			bus1 = e
		case "bus-2":
			bus2 = e
		case "bus-3":
			bus3 = e
		}
	}

	require.NotNil(t, bus1)
	assert.Equal(t, float32(-1.29), bus1.Vehicle.Position.GetLatitude())
	assert.Equal(t, float32(36.82), bus1.Vehicle.Position.GetLongitude())
	assert.Equal(t, float32(180), bus1.Vehicle.Position.GetBearing())
	assert.Equal(t, float32(8.5), bus1.Vehicle.Position.GetSpeed())
	assert.Equal(t, uint64(bus1Ts), bus1.Vehicle.GetTimestamp())
	require.NotNil(t, bus1.Vehicle.Trip)
	assert.Equal(t, "trip-0830", bus1.Vehicle.Trip.GetTripId())
	assert.Equal(t, "5", bus1.Vehicle.Trip.GetRouteId())
	assert.Equal(t, "20260906", bus1.Vehicle.Trip.GetStartDate())

	require.NotNil(t, bus2)
	assert.Nil(t, bus2.Vehicle.Trip, "bus-2 has no trip, Trip should be nil")

	require.NotNil(t, bus3)
	require.NotNil(t, bus3.Vehicle.Trip, "a route-only report still gets a TripDescriptor")
	assert.Nil(t, bus3.Vehicle.Trip.TripId, "route-only report must not invent a trip_id")
	assert.Equal(t, "7", bus3.Vehicle.Trip.GetRouteId())
	assert.Nil(t, bus3.Vehicle.Trip.StartDate)

	// E012: header timestamp must be >= max entity timestamp.
	assert.GreaterOrEqual(t, feed.Header.GetTimestamp(), uint64(bus2Ts),
		"header timestamp must be >= max entity timestamp (E012)")
}

// TestBuildFeed_VehicleLabel: vehicle.label is the name a rider matches against
// the vehicle in front of them. A vehicle with no label leaves it unset rather
// than publishing an empty name or repeating the id.
func TestBuildFeed_VehicleLabel(t *testing.T) {
	tests := []struct {
		name  string
		label string
		want  *string
	}{
		{"labelled", "Bus 42", proto.String("Bus 42")},
		{"padded", " Bus 42  ", proto.String("Bus 42")},
		{"empty", "", nil},
		{"whitespace only", "   ", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			feed := BuildFeed([]*tracking.VehicleState{{
				VehicleID:    "vehicle-042",
				VehicleLabel: tc.label,
				Latitude:     -1.2921,
				Longitude:    36.8219,
				Timestamp:    time.Now().Unix(),
			}}, nil)
			require.Len(t, feed.Entity, 1)
			descriptor := feed.Entity[0].Vehicle.Vehicle
			require.NotNil(t, descriptor)
			assert.Equal(t, "vehicle-042", descriptor.GetId())
			assert.Equal(t, tc.want, descriptor.Label)
			assert.Empty(t, feedstest.ValidateFeedCompliance(t, feed))
		})
	}
}

func TestBuildFeed_TripDescriptorFields(t *testing.T) {
	now := time.Now().Unix()
	cases := []struct {
		name           string
		state          *tracking.VehicleState
		wantDescriptor bool
		wantTripID     string
		wantRoute      string
		wantDate       string
	}{
		{"trip only", &tracking.VehicleState{VehicleID: "a", TripID: "T1", Latitude: 1, Longitude: 1, Timestamp: now}, true, "T1", "", ""},
		{"route only", &tracking.VehicleState{VehicleID: "b", RouteID: "R1", Latitude: 1, Longitude: 1, Timestamp: now}, true, "", "R1", ""},
		{"route and date", &tracking.VehicleState{VehicleID: "c", RouteID: "R1", StartDate: "20260906", Latitude: 1, Longitude: 1, Timestamp: now}, true, "", "R1", "20260906"},
		{"all three", &tracking.VehicleState{VehicleID: "d", TripID: "T1", RouteID: "R1", StartDate: "20260906", Latitude: 1, Longitude: 1, Timestamp: now}, true, "T1", "R1", "20260906"},
		{"nothing", &tracking.VehicleState{VehicleID: "e", Latitude: 1, Longitude: 1, Timestamp: now}, false, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feed := BuildFeed([]*tracking.VehicleState{tc.state}, nil)
			require.Len(t, feed.Entity, 1)
			trip := feed.Entity[0].Vehicle.Trip
			if !tc.wantDescriptor {
				assert.Nil(t, trip)
				return
			}
			require.NotNil(t, trip)
			assert.Equal(t, tc.wantTripID, trip.GetTripId())
			assert.Equal(t, tc.wantRoute, trip.GetRouteId())
			assert.Equal(t, tc.wantDate, trip.GetStartDate())
			// Absent fields must be absent, not empty strings.
			assert.Equal(t, tc.wantTripID == "", trip.TripId == nil)
			assert.Equal(t, tc.wantRoute == "", trip.RouteId == nil)
			assert.Equal(t, tc.wantDate == "", trip.StartDate == nil)
		})
	}
}

func TestBuildFeed_PreservesExplicitZeroBearingAndSpeed(t *testing.T) {
	zero := 0.0
	vehicles := []*tracking.VehicleState{
		{
			VehicleID: "bus-1",
			Latitude:  1,
			Longitude: 2,
			Bearing:   &zero,
			Speed:     &zero,
			Timestamp: time.Now().Unix(),
		},
	}

	feed := BuildFeed(vehicles, nil)
	require.Len(t, feed.Entity, 1)

	pos := feed.Entity[0].Vehicle.Position
	require.NotNil(t, pos.Bearing)
	assert.Equal(t, float32(0), pos.GetBearing())

	require.NotNil(t, pos.Speed)
	assert.Equal(t, float32(0), pos.GetSpeed())
}

func TestBuildFeed_OmitsUnsetBearingAndSpeed(t *testing.T) {
	vehicles := []*tracking.VehicleState{
		{
			VehicleID: "bus-1",
			Latitude:  1,
			Longitude: 2,
			Timestamp: time.Now().Unix(),
		},
	}

	feed := BuildFeed(vehicles, nil)
	require.Len(t, feed.Entity, 1)

	pos := feed.Entity[0].Vehicle.Position
	assert.Equal(t, float32(1), pos.GetLatitude())
	assert.Equal(t, float32(2), pos.GetLongitude())
	assert.Nil(t, pos.Bearing)
	assert.Nil(t, pos.Speed)
}
