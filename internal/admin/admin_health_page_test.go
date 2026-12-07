package admin

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth/feedhealthtest"
	"github.com/OneBusAway/vehicle-positions/web"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthHeadline(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    feedhealth.HealthPeriod
		want string
	}{
		{"nothing at all", feedhealth.HealthPeriod{}, "Nothing has come in during the last hour"},
		{"reports and fetches", feedhealth.HealthPeriod{Reports: feedhealth.ReportOutcomes{Accepted: 9}, Feed: feedhealth.FeedOutcomes{Served: 3}}, "Reports and the feed are healthy"},
		{"a few turned away", feedhealth.HealthPeriod{Reports: feedhealth.ReportOutcomes{Accepted: 9, Invalid: 2, RateLimited: 2}}, "Reports and the feed are healthy"},
		{"as many turned away as taken", feedhealth.HealthPeriod{Reports: feedhealth.ReportOutcomes{Accepted: 4, Invalid: 4}}, "Reports and the feed are healthy"},
		{"more turned away than taken", feedhealth.HealthPeriod{Reports: feedhealth.ReportOutcomes{Accepted: 4, Unauthorized: 5}}, "Most reports were rejected in the last hour"},
		{"only refused fetches", feedhealth.HealthPeriod{Feed: feedhealth.FeedOutcomes{Refused: 3}}, "Reports and the feed are healthy"},
		{"one failed", feedhealth.HealthPeriod{Reports: feedhealth.ReportOutcomes{Accepted: 9}, Feed: feedhealth.FeedOutcomes{ServerError: 1}}, "The server failed 1 request in the last hour"},
		{"several failed", feedhealth.HealthPeriod{Reports: feedhealth.ReportOutcomes{Accepted: 1, ServerError: 2, Invalid: 9}, Feed: feedhealth.FeedOutcomes{ServerError: 1}}, "The server failed 3 requests in the last hour"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, healthHeadline(tc.p))
		})
	}
}

func TestHealthPageData_NewestMinuteFirst(t *testing.T) {
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	h := feedhealth.NewFeedHealth(clock.Now)
	feedhealthtest.Record(h, feedhealth.HealthReports, http.StatusCreated)
	clock.Advance(2 * time.Minute)
	feedhealthtest.Record(h, feedhealth.HealthReports, http.StatusBadRequest)

	data := healthPageData(h.Snapshot(), 1)
	rows, ok := data["Minutes"].([]healthMinuteRow)
	require.True(t, ok)
	require.Len(t, rows, 60)
	assert.Equal(t, "09:17", rows[0].Minute)
	assert.Equal(t, feedhealth.ReportOutcomes{Invalid: 1}, rows[0].Reports)
	assert.Equal(t, "09:16", rows[1].Minute)
	assert.Equal(t, "09:15", rows[2].Minute)
	assert.Equal(t, feedhealth.ReportOutcomes{Accepted: 1}, rows[2].Reports)
	assert.Equal(t, "08:18", rows[59].Minute)
	assert.Equal(t, "2026-11-14 09:15 UTC", data["Since"])
}

// renderHealthContent renders the Feed health view's content block, without
// the layout, from the same snapshot the JSON endpoint serves, with the last
// 24 hours.
func renderHealthContent(t *testing.T, snap feedhealth.FeedHealthResponse) string {
	t.Helper()
	tmpl, err := template.New("").Funcs(template.FuncMap{"asset": embeddedAssets(t).url}).ParseFS(web.Files, "templates/layout/parts.html", "templates/views/health.html")
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&buf, "content", healthPageData(snap, 1)))
	return buf.String()
}

func healthCellTexts(cells []admintest.HealthCell) []string {
	texts := make([]string, 0, len(cells))
	for _, c := range cells {
		texts = append(texts, c.Text)
	}
	return texts
}

