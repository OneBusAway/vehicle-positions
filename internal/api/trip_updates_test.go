package api

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// positionsOf is the positions feed tracker publishes, by entity id.
func positionsOf(t *testing.T, tracker *tracking.Tracker) map[string]*gtfsrt.VehiclePosition {
	t.Helper()
	got := make(map[string]*gtfsrt.VehiclePosition)
	for _, e := range apitest.FetchFeed(t, feeds.HandleGetFeed(tracker, RiderOff{}), "/gtfs-rt/vehicle-positions").GetEntity() {
		got[e.GetId()] = e.GetVehicle()
	}
	return got
}

// TestTripUpdates_MeasuredDelay: a late vehicle's delay is positive and an
// early one's negative, in whole seconds, on the trip update and on its one
// stop_time_update, the next stop the positions feed names, whose arrival time
// is the stop's in the timetable plus the delay. Everything that identifies
// the trip and the vehicle is what the positions feed says, since that is how
// the Java OneBusAway server pairs the two (E047).
func TestTripUpdates_MeasuredDelay(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	tracker := trackingtest.NewPlacingTracker(t, ix)

	// Halfway from ST2 (12:05) to ST3 (12:10) the timetable has T6 at 12:07:30.
	late := trackingtest.DeviationReport(t6, "late", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 13, 30))
	late.RouteID, late.VehicleLabel = "R1", "Bus 7"
	// Keep the early case on a different run so both delays go to distinct trip instances.
	earlyDay := day.AddDate(0, 0, 1)
	early := trackingtest.DeviationReport(t6, "early", earlyDay.Format("20060102"), 750.5, trackingtest.Clock(earlyDay, 12, 5, 30))
	for _, loc := range []*model.LocationReport{late, early} {
		require.True(t, tracker.UpdateAuthorized(loc, time.Now()))
	}

	updates := apitest.TripUpdatesOf(t, tracker)
	positions := positionsOf(t, tracker)
	require.Len(t, updates, 2)

	for vehicleID, want := range map[string]struct {
		delay   int32
		arrival time.Time
	}{
		"late":  {360, trackingtest.Clock(day, 12, 16, 0)},
		"early": {-120, trackingtest.Clock(earlyDay, 12, 8, 0)},
	} {
		tu, vp := updates[vehicleID], positions[vehicleID]
		require.NotNil(t, tu, vehicleID)
		require.NotNil(t, vp, vehicleID)

		assert.Equal(t, want.delay, tu.GetDelay(), vehicleID)
		require.Len(t, tu.GetStopTimeUpdate(), 1, vehicleID)
		stu := tu.GetStopTimeUpdate()[0]
		assert.Equal(t, "ST3", stu.GetStopId(), vehicleID)
		assert.Equal(t, uint32(3), stu.GetStopSequence(), vehicleID)
		assert.Equal(t, want.delay, stu.GetArrival().GetDelay(), vehicleID)
		assert.Equal(t, want.arrival.Unix(), stu.GetArrival().GetTime(), vehicleID)
		// Set, not left to its default, or the validator warns W009.
		require.NotNil(t, stu.ScheduleRelationship, vehicleID)
		assert.Equal(t, gtfsrt.TripUpdate_StopTimeUpdate_SCHEDULED, stu.GetScheduleRelationship(), vehicleID)
		assert.Equal(t, vp.GetStopId(), stu.GetStopId(), "%s: the next stop is the one the positions feed names", vehicleID)
		assert.Equal(t, vp.GetCurrentStopSequence(), stu.GetStopSequence(), vehicleID)

		assert.True(t, proto.Equal(vp.GetVehicle(), tu.GetVehicle()),
			"%s: vehicle %v must match the positions feed's %v", vehicleID, tu.GetVehicle(), vp.GetVehicle())
		assert.True(t, proto.Equal(vp.GetTrip(), tu.GetTrip()),
			"%s: trip %v must match the positions feed's %v", vehicleID, tu.GetTrip(), vp.GetTrip())
		assert.Equal(t, vp.GetTimestamp(), tu.GetTimestamp(), vehicleID)
	}

	trip := updates["late"].GetTrip()
	assert.Equal(t, "T6", trip.GetTripId())
	assert.Equal(t, "R1", trip.GetRouteId())
	assert.Equal(t, trackingtest.DeviationServiceDate, trip.GetStartDate())
	assert.Equal(t, gtfsrt.TripDescriptor_SCHEDULED, trip.GetScheduleRelationship())
	assert.Equal(t, "late", updates["late"].GetVehicle().GetId())
	assert.Equal(t, "Bus 7", updates["late"].GetVehicle().GetLabel())
	assert.Equal(t, uint64(late.Timestamp), updates["late"].GetTimestamp())
}

