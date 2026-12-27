package feeds

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
)

// TestTripUpdates_DelayIsRoundedToTheSecond: GTFS-RT counts a delay in whole
// seconds, rounded as the admin live answer rounds the same deviation, and the
// stop's arrival time is its time in the timetable plus that delay, to the
// second, even when the GTFS parser interpolated the stop's time to a fraction
// of one.
func TestTripUpdates_DelayIsRoundedToTheSecond(t *testing.T) {
	tests := []struct {
		deviation time.Duration
		want      int32
	}{
		{90*time.Second + 400*time.Millisecond, 90},
		{90*time.Second + 600*time.Millisecond, 91},
		{-(30*time.Second + 600*time.Millisecond), -31},
	}
	for _, tc := range tests {
		v := measuredVehicle("bus-1")
		v.ScheduleDeviation = &tc.deviation
		scheduled := v.ScheduledArrival.Add(300 * time.Millisecond)
		v.ScheduledArrival = &scheduled
		feed := buildTripUpdates([]*tracking.VehicleState{v}, nil)
		require.Len(t, feed.GetEntity(), 1)
		tu := feed.GetEntity()[0].GetTripUpdate()
		assert.Equal(t, tc.want, tu.GetDelay(), tc.deviation)
		arrival := tu.GetStopTimeUpdate()[0].GetArrival()
		assert.Equal(t, tc.want, arrival.GetDelay(), tc.deviation)
		assert.Equal(t, scheduled.Unix()+int64(tc.want), arrival.GetTime(), tc.deviation)
	}
}

// measuredVehicle is a driver vehicle on a timetabled trip, placed heading to
// its second stop, due there at 08:05 Pacific, two minutes late: one the trip
// updates feed publishes.
func measuredVehicle(vehicleID string) *tracking.VehicleState {
	scheduled := time.Date(2026, 9, 2, 15, 5, 0, 0, time.UTC)
	return &tracking.VehicleState{
		VehicleID: vehicleID, TripID: "T1", RouteID: "R1", StartDate: "20260902",
		Latitude: 47.6, Longitude: -122.33, Timestamp: time.Now().Unix(),
		StopID: "ST2", StopSequence: 2, ScheduleDeviation: trackingtest.Dur(2 * time.Minute), ScheduledArrival: &scheduled,
	}
}

// TestBuildTripUpdates_Excluded: a vehicle is published only with a trip_id
// on a timetabled trip, a measured delay and a stop, with its time in the
// timetable, to carry it. Without any one of them it stays out, rather than
// going out as on time.
func TestBuildTripUpdates_Excluded(t *testing.T) {
	tests := []struct {
		name string
		edit func(v *tracking.VehicleState)
	}{
		{"unknown deviation", func(v *tracking.VehicleState) { v.ScheduleDeviation = nil }},
		{"route only", func(v *tracking.VehicleState) { v.TripID = "" }},
		{"a trip in frequencies.txt", func(v *tracking.VehicleState) { v.FrequencyBased, v.StartTime = true, "12:00:00" }},
		{"no stop", func(v *tracking.VehicleState) { v.StopID, v.StopSequence = "", 0 }},
		{"no scheduled arrival", func(v *tracking.VehicleState) { v.ScheduledArrival = nil }},
		{"non-positive timestamp", func(v *tracking.VehicleState) { v.Timestamp = 0 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			excluded := measuredVehicle("excluded")
			tc.edit(excluded)
			feed := buildTripUpdates([]*tracking.VehicleState{measuredVehicle("kept"), excluded}, nil)
			require.Len(t, feed.GetEntity(), 1)
			assert.Equal(t, "kept", feed.GetEntity()[0].GetId())
		})
	}
}

