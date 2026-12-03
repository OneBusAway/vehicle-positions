package api

import (
	"net/http"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/feeds/feedstest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestPostLocation_DriverStopFieldsReachFeed(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	tracker := trackingtest.NewPlacingTracker(t, ix)
	rl := auth.NewVehicleRateLimiter()
	t.Cleanup(rl.Stop)
	post := HandlePostLocation(&apitest.MockStore{}, tracker, rl)

	now := time.Now().Unix()
	report := func(loc model.LocationReport, pos rider.LatLon) {
		t.Helper()
		loc.Latitude, loc.Longitude, loc.Timestamp = pos.Lat, pos.Lon, now
		w := postLocationWithClaims(post, loc, jwt.MapClaims{"sub": "driver-" + loc.VehicleID})
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	report(model.LocationReport{VehicleID: "moving", TripID: "T1", RouteID: "R1", StartDate: "20260902"}, t1.Shape.PointAt(250))
	report(model.LocationReport{VehicleID: "at-stop", TripID: "T1", RouteID: "R1", StartDate: "20260902"}, t1.Shape.PointAt(505))
	report(model.LocationReport{VehicleID: "detour", TripID: "T1", RouteID: "R1", StartDate: "20260902"},
		rider.OffsetMetres(t1.Shape.PointAt(250), 0, 300))
	report(model.LocationReport{VehicleID: "route-only", RouteID: "R1"}, t1.Shape.PointAt(250))

	w := getFeed(feeds.HandleGetFeed(tracker, RiderOff{}), "")
	require.Equal(t, http.StatusOK, w.Code)
	var feed gtfsrt.FeedMessage
	require.NoError(t, proto.Unmarshal(w.Body.Bytes(), &feed))
	assert.Empty(t, feedstest.ValidateFeedCompliance(t, &feed))

	byID := make(map[string]*gtfsrt.VehiclePosition)
	for _, e := range feed.GetEntity() {
		byID[e.GetId()] = e.GetVehicle()
	}
	require.Len(t, byID, 4)

	moving := byID["moving"]
	assert.Equal(t, "ST2", moving.GetStopId())
	assert.Equal(t, uint32(2), moving.GetCurrentStopSequence())
	assert.Equal(t, gtfsrt.VehiclePosition_IN_TRANSIT_TO.Enum(), moving.CurrentStatus)

	atStop := byID["at-stop"]
	assert.Equal(t, "ST2", atStop.GetStopId())
	assert.Equal(t, uint32(2), atStop.GetCurrentStopSequence())
	assert.Equal(t, gtfsrt.VehiclePosition_STOPPED_AT.Enum(), atStop.CurrentStatus)

	for _, id := range []string{"detour", "route-only"} {
		vp := byID[id]
		assert.Nil(t, vp.StopId, id)
		assert.Nil(t, vp.CurrentStopSequence, id)
		assert.Nil(t, vp.CurrentStatus, "%s: unset, not the proto default IN_TRANSIT_TO", id)
	}
}
