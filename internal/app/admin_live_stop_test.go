package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/OneBusAway/vehicle-positions/internal/tracking/trackingtest"
)

// liveStopTracker holds four vehicles placed as accepted reports place them:
// at ST2 on T6, heading to it 250 m back, with no trip and so no stop, and at
// a first stop whose GTFS stop_sequence is 0. No trip in the fixture numbers
// a stop 0, so that one is placed on a copy of the feed whose T1 does.
func liveStopTracker(t *testing.T) *tracking.Tracker {
	t.Helper()
	ix := ridertest.LocatorFixtureIndex(t)
	t6 := ridertest.MustTrip(t, ix, "T6")
	tracker := trackingtest.NewPlacingTracker(t, ix)
	report := func(id, tripID string, pos rider.LatLon) {
		startDate := ""
		if tripID != "" {
			startDate = "20260902"
		}
		loc := &model.LocationReport{VehicleID: id, TripID: tripID, StartDate: startDate,
			Latitude: pos.Lat, Longitude: pos.Lon, Timestamp: time.Now().Unix()}
		require.True(t, tracker.UpdateAuthorized(loc, time.Now()))
	}
	report("at-stop", "T6", t6.Shape.PointAt(500))
	report("in-transit", "T6", t6.Shape.PointAt(250))
	report("no-stop", "", rider.LatLon{Lat: 47.7, Lon: -122.33})

	zeroFirst := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name != "stop_times.txt" {
			return body
		}
		return []byte(strings.Replace(string(body), "T1,08:00:00,08:00:00,ST1,1,", "T1,08:00:00,08:00:00,ST1,0,", 1))
	})
	tracker.SetTripLocator(tracking.NewTripLocator(func() *rider.Index { return zeroFirst }, rider.DefaultThresholds().MaxShapeDistance))
	report("first-stop", "T1", ridertest.MustTrip(t, zeroFirst, "T1").Shape.PointAt(0))
	return tracker
}

// liveEntries serves the admin live view from tracker and returns each
// vehicle's entry as raw JSON fields, by vehicle id.
func liveEntries(t *testing.T, tracker *tracking.Tracker) map[string]map[string]json.RawMessage {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	w := httptest.NewRecorder()
	handleLiveVehicles(tracker, &fakeVehicleLister{}, &fakeActiveTrips{}).ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Vehicles []map[string]json.RawMessage `json:"vehicles"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	out := make(map[string]map[string]json.RawMessage, len(resp.Vehicles))
	for _, v := range resp.Vehicles {
		var id string
		require.NoError(t, json.Unmarshal(v["vehicle_id"], &id))
		out[id] = v
	}
	return out
}

func TestHandleLiveVehicles_Stop(t *testing.T) {
	entries := liveEntries(t, liveStopTracker(t))
	require.Len(t, entries, 4)

	tests := []struct {
		vehicle                  string
		stopID, sequence, status string
	}{
		{"at-stop", `"ST2"`, `2`, `"STOPPED_AT"`},
		{"in-transit", `"ST2"`, `2`, `"IN_TRANSIT_TO"`},
		{"first-stop", `"ST1"`, `0`, `"STOPPED_AT"`},
		// No stop is null, not "" and 0: a vehicle with no stop is not at
		// stop_sequence 0.
		{"no-stop", `null`, `null`, `null`},
	}
	for _, tc := range tests {
		t.Run(tc.vehicle, func(t *testing.T) {
			e := entries[tc.vehicle]
			for field, want := range map[string]string{"stop_id": tc.stopID, "stop_sequence": tc.sequence, "current_status": tc.status} {
				got, ok := e[field]
				if assert.True(t, ok, "%s is always present", field) {
					assert.JSONEq(t, want, string(got), field)
				}
			}
		})
	}
}

// The admin live view and the GTFS-RT feed name the same stop, sequence and
// status for each vehicle, read from the same tracker state.
func TestHandleLiveVehicles_StopAgreesWithFeed(t *testing.T) {
	tracker := liveStopTracker(t)
	entries := liveEntries(t, tracker)
	feed := feeds.BuildFeed(tracker.ActiveVehicles(), nil)
	require.Len(t, feed.Entity, len(entries))

	for _, e := range feed.Entity {
		vp := e.GetVehicle()
		entry, ok := entries[e.GetId()]
		require.True(t, ok, e.GetId())

		var stopID *string
		var sequence *uint32
		var status *string
		require.NoError(t, json.Unmarshal(entry["stop_id"], &stopID))
		require.NoError(t, json.Unmarshal(entry["stop_sequence"], &sequence))
		require.NoError(t, json.Unmarshal(entry["current_status"], &status))
		if vp.StopId == nil {
			assert.Nil(t, stopID, e.GetId())
			assert.Nil(t, sequence, e.GetId())
			assert.Nil(t, status, e.GetId())
			continue
		}
		if assert.NotNil(t, stopID, e.GetId()) && assert.NotNil(t, sequence, e.GetId()) && assert.NotNil(t, status, e.GetId()) {
			assert.Equal(t, vp.GetStopId(), *stopID, e.GetId())
			assert.Equal(t, vp.GetCurrentStopSequence(), *sequence, e.GetId())
			assert.Equal(t, vp.GetCurrentStatus().String(), *status, e.GetId())
		}
	}
}
