package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The apps ask for the trip when the driver starts it, and the answer's
// service_date is the start_date of every report. For a 00:05 run started at
// 23:57 that is the next day's date, the one its riders get once they board:
// with the day before's, the vehicle counted as 24 hours late, and its riders
// were published as a second vehicle on the run.
func TestTripStartedJustBeforeMidnightIsTheRunItsRidersAreOn(t *testing.T) {
	tests := []struct {
		name, trip    string
		startedOn     int
		wantStartDate string
	}{
		{"a daily trip", "T9", 1, "20260902"},
		{"a weekday trip, on a Sunday night", "T10", 13, "20260914"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := midnightTimetableEnv(t)
			la := env.Index.Timezone()
			index := func() *rider.Index { return env.Index }

			catalog := NewGTFSCatalog(index, rider.DefaultThresholds())
			catalog.SetClock(func() time.Time { return time.Date(2026, 9, tc.startedOn, 23, 57, 0, 0, la) })
			code, detail := catalogGet(t, catalog.handleTrip(), "/api/v1/gtfs/trips/"+tc.trip, map[string]string{"trip_id": tc.trip})
			require.Equal(t, http.StatusOK, code, detail)
			require.Equal(t, tc.wantStartDate, detail["service_date"])

			env.Now = time.Date(2026, 9, tc.startedOn+1, 0, 12, 0, 0, la)
			tracker := tracking.NewTracker(5 * time.Minute)
			defer tracker.Stop()
			tracker.SetClock(func() time.Time { return env.Now })
			tracker.SetTripLocator(tracking.NewTripLocator(index, 60))
			env.svc.trusted = TrustedSources{Feed: rider.NewTrustedFeed(nil, nil, 5*time.Minute), Tracker: tracker}
			trip, ok := env.Index.Trip(tc.trip)
			require.True(t, ok)
			at := trip.Shape.PointAt(350) // where the timetable has it at 00:12
			tracker.UpdateAuthorized(&model.LocationReport{VehicleID: "bus-1", TripID: tc.trip, RouteID: "R1",
				StartDate: detail["service_date"].(string), Latitude: at.Lat, Longitude: at.Lon, Timestamp: env.Now.Unix()}, env.Now)

			_, tok := env.Register(t)
			ride := env.startRide(t, tok, map[string]any{"trip_id": tc.trip})
			startDate := env.Store.Rides[ride.RideID].StartDate
			assert.Equal(t, tc.wantStartDate, startDate)
			assert.True(t, env.svc.trusted.Covers(rider.TripKey{TripID: tc.trip, StartDate: startDate}, env.Now))

			vehicles := tracker.ActiveVehicles()
			require.Len(t, vehicles, 1)
			require.NotNil(t, vehicles[0].ScheduleDeviation)
			assert.InDelta(t, 0, vehicles[0].ScheduleDeviation.Seconds(), 30)
		})
	}
}
