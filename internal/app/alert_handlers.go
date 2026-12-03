package app

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

type alertListResponse struct {
	Count  int          `json:"count"`
	Alerts []alertEntry `json:"alerts"`
}

// alertFeed is the LocationStore that POST /api/v1/locations saves through, so
// the watcher sees every report the server saves. One refused or not saved was
// answered with an error and is not recorded. A saved report is recorded even
// when the tracker then refuses it because the vehicle was removed while it was
// being handled: the report did happen, and the watcher only uses it while the
// vehicle has an active trip.
type alertFeed struct {
	model.LocationStore
	alerts *alertWatcher
}

func (f alertFeed) SaveLocation(ctx context.Context, loc *model.LocationReport) error {
	if err := f.LocationStore.SaveLocation(ctx, loc); err != nil {
		return err
	}
	f.alerts.report(loc, time.Now())
	return nil
}

// handleListAlerts returns the current alerts, the same list the admin Alerts
// page shows.
func handleListAlerts(alerts *alertWatcher) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		list, err := alerts.list(r.Context(), time.Now())
		if err != nil {
			slog.Error("failed to list alerts", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list alerts"})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, alertListResponse{Count: len(list), Alerts: list})
	}
}
