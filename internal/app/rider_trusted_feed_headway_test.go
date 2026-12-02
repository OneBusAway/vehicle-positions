package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// TestRiderUpload_TwoFeedVehiclesOnAHeadwayTripContradictNoRider: the agency's
// feed has two vehicles on the same trip of frequencies.txt at once, as a
// headway route's vehicles are. A rider aboard one was checked against
// whichever the feed listed last, here the run 880 m behind: three points
// later the ride was ended as contradicted and the rider, who did nothing
// wrong, was blocked. With two vehicles on the trip in the feed, nothing is
// checked, not against a driver here on the trip either, who is one more of
// them or one of the two; the trip still counts as covered.
func TestRiderUpload_TwoFeedVehiclesOnAHeadwayTripContradictNoRider(t *testing.T) {
	// The rider is aboard the vehicle 900 m along; the run behind is 20 m along.
	const aboard, behind = 900.0, 20.0
	tests := []struct {
		name   string
		feed   []float64 // how far along each of the feed's vehicles is, in feed order
		driver bool      // a driver here reports the trip too, from the run behind
	}{
		{name: "the run behind is later in the feed", feed: []float64{aboard, behind}},
		{name: "the run behind is earlier in the feed", feed: []float64{behind, aboard}},
		{name: "a driver here is on the trip as well", feed: []float64{aboard, behind}, driver: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := headwayStartEnv(t, "T1,06:00:00,24:00:00,600,0")
			env.now = time.Date(2026, 9, 2, 14, 0, 0, 0, env.index.Timezone())
			t1, ok := env.index.Trip("T1")
			require.True(t, ok)

			var entities []*gtfsrt.FeedEntity
			for i, along := range tc.feed {
				id, p := string(rune('a'+i)), t1.Shape.PointAt(along)
				entities = append(entities, &gtfsrt.FeedEntity{
					Id: proto.String(id),
					Vehicle: &gtfsrt.VehiclePosition{
						Trip:      &gtfsrt.TripDescriptor{TripId: proto.String("T1"), StartDate: proto.String("20260902")},
						Vehicle:   &gtfsrt.VehicleDescriptor{Id: proto.String("bus-" + id)},
						Position:  &gtfsrt.Position{Latitude: proto.Float32(float32(p.Lat)), Longitude: proto.Float32(float32(p.Lon))},
						Timestamp: proto.Uint64(uint64(env.now.Unix())),
					},
				})
			}
			body, err := proto.Marshal(&gtfsrt.FeedMessage{
				Header: &gtfsrt.FeedHeader{GtfsRealtimeVersion: proto.String("2.0"), Timestamp: proto.Uint64(uint64(env.now.Unix()))},
				Entity: entities,
			})
			require.NoError(t, err)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
			defer srv.Close()
			feed := rider.NewTrustedFeed([]string{srv.URL}, srv.Client(), defaultTrustedMaxAge)
			feed.Poll(t.Context())
			require.Empty(t, feed.Health()[0].LastError)

			tracker := tracking.NewTracker(time.Minute)
			defer tracker.Stop()
			if tc.driver {
				p := t1.Shape.PointAt(behind)
				tracker.Update(&model.LocationReport{VehicleID: "bus-here", TripID: "T1", Latitude: p.Lat, Longitude: p.Lon, Timestamp: env.now.Unix()})
			}
			env.svc.trusted = trustedSources{feed: feed, tracker: tracker}

			riderID, tok := env.register(t)
			ride := env.startRide(t, tok, map[string]any{"trip_id": "T1"})

			var pts []map[string]any
			for i := range 3 {
				p := t1.Shape.PointAt(aboard + float64(i*10))
				pts = append(pts, map[string]any{
					"latitude": p.Lat, "longitude": p.Lon, "accuracy": 5, "speed": 10, "bearing": 0,
					"timestamp": env.now.Unix() - int64(2-i),
				})
			}
			resp, code := env.upload(t, tok, ride.RideID, pts)
			require.Equal(t, 200, code)
			require.Equal(t, 3, resp.Accepted, "the points are on the trip and on its schedule")

			assert.False(t, resp.Ended, "the ride was ended: %s", resp.EndReason)
			assert.Equal(t, "unavailable", resp.Corroboration, "judged against one of the trip's vehicles")
			assert.Equal(t, 0, env.store.riders[riderID].Score)
			assert.Equal(t, "new", env.store.riders[riderID].Tier)
			assert.True(t, env.svc.trusted.Covers(rider.TripKey{TripID: "T1", StartDate: "20260902"}, env.now), "the trip is still covered")
		})
	}
}
