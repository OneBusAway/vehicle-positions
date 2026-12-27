package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/feeds/feedstest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
)

type staticEstimates []rider.TripEstimate

func (s staticEstimates) Estimates(_ time.Time) []rider.TripEstimate { return s }

func TestHandleGetFeed_SourceFilter(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})
	h := feeds.HandleGetFeed(tracker, staticEstimates{feedstest.SampleEstimate()})

	count := func(source string) (int, int) {
		url := "/gtfs-rt/vehicle-positions?format=json"
		if source != "" {
			url += "&source=" + source
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		if w.Code != http.StatusOK {
			return -1, w.Code
		}
		var feed gtfsrt.FeedMessage
		require.NoError(t, protojson.Unmarshal(w.Body.Bytes(), &feed))
		return len(feed.Entity), w.Code
	}
	n, _ := count("")
	assert.Equal(t, 2, n)
	n, _ = count("all")
	assert.Equal(t, 2, n)
	n, _ = count("driver")
	assert.Equal(t, 1, n)
	n, _ = count("rider")
	assert.Equal(t, 1, n)
	_, code := count("bogus")
	assert.Equal(t, http.StatusBadRequest, code)

	// nil estimate source behaves like the old feed.
	w := httptest.NewRecorder()
	feeds.HandleGetFeed(tracker, RiderOff{}).ServeHTTP(w, httptest.NewRequest("GET", "/gtfs-rt/vehicle-positions?source=rider&format=json", nil))
	var feed gtfsrt.FeedMessage
	require.NoError(t, protojson.Unmarshal(w.Body.Bytes(), &feed))
	assert.Empty(t, feed.Entity)
}

func TestHandleGetFeed_FiltersExactRouteForBothSources(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	for id, routeID := range map[string]string{"driver-r2": "R2", "driver-r2-alt": "R2-alt", "driver-unassigned": ""} {
		tracker.Update(&model.LocationReport{VehicleID: id, RouteID: routeID, Latitude: 47.6, Longitude: -122.33, Timestamp: time.Now().Unix()})
	}
	riderEstimate := feedstest.SampleEstimate()
	riderEstimate.RouteID = "R2"
	otherEstimate := riderEstimate
	otherEstimate.RouteID = "R2-alt"
	otherEstimate.Key.TripID = "other-rider-trip"
	h := feeds.HandleGetFeed(tracker, staticEstimates{riderEstimate, otherEstimate})
	const base = "/gtfs-rt/vehicle-positions"
	selected := apitest.FetchFeed(t, h, base+"?route_id=R2")
	require.Len(t, selected.GetEntity(), 2)
	for _, vehicle := range selected.GetEntity() {
		assert.Equal(t, "R2", vehicle.GetVehicle().GetTrip().GetRouteId())
	}
	assert.Empty(t, apitest.FetchFeed(t, h, base+"?route_id=R").GetEntity())
	assert.Len(t, apitest.FetchFeed(t, h, base+"?route_id=R2&source=rider").GetEntity(), 1)
	assert.Len(t, apitest.FetchFeed(t, h, base).GetEntity(), 5, "filtered requests do not change unfiltered results")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, base+"?route_id="+strings.Repeat("x", model.MaxTripFieldLength+1), nil))
	assert.Equal(t, http.StatusBadRequest, w.Code)
}
