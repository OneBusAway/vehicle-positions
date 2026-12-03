package app

import (
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stringptr(v string) *string {
	return &v
}

// occupancyStatusNames is every occupancy_status a report may carry, in the
// order GTFS-RT lists them. It is spelled out rather than derived from
// occupancyStatuses, so dropping or renaming a value there fails these tests.
var occupancyStatusNames = []string{
	"EMPTY",
	"MANY_SEATS_AVAILABLE",
	"FEW_SEATS_AVAILABLE",
	"STANDING_ROOM_ONLY",
	"CRUSHED_STANDING_ROOM_ONLY",
	"FULL",
	"NOT_ACCEPTING_PASSENGERS",
}

// The spec's enum is what a generated client offers, so it must be exactly the
// names the handler accepts.
func TestOpenAPI_OccupancyStatusEnumMatchesCode(t *testing.T) {
	t.Parallel()
	node, ok := apitest.LoadOpenAPISpec(t).Mappings()["#/components/schemas/LocationReport/properties/occupancy_status"]
	require.True(t, ok, "LocationReport must document occupancy_status")
	want := make([]any, len(occupancyStatusNames))
	for i, name := range occupancyStatusNames {
		want[i] = name
	}
	assert.Equal(t, want, node["enum"])
}
