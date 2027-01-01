package admin

import (
	"encoding/csv"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
)

// clearedAlertsExportLimit bounds the query and export size. Ask for one more
// row so a filtered export never ends silently before the last match.
const clearedAlertsExportLimit = 10000

func (ui *AdminUI) clearedAlertsExport(w http.ResponseWriter, r *http.Request) {
	kind, routeID, q, valid := readClearedAlertsFilter(w, r.URL.Query())
	if !valid {
		return
	}
	if err := httpx.ValidateListQuery(q); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cleared, err := ui.clearedAlerts.ListClearedAlerts(r.Context(), kind, routeID, q, clearedAlertsExportLimit+1, 0)
	if err != nil {
		slog.Error("alerts: export cleared alerts", "error", err)
		http.Error(w, "could not read cleared alerts", http.StatusServiceUnavailable)
		return
	}
	if len(cleared) > clearedAlertsExportLimit {
		http.Error(w, "more than 10000 cleared alerts match. Choose an alert kind, route or more specific search", http.StatusUnprocessableEntity)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="cleared-alerts.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	records := make([][]string, 1, len(cleared)+1)
	records[0] = []string{
		"alert_id", "kind", "vehicle_id", "vehicle_label", "route_id", "gtfs_trip_id",
		"trip_id", "raised_at_utc", "cleared_at_utc", "duration_seconds",
	}
	for _, a := range cleared {
		records = append(records, []string{
			strconv.FormatInt(a.ID, 10), a.Kind, httpx.CSVText(a.VehicleID), httpx.CSVText(a.VehicleLabel),
			httpx.CSVText(a.RouteID), httpx.CSVText(a.GtfsTripID), strconv.FormatInt(a.TripID, 10),
			a.RaisedAt.UTC().Format(time.RFC3339Nano), a.ClearedAt.UTC().Format(time.RFC3339Nano),
			strconv.FormatInt(int64(a.ClearedAt.Sub(a.RaisedAt)/time.Second), 10),
		})
	}
	if err := csv.NewWriter(w).WriteAll(records); err != nil {
		slog.Error("alerts: write cleared alerts CSV", "error", err)
	}
}
