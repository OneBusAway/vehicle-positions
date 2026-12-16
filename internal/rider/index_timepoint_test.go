package rider

import (
	"testing"
	"time"

	gtfs "github.com/OneBusAway/go-gtfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildIndex_Timepoints(t *testing.T) {
	timepoints := func(ix *Index, tripID string) []bool {
		trip, ok := ix.Trip(tripID)
		require.True(t, ok)
		flags := make([]bool, 0, len(trip.StopTimes))
		for _, st := range trip.StopTimes {
			flags = append(flags, st.Timepoint)
		}
		return flags
	}

	assert.Equal(t, []bool{true, true, true}, timepoints(fixtureIndex(t), "T1"),
		"a feed with no timepoint column has exact times at every stop")

	ix := fixtureIndexEdited(t, "stop_times.txt",
		"trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled,timepoint\n"+
			"T1,08:00:00,08:00:00,ST1,1,0,1\n"+
			"T1,08:05:00,08:05:00,ST2,2,500,0\n"+
			"T1,08:10:00,08:10:00,ST3,3,1001,\n")
	assert.Equal(t, []bool{true, false, true}, timepoints(ix, "T1"), "1 and an empty cell are timepoints, as GTFS defaults an empty value to 1; 0 is not")
}

// A GTFS-Flex row has no stop, and go-gtfs returns it with a nil Stop and no
// times. The index leaves it out: as a stop it would have an empty ID and an
// arrival of 0 in the middle of the trip.
func TestBuildIndex_LeavesOutFlexStopTimes(t *testing.T) {
	static := fixtureStatic(t, fixtureTimezone)
	var trip *gtfs.ScheduledTrip
	for i := range static.Trips {
		if static.Trips[i].ID == "T1" {
			trip = &static.Trips[i]
		}
	}
	require.NotNil(t, trip)
	require.Len(t, trip.StopTimes, 3)
	flex := gtfs.ScheduledStopTime{
		Trip:         trip,
		StopSequence: 2,
		Flex:         &gtfs.FlexStopTime{LocationGroup: &gtfs.LocationGroup{Id: "LG1"}},
	}
	trip.StopTimes[1].StopSequence, trip.StopTimes[2].StopSequence = 3, 4
	trip.StopTimes = []gtfs.ScheduledStopTime{trip.StopTimes[0], flex, trip.StopTimes[1], trip.StopTimes[2]}

	ix, err := BuildIndex(static, "fixture", fixtureLoadedAt)
	require.NoError(t, err)

	info, ok := ix.Trip("T1")
	require.True(t, ok)
	ids := make([]string, 0, len(info.StopTimes))
	for _, st := range info.StopTimes {
		ids = append(ids, st.StopID)
		assert.NotEmpty(t, st.StopID)
	}
	assert.Equal(t, []string{"ST1", "ST2", "ST3"}, ids, "the location group is not a stop")
	assert.Equal(t, 5*time.Minute, info.StopTimes[1].Arrival-info.StopTimes[0].Arrival, "the times still run in order")
}