func TestTripUpdates_UsesResolvedServiceDateForTimetabledRuns(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	trip := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	tracker := trackingtest.NewPlacingTracker(t, ix)
	start := trackingtest.Clock(day, 12, 0, 0)
	old := trackingtest.DeviationReport(trip, "dated", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 9, 0))
	newer := trackingtest.DeviationReport(trip, "undated", "", 750.5, trackingtest.Clock(day, 12, 10, 0))
	old.TripStartedAt, newer.TripStartedAt = start, start
	for _, loc := range []*model.LocationReport{old, newer} {
		require.True(t, tracker.UpdateAuthorized(loc, time.Now()))
	}

	positions := positionsOf(t, tracker)
	require.Len(t, positions, 2)
	updates := apitest.TripUpdatesOf(t, tracker)
	require.Len(t, updates, 1, "both measurements are for the same run")
	winner := updates["undated"]
	require.NotNil(t, winner)
	assert.Equal(t, trackingtest.DeviationServiceDate, winner.GetTrip().GetStartDate())
	assert.True(t, proto.Equal(winner.GetTrip(), positions["undated"].GetTrip()))
	_, missing := tracker.ResolveTrip(trip.ID, "20260903")
	assert.Zero(t, missing, "an undated driver report must not cover a different day")
}

// TestTripUpdates_ExcludedThroughTheTracker: the cases the proposal leaves out,
// each sent as a report through the accepted-report path. Every one is in the
// positions feed and none is in the trip updates feed.
func TestTripUpdates_ExcludedThroughTheTracker(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	headwayIx := ridertest.FrequencyFixtureIndex(t)
	untimedIx := ridertest.UntimedFixtureIndex(t)

	routeOnly := trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 13, 30))
	routeOnly.TripID, routeOnly.RouteID = "", "R1"
	headwayPos := ridertest.MustTrip(t, headwayIx, "T1").Shape.PointAt(750.5)

	tests := []struct {
		name string
		ix   *rider.Index
		loc  *model.LocationReport
	}{
		{"a trip in frequencies.txt", headwayIx, &model.LocationReport{VehicleID: "bus-1", TripID: "T1", StartDate: trackingtest.DeviationServiceDate,
			Latitude: headwayPos.Lat, Longitude: headwayPos.Lon, Timestamp: trackingtest.Clock(day, 12, 13, 30).Unix()}},
		{"route only", ix, routeOnly},
		{"not yet left the first stop", ix, trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 0, trackingtest.Clock(day, 12, 2, 0))},
		{"a start_date the trip does not run on", ix, trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationSaturday, 750.5, trackingtest.Clock(day, 12, 13, 30))},
		{"over 90 minutes late", ix, trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 13, 37, 31))},
		{"over 90 minutes early", ix, trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 10, 37, 29))},
		// Just past ST1, which TE leaves at 12:00, where an untimed ST2 at
		// midnight would put the vehicle under an hour late.
		{"a stop with no time and no timed stop after it", untimedIx,
			trackingtest.DeviationReport(ridertest.MustTrip(t, untimedIx, "TE"), "bus-1", trackingtest.DeviationServiceDate, 40, trackingtest.Clock(day, 12, 0, 30))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := trackingtest.NewPlacingTracker(t, tc.ix)
			require.True(t, tracker.UpdateAuthorized(tc.loc, time.Now()))
			require.Contains(t, positionsOf(t, tracker), "bus-1")
			assert.Empty(t, apitest.TripUpdatesOf(t, tracker))
		})
	}

	t.Run("restored at startup", func(t *testing.T) {
		tracker := trackingtest.NewPlacingTracker(t, ix)
		tracker.Update(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 13, 30)))
		require.Contains(t, positionsOf(t, tracker), "bus-1")
		assert.Empty(t, apitest.TripUpdatesOf(t, tracker), "a vehicle restored at startup is measured by its next report")
	})
}

