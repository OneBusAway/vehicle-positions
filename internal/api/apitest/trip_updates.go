package apitest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// FetchFeed serves path from handler in protobuf and returns the feed.
func FetchFeed(t *testing.T, handler http.Handler, path string) *gtfsrt.FeedMessage {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "application/x-protobuf", w.Header().Get("Content-Type"))
	var feed gtfsrt.FeedMessage
	require.NoError(t, proto.Unmarshal(w.Body.Bytes(), &feed))
	return &feed
}

// TripUpdatesOf is the trip updates feed tracker publishes, by entity id.
func TripUpdatesOf(t *testing.T, tracker *tracking.Tracker) map[string]*gtfsrt.TripUpdate {
	t.Helper()
	got := make(map[string]*gtfsrt.TripUpdate)
	for _, e := range FetchFeed(t, feeds.HandleGetTripUpdates(tracker), "/gtfs-rt/trip-updates").GetEntity() {
		require.NotNil(t, e.GetTripUpdate(), "entity %s carries no TripUpdate", e.GetId())
		require.Nil(t, e.GetVehicle(), "the trip updates feed carries no VehiclePosition")
		got[e.GetId()] = e.GetTripUpdate()
	}
	return got
}

// NowFixture is the test feed with TB added, run every day: T1's street,
// leaving ST1 two minutes before the minute now is in and reaching ST3 ten
// minutes later, with ST2's times left blank as in ridertest.UntimedFixtureIndex. A
// vehicle on it is minutes off its timetable whenever a test runs, where the
// fixture's own trips are hours off at most times of day, further than
// maxScheduleDeviation. It returns the feed and the start_date of TB's run.
func NowFixture(t *testing.T, now time.Time) ([]byte, string) {
	t.Helper()
	ix := ridertest.LoadFixtureIndex(t)
	startDate := ix.ServiceDate(now)
	dayStart, err := rider.ServiceDayStart(startDate, ix.Timezone())
	require.NoError(t, err)
	leaves := now.Sub(dayStart).Truncate(time.Minute) - 2*time.Minute
	arrives := leaves + 10*time.Minute
	appendLines := func(body []byte, lines ...string) []byte {
		return []byte(string(body) + strings.Join(lines, "\n") + "\n")
	}
	feed := ridertest.FixtureZipEdited(t, func(name string, body []byte) []byte {
		switch name {
		case "calendar.txt":
			return appendLines(body, "DAILY,1,1,1,1,1,1,1,20260101,20351231")
		case "trips.txt":
			return appendLines(body, "R1,DAILY,TB,S1,North,0")
		case "stop_times.txt":
			return appendLines(body,
				fmt.Sprintf("TB,%s,%s,ST1,1,0.000000", reportingtest.ServiceClock(leaves), reportingtest.ServiceClock(leaves)),
				"TB,,,ST2,2,500.000000",
				fmt.Sprintf("TB,%s,%s,ST3,3,1001.000000", reportingtest.ServiceClock(arrives), reportingtest.ServiceClock(arrives)),
			)
		}
		return body
	})
	return feed, startDate
}
