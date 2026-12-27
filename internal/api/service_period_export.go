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

func serveServicePeriodCSV(w http.ResponseWriter, r *http.Request, reports *reporting.ServiceReporter, date string, days int) {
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
	start := last.AddDate(0, 0, 1-days).Format(reporting.ReportDateLayout)
	end := last.Format(reporting.ReportDateLayout)
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="service-report-%s-to-%s.csv"`, start, end))
	w.WriteHeader(http.StatusOK)

	writer := csv.NewWriter(w)
	header := append(slices.Clone(serviceReportCSVHeader), "gaps_judged", "bunched", "long_gaps", "gaps_unknown", "extra_wait_s")
	if err := writer.Write(header); err != nil {
		slog.Error("reports: write period CSV header", "date", end, "error", err)
		return
	}
	for _, day := range totals {
		for _, route := range day.Routes {
			c := route.AllCounts()
			extraWait := ""
			if seconds := c.Gaps.ExtraWait(); seconds != nil {
				extraWait = strconv.Itoa(*seconds)
			}
			row := []string{
				day.Date, httpx.CSVText(route.RouteID), httpx.CSVText(route.ShortName), httpx.CSVText(route.LongName),
				strconv.Itoa(c.Scheduled), strconv.Itoa(c.Run), strconv.Itoa(c.OnTime),
				strconv.Itoa(c.Early), strconv.Itoa(c.Late), strconv.Itoa(c.Unknown),
				PercentCell(c.Measure(reporting.MetricOnTime)), PercentCell(c.Measure(reporting.MetricNoReport)),
				strconv.Itoa(c.Gaps.Gaps), strconv.Itoa(c.Gaps.Bunched), strconv.Itoa(c.Gaps.LongGaps),
				strconv.Itoa(c.Gaps.Unknown), extraWait,
			}
			if err := writer.Write(row); err != nil {
				slog.Error("reports: write period CSV row", "date", day.Date, "error", err)
				return
			}
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		slog.Error("reports: flush period CSV", "date", end, "error", err)
	}
}