// TestTripUpdates_TimestampCappedLikeThePositionsFeed: a report from a phone
// whose clock runs ahead is capped at the same 60 s past the feed's own time
// (E050), and the header is never older than an entity (E012).
func TestTripUpdates_TimestampCappedLikeThePositionsFeed(t *testing.T) {
	ix, startDate := nowFixtureIndex(t, time.Now())
	tracker := trackingtest.NewPlacingTracker(t, ix)
	ahead := time.Now().Add(4 * time.Minute)
	require.True(t, tracker.UpdateAuthorized(trackingtest.DeviationReport(ridertest.MustTrip(t, ix, "TB"), "bus-1", startDate, 100, ahead), time.Now()))

	before := uint64(time.Now().Unix())
	feed := apitest.FetchFeed(t, feeds.HandleGetTripUpdates(tracker), "/gtfs-rt/trip-updates")
	after := uint64(time.Now().Unix())
	require.Len(t, feed.GetEntity(), 1)
	ts := feed.GetEntity()[0].GetTripUpdate().GetTimestamp()
	assert.GreaterOrEqual(t, ts, before+60)
	assert.LessOrEqual(t, ts, after+60)
	assert.GreaterOrEqual(t, feed.GetHeader().GetTimestamp(), ts, "E012")
	assert.Equal(t, positionsOf(t, tracker)["bus-1"].GetTimestamp(), ts)

	assert.Equal(t, "2.0", feed.GetHeader().GetGtfsRealtimeVersion())
	assert.Equal(t, gtfsrt.FeedHeader_FULL_DATASET, feed.GetHeader().GetIncrementality())
}

// TestTripUpdates_StaleVehicleDropsOut: a vehicle that has not reported within
// the staleness threshold leaves the trip updates feed, as it leaves the
// positions feed, though its last delay was known.
func TestTripUpdates_StaleVehicleDropsOut(t *testing.T) {
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	day := trackingtest.DeviationDayStart(t, ix)
	tracker := trackingtest.NewPlacingTracker(t, ix)
	require.True(t, tracker.UpdateAuthorized(trackingtest.DeviationReport(t6, "bus-1", trackingtest.DeviationServiceDate, 750.5, trackingtest.Clock(day, 12, 13, 30)), time.Now()))
	require.Len(t, apitest.TripUpdatesOf(t, tracker), 1)

	tracker.SetClock(func() time.Time { return time.Now().Add(10 * time.Minute) })

	assert.Empty(t, apitest.TripUpdatesOf(t, tracker))
	assert.Empty(t, positionsOf(t, tracker))
}

// TestTripUpdates_ThroughThePostedReport: the delay reaches the feed from a
// report sent to POST /api/v1/locations, the path a driver's phone takes, as
// the same figure the live map reads. A phone that sends another day's
// start_date, which the trip runs on as well, would have the vehicle days off
// its timetable, so neither says how late it is.
func TestTripUpdates_ThroughThePostedReport(t *testing.T) {
	now := time.Now()
	ix, startDate := nowFixtureIndex(t, now)
	run, err := time.Parse("20060102", startDate)
	require.NoError(t, err)
	// TB left ST1 two to three minutes ago, and is timetabled to be 100 m on
	// a minute after that.
	pos := ridertest.MustTrip(t, ix, "TB").Shape.PointAt(100)

	tests := []struct {
		name      string
		startDate string
		measured  bool
	}{
		{"the run's own start_date", startDate, true},
		{"a week-old start_date", run.AddDate(0, 0, -7).Format("20060102"), false},
		{"the next day's start_date", run.AddDate(0, 0, 1).Format("20060102"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := trackingtest.NewPlacingTracker(t, ix)
			rl := auth.NewVehicleRateLimiter()
			t.Cleanup(rl.Stop)
			post := HandlePostLocation(&apitest.MockStore{}, tracker, rl)
			w := postLocationWithClaims(post, model.LocationReport{VehicleID: "bus-1", TripID: "TB", StartDate: tc.startDate,
				Latitude: pos.Lat, Longitude: pos.Lon, Timestamp: now.Unix()}, jwt.MapClaims{"sub": "driver-1"})
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			require.Contains(t, positionsOf(t, tracker), "bus-1")

			live := string(liveEntries(t, tracker)["bus-1"]["schedule_deviation_s"])
			updates := apitest.TripUpdatesOf(t, tracker)
			if !tc.measured {
				assert.Empty(t, updates)
				assert.Equal(t, "null", live)
				return
			}
			require.Contains(t, updates, "bus-1")
			delay := updates["bus-1"].GetDelay()
			assert.Positive(t, delay)
			assert.Equal(t, strconv.Itoa(int(delay)), live)
		})
	}
}

