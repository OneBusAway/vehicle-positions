package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// quietSinceAnHour is a watcher that has heard nothing from bus-7, on a trip
// for the last hour, so it lists bus-7 as quiet until a report of it is
// recorded.
func quietSinceAnHour(t *testing.T) *alerting.AlertWatcher {
	t.Helper()
	start := time.Now().Add(-time.Hour)
	w := alerting.NewAlertWatcher(&alertingtest.TripLister{Trips: []model.TripSummary{alertingtest.AlertTrip("bus-7", start)}}, alertingtest.Settings)
	w.SetWatchingSince(start)
	require.Len(t, listedAlerts(t, w), 1, "quiet before any report")
	return w
}

// listedAlerts is what w lists now.
func listedAlerts(t *testing.T, w *alerting.AlertWatcher) []alerting.AlertEntry {
	t.Helper()
	alerts, err := w.List(context.Background(), time.Now())
	require.NoError(t, err)
	return alerts
}

func TestAlertFeed_RecordsOnlySavedReports(t *testing.T) {
	loc := &model.LocationReport{VehicleID: "bus-7", Latitude: alertingtest.AlertStop.Lat, Longitude: alertingtest.AlertStop.Lon, Timestamp: time.Now().Unix()}

	t.Run("saved", func(t *testing.T) {
		w := quietSinceAnHour(t)
		require.NoError(t, alertFeed{LocationStore: &apitest.MockStore{}, alerts: w}.SaveLocation(context.Background(), loc))

		assert.Empty(t, listedAlerts(t, w), "a report is recorded when the server accepts it, so the vehicle is quiet no longer")
	})

	t.Run("not saved", func(t *testing.T) {
		w := quietSinceAnHour(t)
		saveErr := errors.New("database down")
		err := alertFeed{LocationStore: &apitest.MockStore{Err: saveErr}, alerts: w}.SaveLocation(context.Background(), loc)

		assert.ErrorIs(t, err, saveErr)
		assert.Len(t, listedAlerts(t, w), 1, "nothing was recorded, so the vehicle is still quiet")
	})
}

// TestLocationRoute_FeedsAlerts drives a report through the real mux: the
// location route must save through alertFeed, or the watcher never hears of
// a vehicle and no vehicle is ever not moving.
func TestLocationRoute_FeedsAlerts(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	limiter := auth.NewVehicleRateLimiter()
	defer limiter.Stop()
	alerts := quietSinceAnHour(t)
	mux := newMux(&admintest.NoopStore{}, tracker, limiter, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerts, nil, feedhealth.NewFeedHealth(time.Now), nil)
	driverToken, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	body := `{"vehicle_id":"bus-7","latitude":-1.2921,"longitude":36.8219,"timestamp":` + strconv.FormatInt(time.Now().Unix(), 10) + `}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+driverToken)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Empty(t, listedAlerts(t, alerts), "the watcher heard the report, so the vehicle is quiet no longer")
}
