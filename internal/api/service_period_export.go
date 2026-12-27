package api

import (
	"encoding/csv"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
)

type servicePeriodReport struct {
	FirstDate string             `json:"first_date"`
	Date      string             `json:"date"`
	Days      int                `json:"days"`
	Rows      []servicePeriodRow `json:"rows"`
}

type servicePeriodRow struct {
	Date           string   `json:"date"`
	RouteID        string   `json:"route_id"`
	ShortName      string   `json:"short_name"`
	LongName       string   `json:"long_name"`
	TripsScheduled int      `json:"trips_scheduled"`
	TripsRun       int      `json:"trips_run"`
	StopsOnTime    int      `json:"stops_on_time"`
	StopsEarly     int      `json:"stops_early"`
	StopsLate      int      `json:"stops_late"`
	StopsUnknown   int      `json:"stops_unknown"`
	OnTimePercent  *float64 `json:"on_time_percent"`
	UnknownPercent *float64 `json:"unknown_percent"`
	GapsJudged     int      `json:"gaps_judged"`
	Bunched        int      `json:"bunched"`
	LongGaps       int      `json:"long_gaps"`
	GapsUnknown    int      `json:"gaps_unknown"`
	ExtraWaitS     *int     `json:"extra_wait_s"`
}

func serveServicePeriod(w http.ResponseWriter, r *http.Request, reports *reporting.ServiceReporter, date, format string, days int) {
	ix := reports.Index()
	if ix == nil {
		serviceReportFailed(w, date, reporting.ErrNoSchedule)
		return
	}
	last, err := reports.ReportDay(ix, date)
	if serviceReportFailed(w, date, err) {
		return
	}
	totals, err := reports.PeriodTotals(r.Context(), last, days, nil)
	if serviceReportFailed(w, date, err) {
		return
	}
	period := servicePeriodReport{
		FirstDate: last.AddDate(0, 0, 1-days).Format(reporting.ReportDateLayout),
		Date:      last.Format(reporting.ReportDateLayout),
		Days:      days,
		Rows:      make([]servicePeriodRow, 0),
	}
	for _, day := range totals {
		for _, route := range day.Routes {
			c := route.AllCounts()
			period.Rows = append(period.Rows, servicePeriodRow{
				Date: day.Date, RouteID: route.RouteID, ShortName: route.ShortName, LongName: route.LongName,
				TripsScheduled: c.Scheduled, TripsRun: c.Run, StopsOnTime: c.OnTime, StopsEarly: c.Early,
				StopsLate: c.Late, StopsUnknown: c.Unknown,
				OnTimePercent: c.Measure(reporting.MetricOnTime), UnknownPercent: c.Measure(reporting.MetricNoReport),
				GapsJudged: c.Gaps.Gaps, Bunched: c.Gaps.Bunched, LongGaps: c.Gaps.LongGaps,
				GapsUnknown: c.Gaps.Unknown, ExtraWaitS: c.Gaps.ExtraWait(),
			})
		}
	}
	if format == "json" {
		httpx.WriteJSON(w, http.StatusOK, period)
		return
	}
	writeServicePeriodCSV(w, period)
}

func writeServicePeriodCSV(w http.ResponseWriter, period servicePeriodReport) {
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="service-report-%s-to-%s.csv"`, period.FirstDate, period.Date))
	w.WriteHeader(http.StatusOK)

	writer := csv.NewWriter(w)
	header := append(slices.Clone(serviceReportCSVHeader), "gaps_judged", "bunched", "long_gaps", "gaps_unknown", "extra_wait_s")
	if err := writer.Write(header); err != nil {
		slog.Error("reports: write period CSV header", "date", period.Date, "error", err)
		return
	}
	for _, route := range period.Rows {
		extraWait := ""
		if route.ExtraWaitS != nil {
			extraWait = strconv.Itoa(*route.ExtraWaitS)
		}
		row := []string{
			route.Date, httpx.CSVText(route.RouteID), httpx.CSVText(route.ShortName), httpx.CSVText(route.LongName),
			strconv.Itoa(route.TripsScheduled), strconv.Itoa(route.TripsRun), strconv.Itoa(route.StopsOnTime),
			strconv.Itoa(route.StopsEarly), strconv.Itoa(route.StopsLate), strconv.Itoa(route.StopsUnknown),
			PercentCell(route.OnTimePercent), PercentCell(route.UnknownPercent),
			strconv.Itoa(route.GapsJudged), strconv.Itoa(route.Bunched), strconv.Itoa(route.LongGaps),
			strconv.Itoa(route.GapsUnknown), extraWait,
		}
		if err := writer.Write(row); err != nil {
			slog.Error("reports: write period CSV row", "date", route.Date, "error", err)
			return
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		slog.Error("reports: flush period CSV", "date", period.Date, "error", err)
	}
}
