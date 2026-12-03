package app

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
)

type alertListResponse struct {
	Count  int                   `json:"count"`
	Alerts []alerting.AlertEntry `json:"alerts"`
}

// handleListAlerts returns the current alerts, the same list the admin Alerts
// page shows.
func handleListAlerts(alerts *alerting.AlertWatcher) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		list, err := alerts.List(r.Context(), time.Now())
		if err != nil {
			slog.Error("failed to list alerts", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list alerts"})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, alertListResponse{Count: len(list), Alerts: list})
	}
}
