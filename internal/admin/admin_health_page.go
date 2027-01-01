package admin

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// healthPageRefresh is how often, in seconds, the Feed health page reloads
// itself (reloadData). The counts are per minute, so reloading faster shows
// nothing new.
const healthPageRefresh = "60"

// healthChartHeight is the height the page's two bar charts are drawn at.
const healthChartHeight = 130

// healthHeadline is the page's one sentence. Reports the server turned away
// are a fact about the phones, not an alarm, until they outnumber the ones it
// took; a request the server failed is the server's own fault.
func healthHeadline(p feedhealth.HealthPeriod) string {
	failed := p.Reports.ServerError + p.Feed.ServerError
	switch {
	case failed == 1:
		return "The server failed 1 request in the last hour"
	case failed > 0:
		return fmt.Sprintf("The server failed %d requests in the last hour", failed)
	case p.Reports.Rejected() > p.Reports.Accepted:
		return "Most reports were rejected in the last hour"
	case p.Reports.Total()+p.Feed.Total() == 0:
		return "Nothing has come in during the last hour"
	}
	return "Reports and the feed are healthy"
}

// healthMinuteRow is one row of the Feed health page's per-minute table.
type healthMinuteRow struct {
	Minute  string
	Reports feedhealth.ReportOutcomes
	Feed    feedhealth.FeedOutcomes
}

// healthHourRow is one row of the Feed health page's per-hour table.
type healthHourRow struct {
	Hour     string
	Vehicles int
	Reports  feedhealth.ReportOutcomes
	Feed     feedhealth.FeedOutcomes
}

// healthRangeLink is one of the hours section's two periods.
type healthRangeLink struct {
	Label   string
	URL     string
	Current bool
}

// healthHoursSection is the hours section of the Feed health page: the last
// day or week, from the hours saved and the one in progress.
type healthHoursSection struct {
	// Period is "24 hours" or "7 days", as the headings and charts name it.
	Period string
	Range  []healthRangeLink
	CSVURL string
	// Error is set, and the rest empty, when the saved hours could not be
	// read.
	Error    string
	Total    feedhealth.HealthPeriod
	Reports  barChartView
	Vehicles barChartView
	Fetches  barChartView
	// Rows are newest first, as the minutes are.
	Rows []healthHourRow
}

func newHealthHoursSection(snap feedhealth.FeedHealthResponse, days int) healthHoursSection {
	section := healthHoursSection{
		Period: "24 hours",
		Range: []healthRangeLink{
			{Label: "24 hours", URL: "/admin/health", Current: days == 1},
			{Label: "7 days", URL: "/admin/health?days=7", Current: days == 7},
		},
		Error:  snap.HoursError,
		CSVURL: "/admin/health/hourly.csv?days=" + strconv.Itoa(days),
	}
	// An hour of the week is named with its day, since 24 of them share each
	// time of day.
	layout := "15:04"
	if days == 7 {
		section.Period, layout = "7 days", "Jan 2 15:04"
	}
	if section.Error != "" {
		return section
	}
	reports := make([]chartBar, 0, len(snap.Hours))
	vehicles := make([]chartBar, 0, len(snap.Hours))
	fetches := make([]chartBar, 0, len(snap.Hours))
	var total feedhealth.HealthCounts
	for _, h := range snap.Hours {
		label := h.Hour.UTC().Format(layout)
		reports = append(reports, chartBar{Label: label, Value: h.Reports.Accepted, Warn: h.Reports.Rejected()})
		vehicles = append(vehicles, chartBar{Label: label, Value: uint64(h.Vehicles)})
		fetches = append(fetches, chartBar{Label: label, Value: h.Feed.Served})
		total.Add(feedhealth.CountsOf(h))
	}
	section.Total = feedhealth.NewHealthPeriod(total)
	section.Rows = make([]healthHourRow, 0, len(snap.Hours))
	for i := len(snap.Hours) - 1; i >= 0; i-- {
		h := snap.Hours[i]
		section.Rows = append(section.Rows, healthHourRow{Hour: h.Hour.UTC().Format(layout), Vehicles: h.Vehicles, Reports: h.Reports, Feed: h.Feed})
	}
	over := " an hour over the last " + section.Period
	section.Reports = newBarChart(reports, barChartOptions{
		Name: "Location reports" + over, Height: healthChartHeight, Unit: "accepted", WarnUnit: "rejected", Peak: "Most in an hour",
	})
	section.Vehicles = newBarChart(vehicles, barChartOptions{
		Name: "Vehicles reporting" + over, Height: healthChartHeight, Unit: "reporting", Peak: "Most in an hour",
	})
	section.Fetches = newBarChart(fetches, barChartOptions{
		Name: "Feed fetches served" + over, Height: healthChartHeight, Unit: "served", Peak: "Most in an hour",
	})
	return section
}

