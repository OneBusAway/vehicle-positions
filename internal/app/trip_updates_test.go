package app

import (
	"cmp"
	"net/http"
	"net/http/httptest"
	"slices"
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
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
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

// tripUpdatesWith is the trip updates feed of a tracker placed with locator
// after reports, its entities in id order.
func tripUpdatesWith(t *testing.T, locator *tracking.TripLocator, reports []*model.LocationReport) *gtfsrt.FeedMessage {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.SetTripLocator(locator)
	for _, r := range reports {
		require.True(t, tracker.UpdateAuthorized(r, time.Now()))
	}
	feed := apitest.FetchFeed(t, feeds.HandleGetTripUpdates(tracker), "/gtfs-rt/trip-updates")
	slices.SortFunc(feed.Entity, func(a, b *gtfsrt.FeedEntity) int { return cmp.Compare(a.GetId(), b.GetId()) })
	return feed
}

// TestTripUpdates_ArrivalPredictions: with ARRIVAL_PREDICTIONS_ENABLED off the
// server places vehicles as it did before the setting existed, and the trip
// updates feed is the same bytes. On, the same reports give a stop_time_update
// for each stop ahead, the first of them the one the feed gives off; with
// nothing learned, each is the timetable plus the delay measured.
func TestTripUpdates_ArrivalPredictions(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	index := func() *rider.Index { return ix }
	maxShapeDistance := rider.DefaultThresholds().MaxShapeDistance
	otherDay := day.AddDate(0, 0, 1)
	reports := []*model.LocationReport{
		// Halfway from ST2 to ST3, a minute late.
		trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 8, 30)),
		// Halfway from ST1 to ST2 on a separate run, half a minute late.
		trackingtest.DeviationReport(t6, "bus-2", otherDay.Format("20060102"), 250, trackingtest.Clock(otherDay, 12, 3, 0)),
	}
	withSetting := func(setting string) *gtfsrt.FeedMessage {
		t.Setenv("ARRIVAL_PREDICTIONS_ENABLED", setting)
		learner := startArrivalLearning(&askedStore{}, index, maxShapeDistance)
		t.Cleanup(learner.Stop)
		return tripUpdatesWith(t, tripLocator(index, maxShapeDistance, learner.Predictor()), reports)
	}

	before := tripUpdatesWith(t, tracking.NewTripLocator(index, maxShapeDistance), reports)
	off := withSetting("")
	on := withSetting("true")

	require.Len(t, before.GetEntity(), 2)
	off.Header.Timestamp = before.Header.Timestamp
	deterministic := proto.MarshalOptions{Deterministic: true}
	beforeBytes, err := deterministic.Marshal(before)
	require.NoError(t, err)
	offBytes, err := deterministic.Marshal(off)
	require.NoError(t, err)
	assert.Equal(t, beforeBytes, offBytes, "off, the feed is the bytes it was")

	require.Len(t, on.GetEntity(), 2)
	cases := []struct {
		stops []string
		times []time.Time
		delay int32
	}{
		{[]string{"ST3", "RT2", "RT1"}, []time.Time{trackingtest.Clock(day, 12, 11, 0), trackingtest.Clock(day, 12, 16, 0), trackingtest.Clock(day, 12, 21, 0)}, 60},
		{[]string{"ST2", "ST3", "RT2", "RT1"}, []time.Time{trackingtest.Clock(otherDay, 12, 5, 30), trackingtest.Clock(otherDay, 12, 10, 30), trackingtest.Clock(otherDay, 12, 15, 30), trackingtest.Clock(otherDay, 12, 20, 30)}, 30},
	}
	for i, c := range cases {
		tu := on.GetEntity()[i].GetTripUpdate()
		assert.Equal(t, before.GetEntity()[i].GetTripUpdate().GetDelay(), tu.GetDelay(), "the trip's delay is the one measured")
		assert.True(t, proto.Equal(before.GetEntity()[i].GetTripUpdate().GetStopTimeUpdate()[0], tu.GetStopTimeUpdate()[0]),
			"the first stop ahead is the one the feed gives off: %v", tu.GetStopTimeUpdate()[0])
		var stops []string
		var times []time.Time
		for _, u := range tu.GetStopTimeUpdate() {
			stops = append(stops, u.GetStopId())
			times = append(times, time.Unix(u.GetArrival().GetTime(), 0))
			assert.Equal(t, c.delay, u.GetArrival().GetDelay())
		}
		assert.Equal(t, c.stops, stops)
		for j := range c.times {
			assert.True(t, c.times[j].Equal(times[j]), "%s at %v, not %v", stops[j], times[j], c.times[j])
		}
	}
}