// TestTripUpdates_UntimedStop: at a stop whose times stop_times.txt leaves
// blank, the stop_time_update still names the stop the positions feed names,
// and its arrival time is the time the GTFS parser filled in plus the delay.
// A delay alone there would have nothing to be added to (E046).
func TestTripUpdates_UntimedStop(t *testing.T) {
	ix := ridertest.UntimedFixtureIndex(t)
	tb := ridertest.MustTrip(t, ix, "TB")
	day := trackingtest.DeviationDayStart(t, ix)
	tracker := trackingtest.NewPlacingTracker(t, ix)

	// The parser puts ST2, 500 m of TB's 1001 from ST1 (12:00) to ST3
	// (12:10), at 12:04:59.7. Halfway to it, 250 m along, the timetable has
	// TB at 12:02:29.85. Use separate service dates for the two reports.
	otherDay := day.AddDate(0, 0, 1)
	for _, loc := range []*model.LocationReport{
		trackingtest.DeviationReport(tb, "heading", trackingtest.DeviationServiceDate, 250, trackingtest.Clock(day, 12, 4, 0)),
		trackingtest.DeviationReport(tb, "at", otherDay.Format("20060102"), 500, trackingtest.Clock(otherDay, 12, 6, 0)),
	} {
		require.True(t, tracker.UpdateAuthorized(loc, time.Now()))
	}

	updates := apitest.TripUpdatesOf(t, tracker)
	positions := positionsOf(t, tracker)
	for vehicleID, want := range map[string]struct {
		delay   int32
		arrival time.Time
		status  gtfsrt.VehiclePosition_VehicleStopStatus
	}{
		"heading": {90, trackingtest.Clock(day, 12, 6, 30), gtfsrt.VehiclePosition_IN_TRANSIT_TO},
		"at":      {60, trackingtest.Clock(otherDay, 12, 6, 0), gtfsrt.VehiclePosition_STOPPED_AT},
	} {
		tu, vp := updates[vehicleID], positions[vehicleID]
		require.NotNil(t, tu, vehicleID)
		require.NotNil(t, vp, vehicleID)
		require.Equal(t, want.status, vp.GetCurrentStatus(), vehicleID)
		assert.Equal(t, want.delay, tu.GetDelay(), vehicleID)
		require.Len(t, tu.GetStopTimeUpdate(), 1, vehicleID)
		stu := tu.GetStopTimeUpdate()[0]
		assert.Equal(t, "ST2", stu.GetStopId(), vehicleID)
		assert.Equal(t, uint32(2), stu.GetStopSequence(), vehicleID)
		assert.Equal(t, vp.GetStopId(), stu.GetStopId(), vehicleID)
		assert.Equal(t, want.delay, stu.GetArrival().GetDelay(), vehicleID)
		assert.Equal(t, want.arrival.Unix(), stu.GetArrival().GetTime(), vehicleID)
	}
}

// nowFixtureIndex is an index over apitest.NowFixture's feed, and TB's start_date.
func nowFixtureIndex(t *testing.T, now time.Time) (*rider.Index, string) {
	t.Helper()
	feed, startDate := apitest.NowFixture(t, now)
	ix, err := rider.IndexFromBytes(feed, "now", now)
	require.NoError(t, err)
	return ix, startDate
}

// TestFeeds_OnlyFormatJSONIsJSON: both feeds answer through internal/feeds'
// writeFeed, which takes only the exact string json; any other format is the
// protobuf feed.
func TestFeeds_OnlyFormatJSONIsJSON(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	for path, handler := range map[string]http.Handler{
		"/gtfs-rt/vehicle-positions": feeds.HandleGetFeed(tracker, RiderOff{}),
		"/gtfs-rt/trip-updates":      feeds.HandleGetTripUpdates(tracker),
	} {
		apitest.FetchFeed(t, handler, path+"?format=xml")
		apitest.FetchFeed(t, handler, path+"?format=JSON")
	}
}