// healthPageData is what the Feed health page renders: the hour newest first,
// since that is the minute an operator is looking for, and the last days'
// hours.
func healthPageData(snap feedhealth.FeedHealthResponse, days int) map[string]interface{} {
	rows := make([]healthMinuteRow, 0, len(snap.Minutes))
	for i := len(snap.Minutes) - 1; i >= 0; i-- {
		m := snap.Minutes[i]
		rows = append(rows, healthMinuteRow{
			Minute:  m.Minute.UTC().Format("15:04"),
			Reports: m.Reports,
			Feed:    m.Feed,
		})
	}
	fetches := make([]chartBar, 0, len(snap.Minutes))
	vehicles := make([]chartBar, 0, len(snap.Minutes))
	for _, m := range snap.Minutes {
		fetches = append(fetches, chartBar{Label: m.Minute.UTC().Format("15:04"), Value: m.Feed.Served})
		vehicles = append(vehicles, chartBar{Label: m.Minute.UTC().Format("15:04"), Value: uint64(m.Vehicles)})
	}
	return map[string]interface{}{
		"Title":    "Feed health",
		"Page":     "health",
		"Headline": healthHeadline(snap.LastHour),
		"Since":    formatTripTimestamp(snap.Since),
		"Summary":  feedhealth.NewHealthSummary(snap),
		"LastHour": snap.LastHour,
		"Total":    snap.Total,
		"Minutes":  rows,
		"Hours":    newHealthHoursSection(snap, days),
		"Reports":  reportsPerMinuteChart(snap, time.UTC, healthChartHeight),
		"Vehicles": newBarChart(vehicles, barChartOptions{
			Name:   "Vehicles reporting a minute over the last hour",
			Height: healthChartHeight,
			Unit:   "reporting",
			Peak:   "Most in a minute",
		}),
		"Fetches": newBarChart(fetches, barChartOptions{
			Name:   "Feed fetches served a minute over the last hour",
			Height: healthChartHeight,
			Unit:   "served",
			Peak:   "Most in a minute",
		}),
	}
}

type healthRouteGeometry struct {
	Route      tripRoute
	Trips      int
	StopShapes int
}

type healthScheduleGeometry struct {
	Trips      int
	StopShapes int
	Routes     []healthRouteGeometry
}

func scheduleGeometry(ix *rider.Index) *healthScheduleGeometry {
	if ix == nil {
		return nil
	}
	stats := ix.Stats()
	if stats.StopShapes == 0 {
		return nil
	}
	coverage := ix.ShapeCoverage()
	g := &healthScheduleGeometry{
		Trips: stats.Trips, StopShapes: stats.StopShapes,
		Routes: make([]healthRouteGeometry, 0, len(coverage)),
	}
	for _, row := range coverage {
		g.Routes = append(g.Routes, healthRouteGeometry{
			Route: routeBadge(ix, row.RouteID), Trips: row.Trips, StopShapes: row.StopShapes,
		})
	}
	return g
}

// healthPage renders the last hour of report and feed counts, per minute, the
// last day's or week's per hour, and the totals since the server started. Any
// ?days but 7 is the day, as the Analytics page opens on its default for a
// period it does not know.
func (ui *AdminUI) healthPage(w http.ResponseWriter, r *http.Request) {
	days, ok := feedhealth.ParseHealthDays(r)
	if !ok {
		days = 1
	}
	data := healthPageData(ui.health.Report(r.Context(), days), days)
	if ui.reports != nil {
		data["ScheduleGeometry"] = scheduleGeometry(ui.reports.Index())
	}
	ui.renderAdmin(w, r, http.StatusOK, "health.html", reloadData(r, healthPageRefresh, data))
}
