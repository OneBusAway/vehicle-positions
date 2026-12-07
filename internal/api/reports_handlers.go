package api

import (
	"encoding/csv"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
)

// serviceReportCSVHeader names the CSV's columns: the route rows of the JSON
// report, one per line, under the same names.
var serviceReportCSVHeader = []string{
	"date", "route_id", "short_name", "long_name", "trips_scheduled", "trips_run",
	"stops_on_time", "stops_early", "stops_late", "stops_unknown", "on_time_percent", "unknown_percent",
}

// HandleServiceReport serves one service day's report: as JSON, or with
// format=csv its route rows as a CSV download.
func HandleServiceReport(reports *reporting.ServiceReporter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		format := q.Get("format")
		if format == "" {
			format = "json"
		}
		if format != "json" && format != "csv" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "format must be json or csv"})
			return
		}

		rep, err := reports.Report(r.Context(), q.Get("date"))
		switch {
		case errors.Is(err, reporting.ErrBadReportDate):
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		case errors.Is(err, reporting.ErrNoSchedule):
			httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		case err != nil:
			slog.Error("reports: work out a service report", "date", q.Get("date"), "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		if format == "csv" {
			writeServiceReportCSV(w, rep)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, rep)
	}
}

// HandleDriverReport serves the drivers of a period: who ran which trips
// over the days that end on a date, and how each kept to the timetable
// beside the other drivers on the same routes and hours.
func HandleDriverReport(reports *reporting.ServiceReporter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		days := reporting.AnalyticsPeriods[0]
		if raw := q.Get("days"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": reporting.ErrBadReportDays.Error()})
				return
			}
			days = n
		}

		rep, err := reports.DriverReport(r.Context(), q.Get("date"), days, nil)
		switch {
		case errors.Is(err, reporting.ErrBadReportDate), errors.Is(err, reporting.ErrBadReportDays):
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		case errors.Is(err, reporting.ErrNoSchedule):
			httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		case err != nil:
			slog.Error("reports: work out a driver report", "date", q.Get("date"), "days", days, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, rep)
	}
}

// writeServiceReportCSV writes the report's route rows. Route ids and names
// come from the agency's GTFS, text no one here checked, so they are escaped
// against formula injection like any other free text in a CSV export.
func writeServiceReportCSV(w http.ResponseWriter, rep *reporting.ServiceReport) {
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="service-report-%s.csv"`, rep.Date))
	w.WriteHeader(http.StatusOK)

	writer := csv.NewWriter(w)
	if err := writer.Write(serviceReportCSVHeader); err != nil {
		slog.Error("reports: write CSV header", "date", rep.Date, "error", err)
		return
	}
	for _, route := range rep.Routes {
		record := []string{
			rep.Date,
			sanitizeCSVCell(route.RouteID),
			sanitizeCSVCell(route.ShortName),
			sanitizeCSVCell(route.LongName),
			strconv.Itoa(route.TripsScheduled),
			strconv.Itoa(route.TripsRun),
			strconv.Itoa(route.StopsOnTime),
			strconv.Itoa(route.StopsEarly),
			strconv.Itoa(route.StopsLate),
			strconv.Itoa(route.StopsUnknown),
			PercentCell(route.OnTimePercent),
			PercentCell(route.UnknownPercent),
		}
		if err := writer.Write(record); err != nil {
			slog.Error("reports: write CSV record", "date", rep.Date, "error", err)
			return
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		slog.Error("reports: flush CSV response", "date", rep.Date, "error", err)
	}
}

// PercentCell is a percentage to one decimal place, as the page shows it, or
// "" when there is none.
func PercentCell(p *float64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'f', 1, 64)
}