func TestHealthPage_AgreesWithTheJSON(t *testing.T) {
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	h := feedhealth.NewFeedHealth(clock.Now)
	// Distinct counts per outcome, so a column swapped in the template shows.
	statuses := []struct {
		endpoint feedhealth.HealthEndpoint
		status   int
		times    int
	}{
		{feedhealth.HealthReports, http.StatusCreated, 9},
		{feedhealth.HealthReports, http.StatusBadRequest, 1},
		{feedhealth.HealthReports, http.StatusUnauthorized, 2},
		{feedhealth.HealthReports, http.StatusTooManyRequests, 3},
		{feedhealth.HealthReports, http.StatusInternalServerError, 4},
		{feedhealth.HealthFeed, http.StatusOK, 8},
		{feedhealth.HealthFeed, http.StatusUnauthorized, 5},
		{feedhealth.HealthFeed, http.StatusBadRequest, 6},
		{feedhealth.HealthFeed, http.StatusServiceUnavailable, 7},
	}
	for _, s := range statuses {
		for range s.times {
			feedhealthtest.Record(h, s.endpoint, s.status)
		}
	}
	// Two live reports the server ignored, their fix too coarse.
	feedhealthtest.SendReport(t, h, "/api/v1/locations", "bus-1", http.StatusOK)
	feedhealthtest.SendReport(t, h, "/api/v1/locations", "bus-1", http.StatusOK)
	// One more report in the next minute, so the hour and the total differ
	// from any single minute.
	clock.Advance(time.Minute)
	feedhealthtest.Record(h, feedhealth.HealthReports, http.StatusCreated)

	snap := h.Report(context.Background(), 1)
	page := renderHealthContent(t, snap)

	summary := admintest.HealthTableRows(t, page, "health-summary")
	require.Len(t, summary, 10)
	want := []string{
		admintest.HealthCountText(snap.LastHour.Reports.Accepted), admintest.HealthCountText(snap.LastHour.Reports.Ignored),
		admintest.HealthCountText(snap.LastHour.Reports.Invalid), admintest.HealthCountText(snap.LastHour.Reports.Unauthorized),
		admintest.HealthCountText(snap.LastHour.Reports.RateLimited), admintest.HealthCountText(snap.LastHour.Reports.ServerError),
		admintest.HealthCountText(snap.LastHour.Feed.Served), admintest.HealthCountText(snap.LastHour.Feed.Refused), admintest.HealthCountText(snap.LastHour.Feed.Invalid), admintest.HealthCountText(snap.LastHour.Feed.ServerError),
	}
	assert.Equal(t, []string{"10", "2", "1", "2", "3", "4", "8", "5", "6", "7"}, want)
	// The outcome's name has no class, so the two counts are the cells read.
	assert.Equal(t, want, admintest.HealthColumn(summary, 0))
	assert.Equal(t, want, admintest.HealthColumn(summary, 1), "the hour is the only one of the day with counts")
	assert.Equal(t, want, admintest.HealthColumn(summary, 2), "the server started within the hour, so the total is the hour")

	rows := admintest.HealthTableRows(t, page, "health-minutes")
	require.Len(t, rows, 60)
	assert.Equal(t, []string{"09:16", "1", "0", "0", "0", "0", "0", "0", "0", "0", "0"}, healthCellTexts(rows[0]))
	assert.Equal(t, []string{"09:15", "9", "2", "1", "2", "3", "4", "8", "5", "6", "7"}, healthCellTexts(rows[1]))

	// A rejection stands out in the minute it happened, and only then.
	assert.Equal(t, "num right tone-warn strong", rows[1][3].Class)
	assert.Equal(t, "num right muted", rows[0][3].Class)
	// An ignored report is not a rejection: it shows, without the warning.
	assert.Equal(t, "num right", rows[1][2].Class)
	assert.Equal(t, "num right muted", rows[0][2].Class)
	assert.Contains(t, page, `<span class="tile-value tone-warn"><span class="count-up" data-count="10">10</span>`)

	assert.Contains(t, page, "2026-11-14 09:15 UTC")
	assert.Contains(t, page, `<h2 class="h1">The server failed 11 requests in the last hour</h2>`)
	assert.Contains(t, page, `<span class="count-up" data-count="10">10</span></span><span class="tile-note">Under 1 a minute</span>`)
	// 10 rejected of 22 sent: the two ignored reports are reports too.
	assert.Contains(t, page, `<span class="count-up" data-count="10">10</span></span><span class="tile-note">45.5% of reports, mostly server error</span>`)
	assert.Contains(t, page, `<span class="count-up" data-count="8">8</span></span><span class="tile-note">Last one at 09:15 UTC</span>`)
	assert.Contains(t, page, `<span class="count-up" data-count="5">5</span></span><span class="tile-note">Missing or bad API key</span>`)
	assert.Contains(t, page, `role="img" aria-label="Location reports a minute over the last hour: 60 bars, the highest 19"`)
	assert.Contains(t, page, `data-tip="09:15|9 accepted, 10 rejected"`)
	assert.Contains(t, page, `role="img" aria-label="Feed fetches served a minute over the last hour: 60 bars, the highest 8"`)
	assert.Contains(t, page, `data-tip="09:15|8 served"`)
	assert.Contains(t, page, "Most in a minute: 19")
}

