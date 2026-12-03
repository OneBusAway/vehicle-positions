package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// startedAtT0Store authorizes every report as on a trip that started at
// alertingtest.AlertT0, as Store.AuthorizeLocation sets it from the trips row.
type startedAtT0Store struct{ noopStore }

func (s *startedAtT0Store) AuthorizeLocation(_ context.Context, loc *model.LocationReport) error {
	loc.TripStartedAt = alertingtest.AlertT0
	return nil
}

// TestLocationRoute_FeedsOffRoute drives a report through the real mux: the
// location route must hand the whole report to the watcher, trip, its start
// and accuracy included, or no vehicle is ever off route.
func TestLocationRoute_FeedsOffRoute(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	// Five reports in a row, more than a driver may send at once.
	limiter := NewKeyedRateLimiter(time.Millisecond, 5, false)
	defer limiter.Stop()
	// Any two reports from off the route, however close together, raise the
	// alert, so the test need not wait out ALERT_OFF_ROUTE_AFTER.
	settings := alertingtest.OffRouteSettings
	settings.OffRouteAfter = time.Nanosecond
	ix := ridertest.PlainFixtureIndex(t)
	alerts := alerting.NewAlertWatcher(&alertingtest.TripLister{Trips: []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}}, settings)
	alerts.SetWatchingSince(alertingtest.AlertT0.Add(-time.Hour))
	alerts.WatchRoutes(func() *rider.Index { return ix })
	mux := newMux(&startedAtT0Store{}, tracker, limiter, testSecret, testTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerts, nil, feedhealth.NewFeedHealth(time.Now))
	driverToken, err := generateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	post := func(pos rider.LatLon, accuracy float64) {
		t.Helper()
		body := fmt.Sprintf(`{"vehicle_id":"bus-7","trip_id":"T1","route_id":"R1","latitude":%f,"longitude":%f,"accuracy":%g,"timestamp":%d}`,
			pos.Lat, pos.Lon, accuracy, time.Now().Unix())
		req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+driverToken)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	}

	post(ridertest.AlongT1(100, 3), 5)
	post(ridertest.AlongT1(100, 200), 150)
	post(ridertest.AlongT1(100, 200), 150)
	assert.Empty(t, listedAlerts(t, alerts), "200 m out with 150 m accuracy is not off route, twice over")

	post(ridertest.AlongT1(100, 200), 10)
	post(ridertest.AlongT1(100, 200), 10)
	got := listedAlerts(t, alerts)
	// The alert is only for a vehicle that joined the route of this trip,
	// the one that started at alertingtest.AlertT0, as AuthorizeLocation found it.
	require.Len(t, got, 1, "off the route of the trip AuthorizeLocation found")
	assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
}

// TestAlerts_OffRouteFromStore runs the off-route alert over a real trip: the
// trip start AuthorizeLocation puts on each report must be the one ListTrips
// gives the trip, or no trip is ever off route.
func TestAlerts_OffRouteFromStore(t *testing.T) {
	store := newTestStore(t)
	userID := setupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "R1", "T1")
	require.NoError(t, err)
	w := alerting.NewAlertWatcher(store, alertingtest.OffRouteSettings)
	w.SetWatchingSince(trip.StartTime)
	ix := ridertest.PlainFixtureIndex(t)
	w.WatchRoutes(func() *rider.Index { return ix })
	report := func(pos rider.LatLon, at time.Time) {
		t.Helper()
		loc := &model.LocationReport{DriverID: strconv.FormatInt(userID, 10), VehicleID: "bus-trip-1", TripID: "T1", RouteID: "R1", Latitude: pos.Lat, Longitude: pos.Lon}
		require.NoError(t, store.AuthorizeLocation(ctx, loc))
		w.Report(loc, at)
	}

	// The database and the test can disagree on the clock by a little, so
	// everything is timed from the trip's own start.
	report(ridertest.AlongT1(10, 3), trip.StartTime.Add(10*time.Second))
	firstOff := trip.StartTime.Add(20 * time.Second)
	report(ridertest.AlongT1(100, 200), firstOff)
	lastOff := firstOff.Add(alertingtest.OffRouteSettings.OffRouteAfter + time.Second)
	report(ridertest.AlongT1(400, 200), lastOff)

	got, err := w.List(ctx, lastOff)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
	assert.Equal(t, trip.ID, got[0].Trip.ID)
	assert.Equal(t, firstOff.UTC(), got[0].Since)

	_, err = store.EndTrip(ctx, trip.ID, userID, nil)
	require.NoError(t, err)
	got, err = w.List(ctx, lastOff)
	require.NoError(t, err)
	assert.Empty(t, got, "an ended trip has no alerts")
}

// TestOpenAPI_AlertKinds keeps the spec's list of alert kinds in step with the
// kinds the watcher returns.
func TestOpenAPI_AlertKinds(t *testing.T) {
	spec := loadOpenAPISpec(t)
	schemas := spec.document["components"].(map[string]any)["schemas"].(map[string]any)
	kind := schemas["Alert"].(map[string]any)["properties"].(map[string]any)["kind"].(map[string]any)
	assert.ElementsMatch(t, []any{alerting.AlertQuiet, alerting.AlertNotMoving, alerting.AlertOffRoute, alerting.AlertNotStarted, alerting.AlertBunched}, kind["enum"])
}
