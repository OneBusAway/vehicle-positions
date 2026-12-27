package app

import (
	"context"
	"encoding/csv"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTripDetailCSV_DownloadsOnlyThatTripsReports(t *testing.T) {
	st := storetest.New(t)
	storetest.ClearTripTestData(t, st)
	t.Cleanup(func() { storetest.ClearTripTestData(t, st) })
	const vehicleID = "bus-csv"
	driver := storetest.SetupTripUser(t, st, "CSV driver", "csv-driver@test.com", vehicleID, "CSV bus")
	other := storetest.SetupTripUser(t, st, "Other driver", "csv-other@test.com", "another-bus", "Another bus")
	ops, err := st.CreateUser(t.Context(), "CSV admin", "csv-admin@test.com", "a-password", model.RoleAdmin)
	require.NoError(t, err)
	token, err := authtest.GenerateJWT(&model.User{ID: ops.ID, Email: ops.Email, Role: ops.Role, Active: true}, authtest.TestSecret, auth.SessionLifetime)
	require.NoError(t, err)
	trip, err := st.StartTrip(t.Context(), driver, vehicleID, "R1", "T1")
	require.NoError(t, err)
	start := time.Now().Add(-time.Hour).Truncate(time.Second)
	end := start.Add(20 * time.Minute)
	_, err = st.Pool().Exec(t.Context(), "UPDATE trips SET start_time = $1, end_time = $2, status = 'completed' WHERE id = $3", start, end, trip.ID)
	require.NoError(t, err)

	point := func(userID int64, gtfsTrip string, at time.Time) {
		t.Helper()
		_, err := st.Pool().Exec(t.Context(), `
			INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
			VALUES ($1, $2, $3, 48, -122, $4, $5)
		`, vehicleID, strconv.FormatInt(userID, 10), gtfsTrip, at.Unix(), at.Add(time.Second))
		require.NoError(t, err)
	}
	point(driver, "T1", start.Add(time.Minute))
	point(other, "other-driver-report", start.Add(2*time.Minute))
	point(driver, "T1", start.Add(3*time.Minute))
	point(driver, "T1", start.Add(4*time.Minute))

	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	limiter := auth.NewLoginRateLimiter()
	t.Cleanup(limiter.Stop)
	reports := reporting.NewServiceReporter(st, func() *rider.Index { return nil }, reportertest.Settings)
	t.Cleanup(func() { require.NoError(t, reports.Stop(context.Background())) })
	h, err := newHandler(serverStore{st, &admintest.NoopStore{}}, tracker, nil, limiter, limiter, nil, authtest.TestSecret, authtest.TestTTLs, start,
		admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(st, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	page := get(fmt.Sprintf("/admin/trips/%d", trip.ID))
	require.Equal(t, http.StatusOK, page.Code)
	link := regexp.MustCompile(`href="([^"]+format=csv[^"]*)"`).FindStringSubmatch(page.Body.String())
	require.Len(t, link, 2)

	response := get(html.UnescapeString(link[1]))
	require.Equal(t, http.StatusOK, response.Code)
	require.Equal(t, "text/csv", response.Header().Get("Content-Type"))
	rows, err := csv.NewReader(response.Body).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 4, "header plus three points for the requested trip")
	for _, row := range rows[1:] {
		assert.Equal(t, "T1", row[6])
	}

	window := func(from, until int64) *httptest.ResponseRecorder {
		return get(fmt.Sprintf("/api/v1/admin/trips/%d/locations?format=csv&from=%d&to=%d&limit=1", trip.ID, from, until))
	}
	first := start.Add(time.Minute).Unix()
	within := window(first, first)
	require.Equal(t, http.StatusOK, within.Code, within.Body.String())
	assert.Equal(t, "false", within.Header().Get("X-Has-More"), "the next point falls outside the window")
	rows, err = csv.NewReader(within.Body).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, strconv.FormatInt(first, 10), rows[1][0], "from and to include an exact timestamp")

	partial := window(first, end.Unix())
	require.Equal(t, http.StatusOK, partial.Code, partial.Body.String())
	assert.Equal(t, "true", partial.Header().Get("X-Has-More"), "another eligible report is inside the window")
	rows, err = csv.NewReader(partial.Body).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, strconv.FormatInt(start.Add(4*time.Minute).Unix(), 10), rows[1][0], "a capped export keeps the newest eligible report")
}
