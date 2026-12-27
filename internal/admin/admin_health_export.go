package admin

import (
	"encoding/csv"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
)

var healthCSVColumns = []string{
	"hour_start_utc", "in_progress", "vehicles",
	"reports_accepted", "reports_ignored", "reports_invalid", "reports_unauthorized", "reports_rate_limited", "reports_server_error",
	"feed_served", "feed_refused", "feed_invalid", "feed_server_error",
}

func (ui *AdminUI) healthHourlyExport(w http.ResponseWriter, r *http.Request) {
	days, ok := feedhealth.ParseHealthDays(r)
	if !ok {
		http.Error(w, "days must be 1 or 7", http.StatusBadRequest)
		return
	}
	snapshot := ui.health.Report(r.Context(), days)
	if snapshot.HoursError != "" {
		http.Error(w, snapshot.HoursError, http.StatusServiceUnavailable)
		return
	}

	records := make([][]string, 0, 1+len(snapshot.Hours))
	records = append(records, healthCSVColumns)
	for i, hour := range snapshot.Hours {
		records = append(records, healthCSVRow(hour, i == len(snapshot.Hours)-1))
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="feed-health-%dd.csv"`, days))
	w.Header().Set("Cache-Control", "no-store")
	if err := csv.NewWriter(w).WriteAll(records); err != nil {
		slog.Error("write hourly feed health CSV", "error", err)
	}
}

func healthCSVRow(hour feedhealth.HealthHour, current bool) []string {
	reports, feed := hour.Reports, hour.Feed
	record := make([]string, 0, len(healthCSVColumns))
	record = append(record, hour.Hour.UTC().Format(time.RFC3339), strconv.FormatBool(current), strconv.Itoa(hour.Vehicles))
	for _, count := range []uint64{
		reports.Accepted, reports.Ignored, reports.Invalid, reports.Unauthorized, reports.RateLimited, reports.ServerError,
		feed.Served, feed.Refused, feed.Invalid, feed.ServerError,
	} {
		record = append(record, strconv.FormatUint(count, 10))
	}
	return record
}
