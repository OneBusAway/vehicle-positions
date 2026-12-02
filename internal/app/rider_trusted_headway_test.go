package app

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// TestRiderUpload_TwoVehiclesOnAHeadwayTripContradictNoRider: two driver
// vehicles run the same trip of frequencies.txt at once, as a headway route's
// vehicles do. A rider aboard one was checked against whichever reported
// last, here the run 880 m behind: three points later the ride was ended as
// contradicted and the rider, who did nothing wrong, was blocked. With two
// vehicles on the trip, nothing is checked; the trip still counts as covered.
func TestRiderUpload_TwoVehiclesOnAHeadwayTripContradictNoRider(t *testing.T) {
	env := headwayStartEnv(t, "T1,06:00:00,24:00:00,600,0")
	env.now = time.Date(2026, 9, 2, 14, 0, 0, 0, env.index.Timezone())
	t1, ok := env.index.Trip("T1")
	require.True(t, ok)

	tracker := tracking.NewTracker(time.Minute)
	defer tracker.Stop()
	env.svc.trusted = trustedSources{feed: rider.NewTrustedFeed(nil, nil, defaultTrustedMaxAge), tracker: tracker}

	// bus-b is 900 m along with the rider aboard; bus-a, the run behind it,
	// is 20 m along and reported a second later.
	b, a := t1.Shape.PointAt(900), t1.Shape.PointAt(20)
	tracker.Update(&model.LocationReport{VehicleID: "bus-b", TripID: "T1", Latitude: b.Lat, Longitude: b.Lon, Timestamp: env.now.Unix() - 1})
	tracker.Update(&model.LocationReport{VehicleID: "bus-a", TripID: "T1", Latitude: a.Lat, Longitude: a.Lon, Timestamp: env.now.Unix()})

	riderID, tok := env.register(t)
	ride := env.startRide(t, tok, map[string]any{"trip_id": "T1"})

	var pts []map[string]any
	for i := range 3 {
		p := t1.Shape.PointAt(900 + float64(i*10))
		pts = append(pts, map[string]any{
			"latitude": p.Lat, "longitude": p.Lon, "accuracy": 5, "speed": 10, "bearing": 0,
			"timestamp": env.now.Unix() - int64(2-i),
		})
	}
	resp, code := env.upload(t, tok, ride.RideID, pts)
	require.Equal(t, 200, code)
	require.Equal(t, 3, resp.Accepted, "the points are on the trip and on its schedule")

	assert.False(t, resp.Ended, "the ride was ended: %s", resp.EndReason)
	assert.NotEqual(t, "contradicted", resp.Corroboration, "judged against the other run's vehicle")
	assert.Equal(t, 0, env.store.riders[riderID].Score)
	assert.Equal(t, "new", env.store.riders[riderID].Tier)
	assert.True(t, env.svc.trusted.Covers(rider.TripKey{TripID: "T1"}, env.now), "the trip is still covered")
}
