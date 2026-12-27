package api

import (
	"encoding/csv"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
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

// driverReportCSVHeader names the driver CSV's columns: the driver rows of
// the JSON report, one per line, with the comparison's fields after them.
var driverReportCSVHeader = []string{
	"first_date", "date", "user_id", "driver_name", "trips_run",
	"stops_on_time", "stops_early", "stops_late", "stops_unknown", "on_time_percent", "unknown_percent",
	"first_stops_on_time", "first_stops_early", "first_stops_late",
	"comparison", "compared_trips", "compared_stops", "others_stops",
	"compared_on_time_percent", "others_on_time_percent", "difference_points", "marked",
}

// reportFormat is the format a report was asked for in, json when none is
// named. It answers a format it does not know itself and returns false.
func reportFormat(w http.ResponseWriter, q url.Values) (string, bool) {
	format := q.Get("format")
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "format must be json or csv"})
		return "", false
	}
	return format, true
}

// HandleServiceReport serves one service day's report as JSON or CSV, or a
// longer Analytics period with one row per route and service day.
func HandleServiceReport(reports *reporting.ServiceReporter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		format, ok := reportFormat(w, q)
		if !ok {
			return
		}

		date := q.Get("date")
		days := 1
		if raw := q.Get("days"); raw != "" {
			var err error
			days, err = strconv.Atoi(raw)
			if err != nil || days != 1 && !slices.Contains(reporting.AnalyticsPeriods, days) {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": reporting.ErrBadReportDays.Error()})
				return
			}
		}
		if days != 1 {
			if q.Get("format") == "" {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "a multi-day report requires format=json or format=csv"})
				return
			}
			serveServicePeriod(w, r, reports, date, format, days)
			return
		}

		rep, err := reports.Report(r.Context(), date)
		if serviceReportFailed(w, date, err) {
			return
		}

		if format == "csv" {
			writeServiceReportCSV(w, rep)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, rep)
	}
}

func serviceReportFailed(w http.ResponseWriter, date string, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, reporting.ErrBadReportDate):
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, reporting.ErrNoSchedule), errors.Is(err, reporting.ErrReporterStopped):
		httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
	default:
		slog.Error("reports: work out a service report", "date", date, "error", err)
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
	}
	return true
}

// HandleDriverReport serves the drivers of a period: who ran which trips
// over the days that end on a date, and how each kept to the timetable
// beside the other drivers on the same routes and hours. It is JSON, or
// with format=csv its driver rows as a CSV download.
func HandleDriverReport(reports *reporting.ServiceReporter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		format, ok := reportFormat(w, q)
		if !ok {
			return
		}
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
		case errors.Is(err, reporting.ErrNoSchedule), errors.Is(err, reporting.ErrReporterStopped):
			httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		case err != nil:
			slog.Error("reports: work out a driver report", "date", q.Get("date"), "days", days, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		if format == "csv" {
			writeDriverReportCSV(w, rep)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, rep)
	}
}

// driverReportFilename names the CSV by its period: one date for a day, the
// first and last for longer.
func driverReportFilename(rep *reporting.DriverPeriodReport) string {
	if rep.Days == 1 {
		return fmt.Sprintf("driver-report-%s.csv", rep.Date)
	}
	return fmt.Sprintf("driver-report-%s-to-%s.csv", rep.FirstDate, rep.Date)
}

// writeDriverReportCSV writes the report's driver rows. A driver's name is
// text an admin typed, so it is escaped against formula injection like any
// other free text in a CSV export.
func writeDriverReportCSV(w http.ResponseWriter, rep *reporting.DriverPeriodReport) {
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, driverReportFilename(rep)))
	w.WriteHeader(http.StatusOK)

	writer := csv.NewWriter(w)
	if err := writer.Write(driverReportCSVHeader); err != nil {
		slog.Error("reports: write driver CSV header", "date", rep.Date, "error", err)
		return
	}
	for _, d := range rep.Drivers {
		c := d.Comparison
		record := []string{
			rep.FirstDate,
			rep.Date,
			strconv.FormatInt(d.UserID, 10),
			httpx.CSVText(d.DriverName),
			strconv.Itoa(d.TripsRun),
			strconv.Itoa(d.StopsOnTime),
			strconv.Itoa(d.StopsEarly),
			strconv.Itoa(d.StopsLate),
			strconv.Itoa(d.StopsUnknown),
			PercentCell(d.OnTimePercent),
			PercentCell(d.UnknownPercent),
			strconv.Itoa(d.FirstStopsOnTime),
			strconv.Itoa(d.FirstStopsEarly),
			strconv.Itoa(d.FirstStopsLate),
			c.Status,
			strconv.Itoa(c.Trips),
			strconv.Itoa(c.Stops),
			strconv.Itoa(c.OthersStops),
			PercentCell(c.OnTimePercent),
			PercentCell(c.OthersOnTimePercent),
			PercentCell(c.DifferencePoints),
			strconv.FormatBool(c.Marked),
		}
		if err := writer.Write(record); err != nil {
			slog.Error("reports: write driver CSV record", "date", rep.Date, "error", err)
			return
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		slog.Error("reports: flush driver CSV response", "date", rep.Date, "error", err)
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
			httpx.CSVText(route.RouteID),
			httpx.CSVText(route.ShortName),
			httpx.CSVText(route.LongName),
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
