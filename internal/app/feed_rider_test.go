package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/feeds/feedstest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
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
	feeds.HandleGetFeed(tracker, riderOff{}).ServeHTTP(w, httptest.NewRequest("GET", "/gtfs-rt/vehicle-positions?source=rider&format=json", nil))
	var feed gtfsrt.FeedMessage
	require.NoError(t, protojson.Unmarshal(w.Body.Bytes(), &feed))
	assert.Empty(t, feed.Entity)
}
