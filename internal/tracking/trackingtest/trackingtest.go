// Package trackingtest holds the test fixtures that the tests of package
// tracking and of internal/app share: a tracker that places each report on its
// GTFS trip, a report along a trip at a time of the fixture's service day, and
// that day's clock. It is for tests only, the way net/http/httptest is for
// tests of HTTP handlers.
package trackingtest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// DeviationServiceDate is a Wednesday, so the fixture's WEEKDAY trips run on
// it; DeviationSaturday is a day they do not.
const (
	DeviationServiceDate = "20260902"
	DeviationSaturday    = "20260905"
)

// DeviationDayStart is when the fixture's DeviationServiceDate starts.
func DeviationDayStart(t *testing.T, ix *rider.Index) time.Time {
	t.Helper()
	dayStart, err := rider.ServiceDayStart(DeviationServiceDate, ix.Timezone())
	require.NoError(t, err)
	return dayStart
}

// Dur is d as the *time.Duration a deviation is held as.
func Dur(d time.Duration) *time.Duration { return &d }

// Clock is a time of the service day starting at dayStart, as GTFS writes it.
func Clock(dayStart time.Time, hour, minute, second int) time.Time {
	return dayStart.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute + time.Duration(second)*time.Second)
}

// DeviationReport is bus-1's report at along metres on T6, taken at at.
func DeviationReport(t6 *rider.TripInfo, vehicleID, startDate string, along float64, at time.Time) *model.LocationReport {
	pos := t6.Shape.PointAt(along)
	return &model.LocationReport{VehicleID: vehicleID, TripID: t6.ID, StartDate: startDate,
		Latitude: pos.Lat, Longitude: pos.Lon, Timestamp: at.Unix()}
}

// NewPlacingTracker returns a tracker that places accepted reports on ix's
// trips, as main wires it.
func NewPlacingTracker(t *testing.T, ix *rider.Index) *tracking.Tracker {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.SetTripLocator(tracking.NewTripLocator(func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance))
	return tracker
}

// ReportOn sends bus-1's report at pos on a trip through the accepted-report
// path and returns what the tracker then holds for it.
func ReportOn(t *testing.T, tracker *tracking.Tracker, tripID, startDate string, pos rider.LatLon) tracking.VehicleState {
	t.Helper()
	loc := &model.LocationReport{VehicleID: "bus-1", TripID: tripID, StartDate: startDate,
		Latitude: pos.Lat, Longitude: pos.Lon, Timestamp: time.Now().Unix()}
	require.True(t, tracker.UpdateAuthorized(loc, time.Now()))
	vehicles := tracker.ActiveVehicles()
	require.Len(t, vehicles, 1)
	return *vehicles[0]
}