func TestHealthPage_NoReports(t *testing.T) {
	page := renderHealthContent(t, feedhealth.NewFeedHealth(feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart).Now).Snapshot())
	assert.Contains(t, page, `<h2 class="h1">Nothing has come in during the last hour</h2>`)
	assert.Contains(t, page, `<span class="tile-label">Vehicles reporting</span><span class="tile-value"><span class="count-up" data-count="0">0</span></span><span class="tile-note">None in the last hour</span>`)
	assert.Contains(t, page, `aria-label="Vehicles reporting a minute over the last hour: 60 bars, the highest 0"`, "an empty hour still draws the chart")
	assert.Contains(t, page, `<span class="tile-value"><span class="count-up" data-count="0">0</span></span><span class="tile-note">No reports in the last hour</span>`, "nothing rejected is not amber")
	assert.Contains(t, page, `<span class="tile-note">None in the last hour</span>`)
	assert.Len(t, admintest.HealthTableRows(t, page, "health-minutes"), 60)
}

// TestHealthPage_VehiclesReporting: the tile is the last full minute's count
// and the chart the hour's, both from the vehicles whose reports were
// accepted. A restarted server starts the minutes again.
func TestHealthPage_VehiclesReporting(t *testing.T) {
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	health := feedhealth.NewFeedHealth(clock.Now)
	for _, vehicle := range []string{"bus-1", "bus-2", "bus-3", "bus-1"} {
		feedhealthtest.SendReport(t, health, "/api/v1/locations", vehicle, http.StatusCreated)
	}
	clock.Advance(time.Minute)
	feedhealthtest.SendReport(t, health, "/api/v1/locations", "bus-1", http.StatusCreated)

	page := renderHealthContent(t, health.Snapshot())
	assert.Contains(t, page, `<span class="tile-label">Vehicles reporting</span><span class="tile-value"><span class="count-up" data-count="3">3</span></span><span class="tile-note">Last full minute, at 09:15 UTC</span>`)
	assert.Contains(t, page, `<h3 id="health-vehicles" style="flex:1">Vehicles reporting per minute</h3>`)
	assert.Contains(t, page, `aria-label="Vehicles reporting a minute over the last hour: 60 bars, the highest 3"`)
	assert.Contains(t, page, `data-tip="09:15|3 reporting"`)
	assert.Contains(t, page, `data-tip="09:16|1 reporting"`)
	assert.Contains(t, page, `data-tip="09:14|0 reporting"`)
	assert.Contains(t, page, "Most in a minute: 3")
	assert.Contains(t, page, "Each hour is saved when it closes, so the last day is kept through a restart; the totals count from the server's start at")
	assert.NotContains(t, page, "A restart starts the counts again.")

	restarted := renderHealthContent(t, feedhealth.NewFeedHealth(clock.Now).Snapshot())
	assert.Contains(t, restarted, `<span class="tile-label">Vehicles reporting</span><span class="tile-value"><span class="count-up" data-count="0">0</span></span><span class="tile-note">None in the last hour</span>`)
	assert.NotContains(t, restarted, `|1 reporting"`)
}

