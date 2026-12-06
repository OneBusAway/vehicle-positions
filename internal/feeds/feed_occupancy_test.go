package feeds

import (
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/feeds/feedstest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// occupancyStatusNames is every occupancy_status model accepts from a report,
// in enum order. The app's tests pin that list; the feed must publish each one.
func occupancyStatusNames() []string {
	var names []string
	for _, v := range slices.Sorted(maps.Keys(gtfsrt.VehiclePosition_OccupancyStatus_name)) {
		name := gtfsrt.VehiclePosition_OccupancyStatus_name[v]
		if _, ok := model.ParseOccupancyStatus(name); ok {
			names = append(names, name)
		}
	}
	return names
}

func TestBuildFeed_OccupancyStatus(t *testing.T) {
	names := occupancyStatusNames()
	require.NotEmpty(t, names)
	now := time.Now().Unix()
	est := feedstest.SampleEstimate()
	// Every driver is on the rider estimate's trip, so the rider entity sits
	// beside vehicles that do carry a value.
	vehicles := []*tracking.VehicleState{
		{VehicleID: "unsaid", TripID: est.Key.TripID, StartDate: est.Key.StartDate, Latitude: 47.6, Longitude: -122.33, Timestamp: now},
	}
	for i, name := range names {
		vehicles = append(vehicles, &tracking.VehicleState{
			VehicleID: "bus-" + strconv.Itoa(i), TripID: est.Key.TripID, StartDate: est.Key.StartDate,
			Latitude: 47.6, Longitude: -122.33, Timestamp: now, OccupancyStatus: name,
		})
	}

	feed := buildFeed(vehicles, []rider.TripEstimate{est})
	assert.Empty(t, feedstest.ValidateFeedCompliance(t, feed))

	byID := make(map[string]*gtfsrt.VehiclePosition)
	for _, e := range feed.Entity {
		byID[e.GetId()] = e.GetVehicle()
	}
	require.Len(t, byID, len(names)+2)
	for i, name := range names {
		vp := byID["bus-"+strconv.Itoa(i)]
		require.NotNil(t, vp.OccupancyStatus, "%s must be set, not left unset", name)
		assert.Equal(t, name, vp.GetOccupancyStatus().String())
	}
	assert.Nil(t, byID["unsaid"].OccupancyStatus, "a vehicle whose latest report did not say publishes none")
	riderVP := byID[riderEntityID(est)]
	require.NotNil(t, riderVP)
	assert.Nil(t, riderVP.OccupancyStatus, "a rider-reported vehicle never carries one, even on a trip whose driver said")
}
