package admin

import (
	"encoding/csv"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

func TestClearedAlertsExport_IncludesAllFilteredPages(t *testing.T) {
	raised := time.Date(2026, 9, 2, 8, 0, 0, 0, time.FixedZone("Agency", -7*60*60))
	alerts := make([]alerting.ClearedAlert, adminPageSize+2)
	for i := range alerts {
		a := clearedAt(alerting.AlertQuiet, "bus-"+strconv.Itoa(i+1), raised.Add(-time.Duration(i)*time.Hour), 3*time.Minute)
		a.ID = int64(i + 1)
		a.VehicleLabel = "Downtown, express"
		alerts[i] = a
	}
	cleared := &fakeClearedAlerts{alerts: alerts}
	mux := newClearedAlertsMux(t, cleared)
	body := getAdminPage(t, mux, "/admin/alerts?kind=quiet&route_id=R1&q=express&page=2")
	assert.Contains(t, body, `href="/admin/alerts/cleared.csv?kind=quiet&amp;q=express&amp;route_id=R1"`)

	w := admintest.ServeAs(t, mux, model.RoleViewer, http.MethodGet, "/admin/alerts/cleared.csv?kind=quiet&route_id=R1&q=express&page=2")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "text/csv; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="cleared-alerts.csv"`, w.Header().Get("Content-Disposition"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	rows, err := csv.NewReader(w.Body).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, len(alerts)+1)
	assert.Equal(t, []string{"alert_id", "kind", "vehicle_id", "vehicle_label", "route_id", "gtfs_trip_id", "trip_id", "raised_at_utc", "cleared_at_utc", "duration_seconds"}, rows[0])
	assert.Equal(t, []string{"1", "quiet", "bus-1", "Downtown, express", "R1", "T1", "7", "2026-09-02T15:00:00Z", "2026-09-02T15:03:00Z", "180"}, rows[1])
	assert.Equal(t, strconv.Itoa(len(alerts)), rows[len(alerts)][0])
	assert.Equal(t, 0, cleared.offset)
	assert.Equal(t, "quiet", cleared.kind)
	assert.Equal(t, "R1", cleared.routeID)
	assert.Equal(t, "express", cleared.q)
}

func TestClearedAlertsExport_RejectsIncompleteDownloads(t *testing.T) {
	cleared := &fakeClearedAlerts{alerts: make([]alerting.ClearedAlert, clearedAlertsExportLimit+1)}
	mux := newClearedAlertsMux(t, cleared)
	w := requestAdminPage(t, mux, "/admin/alerts/cleared.csv")
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Empty(t, w.Header().Get("Content-Disposition"))
	assert.Equal(t, clearedAlertsExportLimit+1, cleared.limit)

	w = requestAdminPage(t, mux, "/admin/alerts/cleared.csv?kind=unrecognized")
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Empty(t, w.Header().Get("Content-Disposition"))
}
