package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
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
		require.NoError(t, alertFeed{LocationStore: &mockStore{}, alerts: w}.SaveLocation(context.Background(), loc))

		assert.Empty(t, listedAlerts(t, w), "a report is recorded when the server accepts it, so the vehicle is quiet no longer")
	})

	t.Run("not saved", func(t *testing.T) {
		w := quietSinceAnHour(t)
		saveErr := errors.New("database down")
		err := alertFeed{LocationStore: &mockStore{err: saveErr}, alerts: w}.SaveLocation(context.Background(), loc)

		assert.ErrorIs(t, err, saveErr)
		assert.Len(t, listedAlerts(t, w), 1, "nothing was recorded, so the vehicle is still quiet")
	})
}

func TestHandleListAlerts(t *testing.T) {
	getAlerts := func(t *testing.T, w *alerting.AlertWatcher) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		handleListAlerts(w)(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/alerts", nil))
		return rec
	}

	t.Run("empty", func(t *testing.T) {
		rec := getAlerts(t, alerting.NewAlertWatcher(&fakeTripLister{}, alertingtest.Settings))

		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"count":0,"alerts":[]}`, rec.Body.String())
	})

	t.Run("each alert", func(t *testing.T) {
		now := time.Now()
		start := now.Add(-time.Hour)
		trips := &fakeTripLister{}
		w := alerting.NewAlertWatcher(trips, alertingtest.Settings)
		w.SetWatchingSince(start)
		alertingtest.ReportAt(w, "bus-quiet", alertingtest.AlertStop, now.Add(-5*time.Minute))
		alertingtest.ReportEvery(w, "bus-still", alertingtest.AlertStop, now.Add(-12*time.Minute), now, 5*time.Second)
		quiet := alertingtest.AlertTrip("bus-quiet", start)
		still := alertingtest.AlertTrip("bus-still", start)
		still.ID = 8
		trips.trips = []model.TripSummary{quiet, still}

		rec := getAlerts(t, w)

		require.Equal(t, http.StatusOK, rec.Code)
		var resp struct {
			Count  int `json:"count"`
			Alerts []struct {
				Kind            string          `json:"kind"`
				Since           time.Time       `json:"since"`
				DurationSeconds int64           `json:"duration_seconds"`
				Trip            json.RawMessage `json:"trip"`
			} `json:"alerts"`
		}
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
		require.Equal(t, 2, resp.Count)
		require.Len(t, resp.Alerts, 2)

		notMoving, goneQuiet := resp.Alerts[0], resp.Alerts[1]
		assert.Equal(t, alerting.AlertNotMoving, notMoving.Kind)
		assert.WithinDuration(t, now.Add(-12*time.Minute), notMoving.Since, time.Second)
		assert.InDelta(t, 12*60, notMoving.DurationSeconds, 1)
		assert.Equal(t, alerting.AlertQuiet, goneQuiet.Kind)
		assert.WithinDuration(t, now.Add(-5*time.Minute), goneQuiet.Since, time.Second)
		assert.InDelta(t, 5*60, goneQuiet.DurationSeconds, 1)

		var trip map[string]any
		require.NoError(t, json.Unmarshal(goneQuiet.Trip, &trip))
		assert.Equal(t, "bus-quiet", trip["vehicle_id"])
		assert.Equal(t, "Bus 7", trip["vehicle_label"])
		assert.Equal(t, "Achieng", trip["driver_name"])
		assert.Equal(t, "R1", trip["route_id"])
		assert.Equal(t, "T1", trip["gtfs_trip_id"])
		assert.EqualValues(t, 7, trip["id"])
	})

	t.Run("store error", func(t *testing.T) {
		logs := captureLogs(t)
		rec := getAlerts(t, alerting.NewAlertWatcher(&fakeTripLister{err: errors.New("database down")}, alertingtest.Settings))

		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Equal(t, "failed to list alerts", decodeError(t, rec))
		assert.Contains(t, logs.String(), "database down")
	})
}

// TestLocationRoute_FeedsAlerts drives a report through the real mux: the
// location route must save through alertFeed, or the watcher never hears of
// a vehicle and no vehicle is ever not moving.
func TestLocationRoute_FeedsAlerts(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	limiter := NewVehicleRateLimiter()
	defer limiter.Stop()
	alerts := quietSinceAnHour(t)
	mux := newMux(&noopStore{}, tracker, limiter, testSecret, testTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerts, nil, feedhealth.NewFeedHealth(time.Now))
	driverToken, err := generateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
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

// TestAlerts_FromStore runs the alerts over real active trips: the trip
// fields come from the database, and ending the trip clears its alert.
func TestAlerts_FromStore(t *testing.T) {
	store := newTestStore(t)
	userID := setupTripTestData(t, store)
	ctx := context.Background()

	trip, err := store.StartTrip(ctx, userID, "bus-trip-1", "R1", "T1")
	require.NoError(t, err)
	w := alerting.NewAlertWatcher(store, alertingtest.Settings)
	// The database and the test can disagree on the clock by a little, so
	// everything is timed from the trip's own start.
	w.SetWatchingSince(trip.StartTime)

	got, err := w.List(ctx, trip.StartTime.Add(alertingtest.Settings.QuietAfter-time.Second))
	require.NoError(t, err)
	assert.Empty(t, got, "a trip just started is not quiet yet")

	quietAt := trip.StartTime.Add(alertingtest.Settings.QuietAfter + time.Second)
	got, err = w.List(ctx, quietAt)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertQuiet, got[0].Kind)
	assert.Equal(t, trip.ID, got[0].Trip.ID)
	assert.Equal(t, "bus-trip-1", got[0].Trip.VehicleID)
	assert.Equal(t, "Bus 1", got[0].Trip.VehicleLabel)
	assert.Equal(t, "Trip Driver", got[0].Trip.DriverName)
	assert.Equal(t, "R1", got[0].Trip.RouteID)
	assert.Equal(t, "T1", got[0].Trip.GtfsTripID)

	_, err = store.EndTrip(ctx, trip.ID, userID, nil)
	require.NoError(t, err)
	got, err = w.List(ctx, quietAt)
	require.NoError(t, err)
	assert.Empty(t, got, "an ended trip has no alerts")
}
