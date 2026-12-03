// Package alertingtest has what the tests of the alerts and of the pages that
// show them share: the settings main reads, the trips and reports a watcher is
// fed, a watcher that lists a bunched pair, the schedule with blocks, and a
// receiver for the webhook's posts. It imports alerting, so the tests of that
// package that use it are in package alerting_test.
package alertingtest

import (
	"context"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// alertDefaults are the thresholds main reads when no ALERT_ variable is set,
// whatever the shell running the tests exports.
var alertDefaults = alerting.DefaultAlertSettings(rider.DefaultThresholds().MaxShapeDistance)

// Settings are main's defaults for the two alerts every watcher looks for,
// for the tests that wire a mux or the admin UI.
var Settings = alerting.AlertSettings{QuietAfter: alertDefaults.QuietAfter, StoppedAfter: alertDefaults.StoppedAfter}

// AlertT0 is when the alert tests' trips start.
var AlertT0 = time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)

// AlertStop is where the alert tests' vehicles stand still.
var AlertStop = rider.LatLon{Lat: -1.2921, Lon: 36.8219}

// AlertTrip is vehicleID's active trip 7, T1 on route R1, started at start.
func AlertTrip(vehicleID string, start time.Time) model.TripSummary {
	return model.TripSummary{
		ID:           7,
		VehicleID:    vehicleID,
		VehicleLabel: "Bus 7",
		UserID:       3,
		DriverName:   "Achieng",
		RouteID:      "R1",
		GtfsTripID:   "T1",
		StartTime:    start,
		Status:       "active",
	}
}

// Alert is the alert of kind on trip since since, as the watcher words
// one at now.
func Alert(kind string, since time.Time, trip model.TripSummary, now time.Time) alerting.AlertEntry {
	return alerting.AlertEntry{Kind: kind, Since: since.UTC(), DurationSeconds: int64(now.Sub(since) / time.Second), Trip: trip}
}

// ReportAt has vehicleID report from pos, accepted at at. The report names no
// trip, so it is not judged against a route.
func ReportAt(w *alerting.AlertWatcher, vehicleID string, pos rider.LatLon, at time.Time) {
	w.Report(&model.LocationReport{VehicleID: vehicleID, Latitude: pos.Lat, Longitude: pos.Lon}, at)
}

// ReportEvery records a report from pos every interval from from to to,
// both included.
func ReportEvery(w *alerting.AlertWatcher, vehicleID string, pos rider.LatLon, from, to time.Time, interval time.Duration) {
	for at := from; !at.After(to); at = at.Add(interval) {
		ReportAt(w, vehicleID, pos, at)
	}
}

// TripLister is the model.TripLister an alert test's watcher reads its active
// trips from, which the recorder and the webhook can both read at once. Err
// fails the read, and Captured is the filter it was last asked for.
type TripLister struct {
	mu       sync.Mutex
	Trips    []model.TripSummary
	Err      error
	Captured model.TripFilter
}

// ListTrips returns Trips, whatever the filter, or Err.
func (l *TripLister) ListTrips(_ context.Context, filter model.TripFilter) ([]model.TripSummary, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Captured = filter
	if l.Err != nil {
		return nil, l.Err
	}
	return l.Trips, nil
}

// QuietWatcher is a watcher with one vehicle quiet since its trip started an
// hour ago.
func QuietWatcher() *alerting.AlertWatcher {
	start := time.Now().Add(-time.Hour)
	w := alerting.NewAlertWatcher(&TripLister{Trips: []model.TripSummary{AlertTrip("bus-7", start)}}, OffRouteSettings)
	w.SetWatchingSince(start)
	return w
}