// TestDashboard_FeedHealth: the Overview's report card and its Feed line are
// the last hour's counts, with a way through to the Feed health page.
func TestDashboard_FeedHealth(t *testing.T) {
	tests := []struct {
		name     string
		record   func(h *feedhealth.FeedHealth)
		contains []string
	}{
		{
			name:   "nothing yet",
			record: func(h *feedhealth.FeedHealth) {},
			contains: []string{
				`</i>0 accepted</span>`,
				`</i>0 rejected</span>`,
				`No fetches in the last hour`,
				`<span class="pill plain">Idle</span>`,
			},
		},
		{
			name: "rejections and refused fetches",
			record: func(h *feedhealth.FeedHealth) {
				for range 3 {
					feedhealthtest.Record(h, feedhealth.HealthReports, http.StatusCreated)
				}
				feedhealthtest.Record(h, feedhealth.HealthReports, http.StatusTooManyRequests)
				feedhealthtest.Record(h, feedhealth.HealthFeed, http.StatusOK)
				feedhealthtest.Record(h, feedhealth.HealthFeed, http.StatusUnauthorized)
				feedhealthtest.Record(h, feedhealth.HealthFeed, http.StatusInternalServerError)
			},
			contains: []string{
				`</i>3 accepted</span>`,
				`</i>1 rejected</span>`,
				`Most in a minute: 4`,
				`data-tip="` + feedhealthtest.HealthTestStart.UTC().Format("15:04") + `|3 accepted, 1 rejected"`,
				`1 fetch served in the last hour, last at ` + feedhealthtest.HealthTestStart.UTC().Format("15:04"),
				`<span class="pill pill-warn">Errors</span>`,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ui := newTestAdminUI(t)
			ui.stats = &fakeAdminStats{vehicles: 1, drivers: 1}
			ui.health = feedhealth.NewFeedHealth(feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart).Now)
			tc.record(ui.health)
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)

			req := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
			req.AddCookie(admintest.CookieFor(t, "admin"))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)

			body := w.Body.String()
			assert.Contains(t, body, `<a class="line-row system" href="/admin/health">`)
			for _, s := range tc.contains {
				assert.Contains(t, body, s)
			}
		})
	}
}

// The report card is the last hour, not the total since the server started.
func TestDashboard_FeedHealthIsTheLastHour(t *testing.T) {
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	ui := newTestAdminUI(t)
	ui.stats = &fakeAdminStats{vehicles: 1, drivers: 1}
	ui.health = feedhealth.NewFeedHealth(clock.Now)
	for range 5 {
		feedhealthtest.Record(ui.health, feedhealth.HealthReports, http.StatusCreated)
	}
	clock.Advance(time.Hour)
	feedhealthtest.Record(ui.health, feedhealth.HealthReports, http.StatusCreated)
	feedhealthtest.Record(ui.health, feedhealth.HealthReports, http.StatusBadRequest)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	body := w.Body.String()
	assert.Contains(t, body, `</i>1 accepted</span>`)
	assert.Contains(t, body, `</i>1 rejected</span>`)
}

