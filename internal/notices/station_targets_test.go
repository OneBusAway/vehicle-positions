package notices

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStationTargetReachesItsServedPlatforms(t *testing.T) {
	ix := ridertest.StationFixtureIndex(t)
	end := boardNow.Add(24 * time.Hour)
	station := Target{StopID: "TERM"}
	notice := boardNotice(1, &end, station, Target{StopID: "LP1"})
	draft, err := Validate(notice.Draft, ix, boardNow)
	require.NoError(t, err)
	assert.Equal(t, notice.Targets, draft.Targets, "a station stays stored as one selected target")

	posting := post(notice, ix)
	assert.Empty(t, posting.Gone)
	assert.ElementsMatch(t, []Selector{{AgencyID: "A", StopID: "LP1"}, {AgencyID: "A", StopID: "ST1"}}, posting.Selectors)
	reach := CountReach(ix, draft, boardNow)
	assert.Equal(t, 2, reach.Routes)
	assert.Equal(t, 2, reach.Stops)
	assert.Equal(t, 3, reach.Trips)

	notice.Targets = []Target{{RouteID: "R1", StopID: "TERM"}}
	_, err = Validate(notice.Draft, ix, boardNow)
	require.NoError(t, err)
	assert.Equal(t, []Selector{{RouteID: "R1", StopID: "ST1"}}, post(notice, ix).Selectors)
	reach = CountReach(ix, notice.Draft, boardNow)
	assert.Equal(t, 1, reach.Routes)
	assert.Equal(t, 1, reach.Stops)
	assert.Equal(t, 2, reach.Trips)
}
