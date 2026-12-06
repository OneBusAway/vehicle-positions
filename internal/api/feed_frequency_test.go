package api

import (
	"net/http"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// feedScheduleRelationships is the schedule_relationship of each entity's
// trip in the feed tracker publishes, "unset" where it has none.
func feedScheduleRelationships(t *testing.T, tracker *tracking.Tracker) map[string]string {
	t.Helper()
	w := getFeed(feeds.HandleGetFeed(tracker, RiderOff{}), "")
	require.Equal(t, http.StatusOK, w.Code)
	var feed gtfsrt.FeedMessage
	require.NoError(t, proto.Unmarshal(w.Body.Bytes(), &feed))
	got := make(map[string]string)
	for _, e := range feed.Entity {
		rel := "unset"
		if r := e.GetVehicle().GetTrip().ScheduleRelationship; r != nil {
			rel = r.String()
		}
		got[e.GetId()] = rel
	}
	return got
}

// TestFeed_FrequencyBasedTripIsUnscheduled: the GTFS-RT spec makes a trip run
// by headway UNSCHEDULED, and the validator raises E013 when one is
// SCHEDULED. A timetabled trip stays SCHEDULED.
func TestFeed_FrequencyBasedTripIsUnscheduled(t *testing.T) {
	ix := ridertest.FrequencyFixtureIndex(t)
	tracker := trackingtest.NewPlacingTracker(t, ix)
	rl := auth.NewVehicleRateLimiter()
	t.Cleanup(rl.Stop)
	post := HandlePostLocation(&apitest.MockStore{}, tracker, rl)

	for vehicleID, tripID := range map[string]string{"bus-1": "T1", "bus-2": "T3"} {
		pos := ridertest.MustTrip(t, ix, tripID).Shape.PointAt(250)
		w := postLocationWithClaims(post, model.LocationReport{VehicleID: vehicleID, TripID: tripID, StartDate: "20260902",
			Latitude: pos.Lat, Longitude: pos.Lon, Timestamp: time.Now().Unix()}, jwt.MapClaims{"sub": "driver-1"})
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}

	assert.Equal(t, map[string]string{"bus-1": "UNSCHEDULED", "bus-2": "SCHEDULED"}, feedScheduleRelationships(t, tracker))
}

// TestFeed_SeededFrequencyBasedTripIsUnscheduled: a vehicle seeded at startup
// is not placed on its trip until it reports again, but the feed still names
// its trip right in the meantime.
func TestFeed_SeededFrequencyBasedTripIsUnscheduled(t *testing.T) {
	ix := ridertest.FrequencyFixtureIndex(t)
	tracker := trackingtest.NewPlacingTracker(t, ix)
	pos := ridertest.MustTrip(t, ix, "T1").Shape.PointAt(250)
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", TripID: "T1", StartDate: "20260902",
		Latitude: pos.Lat, Longitude: pos.Lon, Timestamp: time.Now().Unix()})

	assert.Equal(t, map[string]string{"bus-1": "UNSCHEDULED"}, feedScheduleRelationships(t, tracker))
}