// TestTripUpdates_PredictedArrivals: a vehicle with predicted arrivals has a
// stop_time_update for each, in order, with its own delay and time. The
// trip's delay is still the one measured.
func TestTripUpdates_PredictedArrivals(t *testing.T) {
	v := measuredVehicle("bus-1")
	st2, st3 := *v.ScheduledArrival, v.ScheduledArrival.Add(5*time.Minute)
	v.PredictedArrivals = []tracking.PredictedArrival{
		{StopID: "ST2", StopSequence: 2, Time: st2.Add(2 * time.Minute), Delay: 2 * time.Minute},
		// The timetable's time for a stop between timepoints may be a
		// fraction of a second; the delay is rounded as the trip's is.
		{StopID: "ST3", StopSequence: 3, Time: st3.Add(155 * time.Second), Delay: 154*time.Second + 600*time.Millisecond},
	}

	feed := buildTripUpdates([]*tracking.VehicleState{v}, nil)

	require.Len(t, feed.GetEntity(), 1)
	tu := feed.GetEntity()[0].GetTripUpdate()
	assert.Equal(t, int32(120), tu.GetDelay())
	scheduled := gtfsrt.TripUpdate_StopTimeUpdate_SCHEDULED.Enum()
	want := []*gtfsrt.TripUpdate_StopTimeUpdate{
		{StopSequence: proto.Uint32(2), StopId: proto.String("ST2"), ScheduleRelationship: scheduled,
			Arrival: &gtfsrt.TripUpdate_StopTimeEvent{Delay: proto.Int32(120), Time: proto.Int64(st2.Unix() + 120)}},
		{StopSequence: proto.Uint32(3), StopId: proto.String("ST3"), ScheduleRelationship: scheduled,
			Arrival: &gtfsrt.TripUpdate_StopTimeEvent{Delay: proto.Int32(155), Time: proto.Int64(st3.Unix() + 155)}},
	}
	require.Len(t, tu.GetStopTimeUpdate(), len(want))
	for i := range want {
		assert.True(t, proto.Equal(want[i], tu.GetStopTimeUpdate()[i]), "update %d: %v", i, tu.GetStopTimeUpdate()[i])
	}
}

// TestTripUpdates_WithoutPredictionsOneUpdate: with no predicted arrivals,
// nil or none, a vehicle has the single update it had before there were any:
// the stop the positions feed names, at its scheduled arrival plus the delay.
func TestTripUpdates_WithoutPredictionsOneUpdate(t *testing.T) {
	for _, arrivals := range [][]tracking.PredictedArrival{nil, {}} {
		v := measuredVehicle("bus-1")
		v.PredictedArrivals = arrivals

		feed := buildTripUpdates([]*tracking.VehicleState{v}, nil)

		require.Len(t, feed.GetEntity(), 1)
		want := &gtfsrt.TripUpdate_StopTimeUpdate{
			StopSequence: proto.Uint32(2), StopId: proto.String("ST2"),
			ScheduleRelationship: gtfsrt.TripUpdate_StopTimeUpdate_SCHEDULED.Enum(),
			Arrival:              &gtfsrt.TripUpdate_StopTimeEvent{Delay: proto.Int32(120), Time: proto.Int64(v.ScheduledArrival.Unix() + 120)},
		}
		updates := feed.GetEntity()[0].GetTripUpdate().GetStopTimeUpdate()
		require.Len(t, updates, 1)
		assert.True(t, proto.Equal(want, updates[0]), "%v", updates[0])
	}
}

// benchFleet is the load test's 200 vehicles (docs/load-test.md), each with
// arrivals predicted at stops stops ahead, or none.
func benchFleet(stops int) []*tracking.VehicleState {
	fleet := make([]*tracking.VehicleState, 0, 200)
	for i := range 200 {
		v := measuredVehicle(fmt.Sprintf("bus-%d", i))
		v.TripID = fmt.Sprintf("trip-%d", i)
		for s := range stops {
			at := v.ScheduledArrival.Add(time.Duration(s)*2*time.Minute + 90*time.Second)
			v.PredictedArrivals = append(v.PredictedArrivals, tracking.PredictedArrival{StopID: fmt.Sprintf("S%d", s), StopSequence: s + 2, Time: at, Delay: 90 * time.Second})
		}
		fleet = append(fleet, v)
	}
	return fleet
}

