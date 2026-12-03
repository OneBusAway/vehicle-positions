package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandleListAlerts(t *testing.T) {
	getAlerts := func(t *testing.T, w *alerting.AlertWatcher) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		HandleListAlerts(w)(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/alerts", nil))
		return rec
	}

	t.Run("empty", func(t *testing.T) {
		rec := getAlerts(t, alerting.NewAlertWatcher(&apitest.FakeTripLister{}, alertingtest.Settings))

		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"count":0,"alerts":[]}`, rec.Body.String())
	})

	t.Run("each alert", func(t *testing.T) {
		now := time.Now()
		start := now.Add(-time.Hour)
		trips := &apitest.FakeTripLister{}
		w := alerting.NewAlertWatcher(trips, alertingtest.Settings)
		w.SetWatchingSince(start)
		alertingtest.ReportAt(w, "bus-quiet", alertingtest.AlertStop, now.Add(-5*time.Minute))
		alertingtest.ReportEvery(w, "bus-still", alertingtest.AlertStop, now.Add(-12*time.Minute), now, 5*time.Second)
		quiet := alertingtest.AlertTrip("bus-quiet", start)
		still := alertingtest.AlertTrip("bus-still", start)
		still.ID = 8
		trips.Trips = []model.TripSummary{quiet, still}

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
		rec := getAlerts(t, alerting.NewAlertWatcher(&apitest.FakeTripLister{Err: errors.New("database down")}, alertingtest.Settings))

		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Equal(t, "failed to list alerts", apitest.DecodeError(t, rec))
		assert.Contains(t, logs.String(), "database down")
	})
}
