package admin

import (
	"encoding/csv"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth/feedhealthtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthExport_ChosenPeriodWithCurrentHour(t *testing.T) {
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	start := feedhealthtest.HealthTestHour
	saved := feedhealthtest.NewFakeHourStore()
	savedHour := start.Add(-48 * time.Hour)
	saved.Rows[savedHour] = feedhealth.HealthHour{
		Hour: savedHour, Vehicles: 3,
		Reports: feedhealth.ReportOutcomes{Accepted: 8, Ignored: 7, Invalid: 6, Unauthorized: 5, RateLimited: 4, ServerError: 3},
		Feed:    feedhealth.FeedOutcomes{Served: 2, Refused: 10, Invalid: 11, ServerError: 12},
	}
	ui := newTestAdminUI(t)
	ui.health = feedhealthtest.NewStoredFeedHealth(t, clock, saved)
	for range 2 {
		feedhealthtest.SendReport(t, ui.health, "/api/v1/locations", "bus-1", http.StatusCreated)
	}
	feedhealthtest.Record(ui.health, feedhealth.HealthFeed, http.StatusOK)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	page := getAdminPage(t, mux, "/admin/health?days=7")
	assert.Contains(t, page, `href="/admin/health/hourly.csv?days=7"`)
	resp := requestAdminPage(t, mux, "/admin/health/hourly.csv?days=7")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Equal(t, "text/csv; charset=utf-8", resp.Header().Get("Content-Type"))
	rows, err := csv.NewReader(resp.Body).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 1+7*24)
	assert.Equal(t, "hour_start_utc", rows[0][0])
	assert.Equal(t, "in_progress", rows[0][1])
	assert.Equal(t, "2026-11-07T10:00:00Z", rows[1][0])
	assert.Equal(t, []string{start.Format(time.RFC3339), "true", "1", "2", "0", "0", "0", "0", "0", "1", "0", "0", "0"}, rows[len(rows)-1])
	assert.Equal(t, []string{savedHour.Format(time.RFC3339), "false", "3", "8", "7", "6", "5", "4", "3", "2", "10", "11", "12"}, rows[len(rows)-1-48])

	day := requestAdminPage(t, mux, "/admin/health/hourly.csv")
	require.Equal(t, http.StatusOK, day.Code)
	rows, err = csv.NewReader(day.Body).ReadAll()
	require.NoError(t, err)
	assert.Len(t, rows, 25)
	assert.Equal(t, http.StatusBadRequest, requestAdminPage(t, mux, "/admin/health/hourly.csv?days=2").Code)
}

func TestHealthExport_ReportsUnavailableHistory(t *testing.T) {
	saved := feedhealthtest.NewFakeHourStore()
	saved.ListErr = errors.New("disconnected")
	ui := newTestAdminUI(t)
	ui.health = feedhealthtest.NewStoredFeedHealth(t, feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart), saved)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	page := getAdminPage(t, mux, "/admin/health")
	assert.NotContains(t, page, "/admin/health/hourly.csv")
	resp := requestAdminPage(t, mux, "/admin/health/hourly.csv")
	assert.Equal(t, http.StatusServiceUnavailable, resp.Code)
	assert.Empty(t, resp.Header().Get("Content-Disposition"))
}
