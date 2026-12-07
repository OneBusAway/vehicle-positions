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
	"google.golang.org/protobuf/proto"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
)

// TestTripUpdates_RiderVehiclesExcluded: with rider mode on, a rider-derived
// trip is in the positions feed and never in the trip updates feed, served
// from the production mux.
func TestTripUpdates_RiderVehiclesExcluded(t *testing.T) {
	ix := ridertest.LoadFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	now := time.Now()
	startDate := ix.ServiceDate(now)

	thresholds := rider.DefaultThresholds()
	thresholds.ScheduleEarly, thresholds.ScheduleLate = 24*time.Hour, 24*time.Hour
	agg := rider.NewAggregator(thresholds, ix.Timezone())
	tracker := trackingtest.NewPlacingTracker(t, ix)
	trusted := api.TrustedSources{Feed: rider.NewTrustedFeed(nil, nil, defaultTrustedMaxAge), Tracker: tracker}
	riderSvc := api.NewRiderService(apitest.NewFakeRiderStore(), agg, func() *rider.Index { return ix }, trusted, authtest.TestSecret, defaultRiderJWTTTL, false)
	t.Cleanup(riderSvc.Stop)

	const rideID = "tu-ride"
	agg.Add(rider.NewSession(rideID, "tu-rider", rider.TripKey{TripID: t1.ID, StartDate: startDate}, t1, rider.TierTrusted, now))
	var points []rider.Point
	for i := range 6 {
		along := float64(i) * 50
		points = append(points, rider.Point{Pos: t1.Shape.PointAt(along), Accuracy: 5, Speed: 10,
			Bearing: t1.Shape.BearingAt(along), Timestamp: now.Add(-time.Duration(5-i) * 5 * time.Second)})
	}
	res, err := agg.ApplyBatch(rideID, points, func(key rider.TripKey) (rider.TrustedVehicle, bool) {
		return trusted.Lookup(key, now)
	}, now)
	require.NoError(t, err)
	require.True(t, res.Published, "the rider's trip must be in the positions feed: %+v", res.Summary)

	mux := newMux(&admintest.NoopStore{}, tracker, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(), nil, nil, false, false, "", riderSvc, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	positions := apitest.FetchFeed(t, mux, "/gtfs-rt/vehicle-positions")
	require.Len(t, positions.GetEntity(), 1)
	require.Equal(t, "rider:T1:"+startDate, positions.GetEntity()[0].GetId())

	assert.Empty(t, apitest.FetchFeed(t, mux, "/gtfs-rt/trip-updates").GetEntity())
}

// TestTripUpdates_JSONMatchesProtobuf: ?format=json is the same feed as the
// protobuf, protojson-encoded, as on the positions feed.
func TestTripUpdates_JSONMatchesProtobuf(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	tracker := trackingtest.NewPlacingTracker(t, ix)
	require.True(t, tracker.UpdateAuthorized(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 13, 30)), time.Now()))
	handler := feeds.HandleGetTripUpdates(tracker)

	fromProtobuf := apitest.FetchFeed(t, handler, "/gtfs-rt/trip-updates")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/gtfs-rt/trip-updates?format=json", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	var fromJSON gtfsrt.FeedMessage
	require.NoError(t, protojson.Unmarshal(w.Body.Bytes(), &fromJSON))

	require.Len(t, fromProtobuf.GetEntity(), 1)
	// The two were built a moment apart, so their headers may be a second
	// apart; everything else is the same feed.
	fromJSON.Header.Timestamp = fromProtobuf.Header.Timestamp
	assert.True(t, proto.Equal(fromProtobuf, &fromJSON), "protobuf %v\njson %v", fromProtobuf, &fromJSON)
}

// TestTripUpdates_ArrivalTimeAtAStopWithADwell: at a stop the timetable holds
// the vehicle at, the arrival time is the stop's arrival plus the delay, not
// its departure.
func TestTripUpdates_ArrivalTimeAtAStopWithADwell(t *testing.T) {
	ix := ridertest.DwellFixtureIndex(t)
	t7 := ridertest.MustTrip(t, ix, "T7")
	day := trackingtest.DeviationDayStart(t, ix)
	tracker := trackingtest.NewPlacingTracker(t, ix)

	// Halfway from ST1 (12:00) to ST2, where T7 is due at 12:05 and leaves at
	// 12:07, the timetable has it at 12:02:30.
	require.True(t, tracker.UpdateAuthorized(trackingtest.DeviationReport(t7, "bus-1", trackingtest.DeviationServiceDate, 250, trackingtest.Clock(day, 12, 3, 30)), time.Now()))
	tu := apitest.TripUpdatesOf(t, tracker)["bus-1"]
	require.NotNil(t, tu)
	assert.Equal(t, int32(60), tu.GetDelay())
	require.Len(t, tu.GetStopTimeUpdate(), 1)
	stu := tu.GetStopTimeUpdate()[0]
	assert.Equal(t, "ST2", stu.GetStopId())
	assert.Equal(t, trackingtest.Clock(day, 12, 6, 0).Unix(), stu.GetArrival().GetTime())
}