// The trip updates feed for 200 vehicles, as built for each fetch: with one
// update each, as with predictions off, and with 30 stops ahead of each.
func BenchmarkBuildTripUpdates(b *testing.B) {
	for _, stops := range []int{0, 30} {
		fleet := benchFleet(stops)
		b.Run(fmt.Sprintf("stops ahead %d", stops), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				body, err := proto.Marshal(buildTripUpdates(fleet, nil))
				if err != nil {
					b.Fatal(err)
				}
				b.SetBytes(int64(len(body)))
			}
		})
	}
}

func TestTripUpdatesPublishesOnePredictionPerTripInstance(t *testing.T) {
	previous := measuredVehicle("previous-bus")
	replacement := measuredVehicle("replacement-bus")
	previous.Timestamp = replacement.Timestamp - 30
	replacement.ScheduleDeviation = trackingtest.Dur(4 * time.Minute)
	otherDate := measuredVehicle("other-date")
	otherDate.StartDate = "20260901"
	otherStartTime := measuredVehicle("other-start")
	otherStartTime.StartTime = "09:00:00"

	for _, vehicles := range [][]*tracking.VehicleState{
		{previous, replacement, otherDate, otherStartTime},
		{replacement, previous, otherDate, otherStartTime},
	} {
		feed := buildTripUpdates(vehicles, nil)
		require.Len(t, feed.GetEntity(), 3)
		updates := make(map[string]*gtfsrt.TripUpdate)
		for _, entity := range feed.GetEntity() {
			updates[entity.GetId()] = entity.GetTripUpdate()
		}
		assert.Equal(t, int32(240), updates["replacement-bus"].GetDelay())
		assert.Equal(t, "20260901", updates["other-date"].GetTrip().GetStartDate())
		assert.Equal(t, "09:00:00", updates["other-start"].GetTrip().GetStartTime())
	}
}

func TestTripUpdatesKeepsThePublishedExactFrequencyVehicle(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(_ string, body []byte) []byte { return body },
		ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT1,14:00:00,15:00:00,600,1\n"})
	trip := ridertest.MustTrip(t, ix, "T1")
	day := trackingtest.DeviationDayStart(t, ix)
	reportAt := trackingtest.Clock(day, 14, 18, 0)
	now := reportAt
	tracker := trackingtest.NewPlacingTracker(t, ix)
	tracker.SetClock(func() time.Time { return now })
	handler := HandleGetTripUpdates(tracker)

	update := func(bus, date string, timestamp time.Time) {
		t.Helper()
		report := trackingtest.DeviationReport(trip, bus, date, trip.StopTimes[1].AlongShape, timestamp)
		report.TripStartedAt = trackingtest.Clock(day, 14, 11, 0)
		require.True(t, tracker.UpdateAuthorized(report, now))
	}
	check := func(wantID string, delay int32) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/gtfs-rt/trip-updates", nil))
		require.Equal(t, http.StatusOK, w.Code)
		var feed gtfsrt.FeedMessage
		require.NoError(t, proto.Unmarshal(w.Body.Bytes(), &feed))
		require.Len(t, feed.GetEntity(), 1)
		assert.Equal(t, wantID, feed.GetEntity()[0].GetId())
		got := feed.GetEntity()[0].GetTripUpdate()
		assert.Equal(t, wantID, got.GetVehicle().GetId())
		assert.Equal(t, trackingtest.DeviationServiceDate, got.GetTrip().GetStartDate())
		assert.Equal(t, "14:10:00", got.GetTrip().GetStartTime())
		assert.Equal(t, delay, got.GetDelay())
	}

	update("dated", trackingtest.DeviationServiceDate, reportAt.Add(30*time.Second))
	now = now.Add(time.Second)
	update("undated", "", reportAt)
	check("undated", 180) // Latest server receipt wins despite the earlier phone timestamp.

	now = now.Add(time.Second)
	update("dated", trackingtest.DeviationServiceDate, reportAt.Add(time.Minute))
	check("undated", 180) // An eligible published vehicle is sticky across fetches.

	now = now.Add(5 * time.Minute).Add(-time.Second)
	check("dated", 240) // The previous winner is now stale, but its replacement is not.
}