// TestHealthPage_LastDay: the hours section draws the last 24 hours from the
// saved rows and the hour in progress from memory, every hour with a bar and
// a row, an hour with nothing saved at zero.
func TestHealthPage_LastDay(t *testing.T) {
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	store := feedhealthtest.NewFakeHourStore()
	earlier := feedhealthtest.HealthTestHour.Add(-2 * time.Hour)
	store.Rows[earlier] = feedhealth.HealthHour{
		Hour:     earlier,
		Reports:  feedhealth.ReportOutcomes{Accepted: 300, Ignored: 7, Invalid: 4, Unauthorized: 1},
		Feed:     feedhealth.FeedOutcomes{Served: 120, Refused: 2},
		Vehicles: 6,
	}
	h := feedhealthtest.NewStoredFeedHealth(t, clock, store)
	feedhealthtest.SendReport(t, h, "/api/v1/locations", "bus-1", http.StatusCreated)
	feedhealthtest.Record(h, feedhealth.HealthFeed, http.StatusOK)

	page := renderHealthContent(t, h.Report(context.Background(), 1))

	assert.Contains(t, page, `<h3 id="health-hours" class="h2" style="flex:1;margin:0">Last 24 hours</h3>`)
	assert.Contains(t, page, `<a href="/admin/health" aria-current="true">24 hours</a><a href="/admin/health?days=7">7 days</a>`)
	assert.Contains(t, page, `aria-label="Location reports an hour over the last 24 hours: 24 bars, the highest 305"`)
	assert.Contains(t, page, `data-tip="07:00|300 accepted, 5 rejected"`)
	assert.Contains(t, page, `data-tip="08:00|0 accepted"`, "an hour with no row is a zero bar")
	assert.Contains(t, page, `data-tip="09:00|1 accepted"`, "the hour in progress, from memory")
	assert.Contains(t, page, `aria-label="Vehicles reporting an hour over the last 24 hours: 24 bars, the highest 6"`)
	assert.Contains(t, page, `data-tip="07:00|6 reporting"`)
	assert.Contains(t, page, `aria-label="Feed fetches served an hour over the last 24 hours: 24 bars, the highest 120"`)
	assert.Contains(t, page, `data-tip="09:00|1 served"`)
	assert.Contains(t, page, "Show the last 24 hours hour by hour")

	rows := admintest.HealthTableRows(t, page, "health-hours-table")
	require.Len(t, rows, 24)
	assert.Equal(t, []string{"09:00", "1", "1", "0", "0", "0", "0", "0", "1", "0", "0", "0"}, healthCellTexts(rows[0]), "newest first")
	assert.Equal(t, []string{"08:00", "0", "0", "0", "0", "0", "0", "0", "0", "0", "0", "0"}, healthCellTexts(rows[1]))
	assert.Equal(t, []string{"07:00", "6", "300", "7", "4", "1", "0", "0", "120", "2", "0", "0"}, healthCellTexts(rows[2]))
	assert.Equal(t, "num right tone-warn strong", rows[2][4].Class, "a rejection stands out in its hour")
	assert.Equal(t, "10:00", healthCellTexts(rows[23])[0])

	summary := admintest.HealthTableRows(t, page, "health-summary")
	assert.Equal(t, []string{"301", "7", "4", "1", "0", "0", "121", "2", "0", "0"}, admintest.HealthColumn(summary, 1), "the day's outcomes")
	assert.Contains(t, page, `<th class="right">Last 24 hours</th>`)
}

func TestHealthPage_LastWeek(t *testing.T) {
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	store := feedhealthtest.NewFakeHourStore()
	daysAgo := feedhealthtest.HealthTestHour.Add(-3 * 24 * time.Hour)
	store.Rows[daysAgo] = feedhealth.HealthHour{Hour: daysAgo, Reports: feedhealth.ReportOutcomes{Accepted: 50}}
	h := feedhealthtest.NewStoredFeedHealth(t, clock, store)

	tmpl, err := template.New("").Funcs(template.FuncMap{"asset": embeddedAssets(t).url}).ParseFS(web.Files, "templates/layout/parts.html", "templates/views/health.html")
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&buf, "content", healthPageData(h.Report(context.Background(), 7), 7)))
	page := buf.String()

	assert.Contains(t, page, `<h3 id="health-hours" class="h2" style="flex:1;margin:0">Last 7 days</h3>`)
	assert.Contains(t, page, `<a href="/admin/health">24 hours</a><a href="/admin/health?days=7" aria-current="true">7 days</a>`)
	assert.Contains(t, page, `aria-label="Location reports an hour over the last 7 days: 168 bars, the highest 50"`)
	assert.Contains(t, page, `data-tip="Nov 11 09:00|50 accepted"`, "a week's hours name their day")
	assert.Len(t, admintest.HealthTableRows(t, page, "health-hours-table"), 7*24)
	assert.Contains(t, page, `<th class="right">Last 7 days</th>`)
}

func TestHealthPage_HoursUnreadable(t *testing.T) {
	store := feedhealthtest.NewFakeHourStore()
	h := feedhealthtest.NewStoredFeedHealth(t, feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart), store)
	feedhealthtest.Record(h, feedhealth.HealthReports, http.StatusCreated)
	store.ListErr = errors.New("connection refused")

	page := renderHealthContent(t, h.Report(context.Background(), 1))

	assert.Contains(t, page, "The hourly counts could not be read from the database.")
	assert.NotContains(t, page, `id="health-hours-table"`)
	assert.Contains(t, page, `<h2 class="h1">Reports and the feed are healthy</h2>`, "the last hour still shows")
	assert.Equal(t, []string{"1", "0", "0", "0", "0", "0", "0", "0", "0", "0"}, admintest.HealthColumn(admintest.HealthTableRows(t, page, "health-summary"), 0))
}
