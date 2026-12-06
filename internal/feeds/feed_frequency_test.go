package feeds

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/feeds/feedstest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

func TestBuildFeed_FrequencyBasedRiderEstimateIsUnscheduled(t *testing.T) {
	est := feedstest.SampleEstimate()
	est.FrequencyBased = true
	feed := buildFeed(nil, []rider.TripEstimate{est})
	require.Len(t, feed.Entity, 1)
	assert.Equal(t, gtfsrt.TripDescriptor_UNSCHEDULED.Enum(), feed.Entity[0].GetVehicle().GetTrip().ScheduleRelationship)
}
