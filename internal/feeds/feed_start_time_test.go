package feeds

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/feeds/feedstest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

func TestBuildFeed_RiderEstimateStartTime(t *testing.T) {
	headway := feedstest.SampleEstimate()
	headway.StartTime, headway.FrequencyBased = "07:59:59", true
	timetable := feedstest.SampleEstimate()
	timetable.Key.StartDate = "20260903"

	feed := BuildFeed(nil, []rider.TripEstimate{headway, timetable})
	require.Len(t, feed.Entity, 2)
	assert.Equal(t, "07:59:59", feed.Entity[0].GetVehicle().GetTrip().GetStartTime())
	assert.Nil(t, feed.Entity[1].GetVehicle().GetTrip().StartTime, "a trip run by timetable has no start_time")
}
