package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// startedAtT0Store authorizes every report as on a trip that started at
// alertingtest.AlertT0, as Store.AuthorizeLocation sets it from the trips row.
type startedAtT0Store struct{ admintest.NoopStore }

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
	limiter := auth.NewKeyedRateLimiter(time.Millisecond, 5, false)
	defer limiter.Stop()
	// Any two reports from off the route, however close together, raise the
	// alert, so the test need not wait out ALERT_OFF_ROUTE_AFTER.
	settings := alertingtest.OffRouteSettings
	settings.OffRouteAfter = time.Nanosecond
	ix := ridertest.PlainFixtureIndex(t)
	alerts := alerting.NewAlertWatcher(&alertingtest.TripLister{Trips: []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}}, settings)
	alerts.SetWatchingSince(alertingtest.AlertT0.Add(-time.Hour))
	alerts.WatchRoutes(func() *rider.Index { return ix })
	// Step the feed clock explicitly so rapid requests never share a wall-clock
	// tick (common on Windows timers) and fail state.offLast > state.offSince.
	var clockMu sync.Mutex
	reportAt := time.Now().Add(-10 * time.Second)
	alertNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		at := reportAt
		reportAt = reportAt.Add(time.Second)
		return at
	}
	mux := newMuxWithAlertClock(&startedAtT0Store{}, tracker, limiter, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerts, nil, feedhealth.NewFeedHealth(time.Now), nil, alertNow)
	driverToken, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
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
	// model.MaxAccuracy is the coarsest fix the route takes at all.
	post(ridertest.AlongT1(100, 140), model.MaxAccuracy)
	post(ridertest.AlongT1(100, 140), model.MaxAccuracy)
	assert.Empty(t, listedAlerts(t, alerts), "140 m out with 100 m accuracy is not off route, twice over")

	post(ridertest.AlongT1(100, 140), 10)
	post(ridertest.AlongT1(100, 140), 10)
	got := listedAlerts(t, alerts)
	// The alert is only for a vehicle that joined the route of this trip,
	// the one that started at alertingtest.AlertT0, as AuthorizeLocation found it.
	require.Len(t, got, 1, "off the route of the trip AuthorizeLocation found")
	assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
}

// TestOpenAPI_AlertKinds keeps the spec's list of alert kinds in step with the
// kinds the watcher returns.
func TestOpenAPI_AlertKinds(t *testing.T) {
	spec := apitest.LoadOpenAPISpec(t)
	schemas := spec.Document["components"].(map[string]any)["schemas"].(map[string]any)
	kind := schemas["Alert"].(map[string]any)["properties"].(map[string]any)["kind"].(map[string]any)
	assert.ElementsMatch(t, []any{alerting.AlertQuiet, alerting.AlertNotMoving, alerting.AlertOffRoute, alerting.AlertNotStarted, alerting.AlertBunched}, kind["enum"])
}
