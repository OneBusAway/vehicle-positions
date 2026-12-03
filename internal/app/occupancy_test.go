package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

func stringptr(v string) *string {
	return &v
}

// occupancyStatusNames is every occupancy_status a report may carry, in the
// order GTFS-RT lists them. It is spelled out rather than derived from
// occupancyStatuses, so dropping or renaming a value there fails these tests.
var occupancyStatusNames = []string{
	"EMPTY",
	"MANY_SEATS_AVAILABLE",
	"FEW_SEATS_AVAILABLE",
	"STANDING_ROOM_ONLY",
	"CRUSHED_STANDING_ROOM_ONLY",
	"FULL",
	"NOT_ACCEPTING_PASSENGERS",
}

// savingStore authorizes every report and keeps a copy of the last one saved.
type savingStore struct {
	last *model.LocationReport
}

func (s *savingStore) AuthorizeLocation(_ context.Context, _ *model.LocationReport) error {
	return nil
}

func (s *savingStore) SaveLocation(_ context.Context, loc *model.LocationReport) error {
	saved := *loc
	s.last = &saved
	return nil
}

func TestHandlePostLocation_OccupancyStatus(t *testing.T) {
	const wantError = "occupancy_status must be one of EMPTY, MANY_SEATS_AVAILABLE, FEW_SEATS_AVAILABLE, " +
		"STANDING_ROOM_ONLY, CRUSHED_STANDING_ROOM_ONLY, FULL, NOT_ACCEPTING_PASSENGERS"

	type testCase struct {
		name       string
		occupancy  *string
		wantStatus int
	}
	tests := []testCase{{"absent", nil, http.StatusCreated}}
	for _, name := range occupancyStatusNames {
		tests = append(tests, testCase{name, stringptr(name), http.StatusCreated})
	}
	tests = append(tests,
		testCase{"empty string", stringptr(""), http.StatusBadRequest},
		testCase{"lowercase", stringptr("full"), http.StatusBadRequest},
		testCase{"surrounding space", stringptr("FULL "), http.StatusBadRequest},
		testCase{"unknown name", stringptr("HALF_FULL"), http.StatusBadRequest},
		// GTFS-RT values a driver cannot report: leaving the field out says
		// NO_DATA_AVAILABLE, and NOT_BOARDABLE is for a vehicle that never
		// takes passengers.
		testCase{"NO_DATA_AVAILABLE", stringptr("NO_DATA_AVAILABLE"), http.StatusBadRequest},
		testCase{"NOT_BOARDABLE", stringptr("NOT_BOARDABLE"), http.StatusBadRequest},
	)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := tracking.NewTracker(5 * time.Minute)
			t.Cleanup(tracker.Stop)
			limiter := auth.NewVehicleRateLimiter()
			t.Cleanup(limiter.Stop)
			store := &savingStore{}
			handler := handlePostLocation(store, tracker, limiter)

			loc := model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix(), OccupancyStatus: tc.occupancy}
			w := postLocationWithClaims(handler, loc, jwt.MapClaims{"sub": "driver-1"})
			require.Equal(t, tc.wantStatus, w.Code, w.Body.String())

			if tc.wantStatus != http.StatusCreated {
				var resp map[string]string
				require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
				assert.Equal(t, wantError, resp["error"])
				assert.Nil(t, store.last, "a rejected report is not stored")
				assert.Empty(t, tracker.ActiveVehicles(), "a rejected report does not reach the feed")
				return
			}

			require.NotNil(t, store.last)
			assert.Equal(t, tc.occupancy, store.last.OccupancyStatus, "the report is stored with what it said")
			active := tracker.ActiveVehicles()
			require.Len(t, active, 1)
			var want string
			if tc.occupancy != nil {
				want = *tc.occupancy
			}
			assert.Equal(t, want, active[0].OccupancyStatus)
		})
	}
}

// The report goes in as JSON the way the apps send it and comes out of the
// protobuf feed, so the key's spelling and the wire encoding are both pinned.
// EMPTY is the enum's zero value: it must be published, not taken for unset.
func TestOccupancyStatus_FeedFollowsLatestReport(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	limiter := auth.NewVehicleRateLimiter()
	t.Cleanup(limiter.Stop)
	post := handlePostLocation(&mockStore{}, tracker, limiter)
	feed := feeds.HandleGetFeed(tracker, riderOff{})

	report := func(body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, jwt.MapClaims{"sub": "driver-1"}))
		w := httptest.NewRecorder()
		post(w, req)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	published := func() *gtfsrt.VehiclePosition {
		t.Helper()
		w := getFeed(feed, "")
		require.Equal(t, http.StatusOK, w.Code)
		var msg gtfsrt.FeedMessage
		require.NoError(t, proto.Unmarshal(w.Body.Bytes(), &msg))
		require.Len(t, msg.Entity, 1)
		return msg.Entity[0].GetVehicle()
	}

	now := time.Now().Unix()
	report(fmt.Sprintf(`{"vehicle_id":"bus-1","latitude":1,"longitude":2,"timestamp":%d,"occupancy_status":"EMPTY"}`, now))
	assert.Equal(t, gtfsrt.VehiclePosition_EMPTY.Enum(), published().OccupancyStatus)

	report(fmt.Sprintf(`{"vehicle_id":"bus-1","latitude":1.001,"longitude":2,"timestamp":%d}`, now+1))
	vp := published()
	assert.Equal(t, float32(1.001), vp.GetPosition().GetLatitude(), "the feed shows the later report")
	assert.Nil(t, vp.OccupancyStatus, "a report that does not say clears what the last one said")
}

// The spec's enum is what a generated client offers, so it must be exactly the
// names the handler accepts.
func TestOpenAPI_OccupancyStatusEnumMatchesCode(t *testing.T) {
	t.Parallel()
	node, ok := loadOpenAPISpec(t).mappings()["#/components/schemas/LocationReport/properties/occupancy_status"]
	require.True(t, ok, "LocationReport must document occupancy_status")
	want := make([]any, len(occupancyStatusNames))
	for i, name := range occupancyStatusNames {
		want[i] = name
	}
	assert.Equal(t, want, node["enum"])
}
