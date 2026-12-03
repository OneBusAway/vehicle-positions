package feeds

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/feeds/feedstest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

func TestBuildFeed_RiderEntities(t *testing.T) {
	driver := &tracking.VehicleState{VehicleID: "bus-1", TripID: "T9", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	feed := buildFeed([]*tracking.VehicleState{driver}, []rider.TripEstimate{feedstest.SampleEstimate()})
	require.Len(t, feed.Entity, 2)
	e := feed.Entity[1]
	assert.Equal(t, "rider:T1:20260902", e.GetId())
	vp := e.GetVehicle()
	assert.Equal(t, "rider:T1:20260902", vp.GetVehicle().GetId(), "vehicle.id carries the start date so two service dates are two vehicles")
	assert.Equal(t, "Rider-reported", vp.GetVehicle().GetLabel())
	assert.Equal(t, "T1", vp.GetTrip().GetTripId())
	assert.Equal(t, "R1", vp.GetTrip().GetRouteId())
	assert.Equal(t, "20260902", vp.GetTrip().GetStartDate())
	assert.InDelta(t, 47.6045, vp.GetPosition().GetLatitude(), 0.0001)
	assert.InDelta(t, 12, vp.GetPosition().GetBearing(), 0.01)
	assert.InDelta(t, 8.5, vp.GetPosition().GetSpeed(), 0.01)
	assert.Equal(t, uint32(2), vp.GetCurrentStopSequence())
	assert.Equal(t, "ST2", vp.GetStopId())
	assert.Equal(t, gtfsrt.VehiclePosition_IN_TRANSIT_TO, vp.GetCurrentStatus())
	assert.Empty(t, feedstest.ValidateFeedCompliance(t, feed))
}

func TestBuildFeed_RiderEntity_NoSpeedNoStop(t *testing.T) {
	est := feedstest.SampleEstimate()
	est.Speed, est.StopID, est.StopSequence, est.RouteID = nil, "", 0, ""
	feed := buildFeed(nil, []rider.TripEstimate{est})
	vp := feed.Entity[0].GetVehicle()
	assert.Nil(t, vp.GetPosition().Speed)
	assert.Nil(t, vp.StopId)
	assert.Nil(t, vp.CurrentStopSequence)
	assert.Nil(t, vp.CurrentStatus)
	assert.Nil(t, vp.GetTrip().RouteId)
	assert.Empty(t, feedstest.ValidateFeedCompliance(t, feed))
}

func TestBuildFeed_HeaderTimestampCoversRiderEntities(t *testing.T) {
	est := feedstest.SampleEstimate()
	est.Timestamp = time.Now().Add(30 * time.Second) // aggregator clamps to now; buildFeed must still satisfy E012
	feed := buildFeed(nil, []rider.TripEstimate{est})
	assert.GreaterOrEqual(t, feed.Header.GetTimestamp(), feed.Entity[0].GetVehicle().GetTimestamp())
}
