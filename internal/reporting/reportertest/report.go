package reportertest

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
)

// Route is the route routeID of rep, which must have it.
func Route(t *testing.T, rep *reporting.ServiceReport, routeID string) reporting.RouteReport {
	t.Helper()
	for _, route := range rep.Routes {
		if route.RouteID == routeID {
			return route
		}
	}
	t.Fatalf("route %s is not in the report", routeID)
	return reporting.RouteReport{}
}

// Trip is the trip tripID of route, which must have it.
func Trip(t *testing.T, route reporting.RouteReport, tripID string) reporting.TripReport {
	t.Helper()
	for _, trip := range route.Trips {
		if trip.GtfsTripID == tripID {
			return trip
		}
	}
	t.Fatalf("trip %s is not in route %s", tripID, route.RouteID)
	return reporting.TripReport{}
}

// RouteGapsJSON is the route's gaps as the API encodes them.
func RouteGapsJSON(t *testing.T, route reporting.RouteReport) string {
	t.Helper()
	encoded, err := json.Marshal(route)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &fields))
	gaps, ok := fields["gaps"]
	require.True(t, ok, "route %s has no gaps field", route.RouteID)
	return string(gaps)
}
