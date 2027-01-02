package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// alertBadge matches the sidebar's Alerts badge and captures its count.
var alertBadge = regexp.MustCompile(`id="alert-count"[^>]*>(\d+)</span>`)

// newAlertsMux serves the admin UI with alerts as its watcher.
func newAlertsMux(t *testing.T, alerts *alerting.AlertWatcher) *http.ServeMux {
	t.Helper()
	ui := newTestAdminUI(t)
	ui.alerts = alerts
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	return mux
}

// twoAlerts is a watcher with one alert of each kind as of now: bus-quiet last
// reported five minutes ago, and bus-still has stood in one place for twelve.
func twoAlerts(now time.Time) *alerting.AlertWatcher {
	start := now.Add(-time.Hour)
	trips := &apitest.FakeTripLister{}
	w := alerting.NewAlertWatcher(trips, alertingtest.Settings)
	w.SetWatchingSince(start)
	alertingtest.ReportAt(w, "bus-quiet", alertingtest.AlertStop, now.Add(-5*time.Minute))
	alertingtest.ReportEvery(w, "bus-still", alertingtest.AlertStop, now.Add(-12*time.Minute), now, 5*time.Second)

	quiet := alertingtest.AlertTrip("bus-quiet", start)
	quiet.VehicleLabel = "Quiet bus"
	still := alertingtest.AlertTrip("bus-still", start)
	still.ID = 8
	still.VehicleLabel = "Still bus"
	still.DriverName = "Baraka"
	still.RouteID = "R2"
	still.GtfsTripID = "T2"
	trips.Trips = []model.TripSummary{quiet, still}
	return w
}

func TestAlertsPage_Empty(t *testing.T) {
	mux := newAlertsMux(t, alerting.NewAlertWatcher(&apitest.FakeTripLister{}, alertingtest.Settings))

	w := requestAdminPage(t, mux, "/admin/alerts")

	require.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, w.Header().Get("Refresh"), "a Refresh header would not reload the page at #cleared (reloadData)")
	body := w.Body.String()
	assert.Contains(t, body, `<main class="main" id="main" tabindex="-1" data-reload="30">`, "app.js reloads the page")
	assert.Contains(t, body, `<noscript><meta http-equiv="refresh" content="30; url=/admin/alerts"></noscript>`, "and a refresh does without scripts")
	assert.Contains(t, body, `<h2 class="h1">No alerts are open</h2>`)
	assert.Contains(t, body, `<div class="empty-title">All clear</div>`)
	assert.Contains(t, body, "No vehicle on a running trip has gone quiet, left its route, stopped moving or bunched behind the one ahead, and no block's next trip is late to start.")
	assert.NotContains(t, body, "Longest open first.")
	assert.Contains(t, body, "sent no report for over 3 min, or have moved under 50 m in 10 min")
	assert.NotRegexp(t, alertBadge, body, "no alerts, no badge")
}

func TestAlertsPage_ListsEachAlert(t *testing.T) {
	mux := newAlertsMux(t, twoAlerts(time.Now()))

	body := getAdminPage(t, mux, "/admin/alerts")

	assert.NotContains(t, body, "All clear")
	assert.Contains(t, body, `<h2 class="h1">2 alerts are open</h2>`)
	assert.Contains(t, body, "Longest open first.")

	assert.Contains(t, body, "Gone quiet")
	assert.Contains(t, body, "No report for 5 min")
	assert.Contains(t, body, "Quiet bus")
	assert.Contains(t, body, "bus-quiet")
	assert.Contains(t, body, "Achieng")
	assert.Contains(t, body, `href="/admin/trips/7"`)
	assert.Contains(t, body, `href="/admin/trips?page=1&amp;status=active&amp;vehicle_id=bus-quiet"`)

	assert.Contains(t, body, "Not moving")
	assert.Contains(t, body, "Under 50 m in 12 min")
	assert.Contains(t, body, "Still bus")
	assert.Contains(t, body, "Baraka")
	assert.Contains(t, body, "R2")
	assert.Contains(t, body, "T2")
	assert.Contains(t, body, `href="/admin/trips/8"`)
	assert.Contains(t, body, `href="/admin/trips?page=1&amp;status=active&amp;vehicle_id=bus-still"`)

	assert.Less(t, strings.Index(body, "Still bus"), strings.Index(body, "Quiet bus"), "the longest-running alert comes first")

	badge := alertBadge.FindStringSubmatch(body)
	require.NotNil(t, badge)
	assert.Equal(t, "2", badge[1])
}

func TestAlertsPage_ListError(t *testing.T) {
	logs := captureLogs(t)
	mux := newAlertsMux(t, alerting.NewAlertWatcher(&apitest.FakeTripLister{Err: errors.New("database down")}, alertingtest.Settings))

	w := requestAdminPage(t, mux, "/admin/alerts")

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, alertsPageRefresh+"; url=/admin/alerts", w.Header().Get("Refresh"), "the error page keeps reloading")
	assert.Contains(t, logs.String(), "database down")
}

// TestSidebar_AlertBadge checks the badge on a page other than Alerts, since
// it is meant to be seen from everywhere.
func TestSidebar_AlertBadge(t *testing.T) {
	t.Run("with alerts", func(t *testing.T) {
		mux := newAlertsMux(t, twoAlerts(time.Now()))

		body := getAdminPage(t, mux, "/admin/api-keys")

		badge := alertBadge.FindStringSubmatch(body)
		require.NotNil(t, badge)
		assert.Equal(t, "2", badge[1])
	})

	t.Run("without alerts", func(t *testing.T) {
		mux := newAlertsMux(t, alerting.NewAlertWatcher(&apitest.FakeTripLister{}, alertingtest.Settings))

		body := getAdminPage(t, mux, "/admin/api-keys")

		assert.Contains(t, body, `href="/admin/alerts"`, "the Alerts item is there with nothing to count")
		assert.NotRegexp(t, alertBadge, body)
	})

	t.Run("the page still renders when alerts cannot be worked out", func(t *testing.T) {
		logs := captureLogs(t)
		mux := newAlertsMux(t, alerting.NewAlertWatcher(&apitest.FakeTripLister{Err: errors.New("database down")}, alertingtest.Settings))

		body := getAdminPage(t, mux, "/admin/api-keys")

		assert.Contains(t, body, `<h1 class="topbar-title">API keys</h1>`)
		assert.NotRegexp(t, alertBadge, body)
		assert.Contains(t, logs.String(), "sidebar: list alerts")
	})
}

// alertsWithWebhook is the Alerts page served with alertingtest.QuietWatcher's alerts,
// posted by alerting.StartAlertJobs to cfg as the server does.
func alertsWithWebhook(t *testing.T, cfg *alerting.AlertWebhookConfig) *http.ServeMux {
	t.Helper()
	watcher := alertingtest.QuietWatcher()
	stop := alerting.StartAlertJobs(&admintest.NoopStore{}, watcher, func() *rider.Index { return nil }, cfg, alertingtest.WebhookTiming())
	t.Cleanup(stop)
	return newAlertsMux(t, watcher)
}

// alertsPageOnce waits until the Alerts page shows want and returns it.
func alertsPageOnce(t *testing.T, mux *http.ServeMux, want string) string {
	t.Helper()
	var body string
	require.Eventually(t, func() bool {
		body = requestAdminPage(t, mux, "/admin/alerts").Body.String()
		return strings.Contains(body, want)
	}, 5*time.Second, 5*time.Millisecond, "the page never showed %q", want)
	return body
}

func TestAlertsPage_WebhookNotSet(t *testing.T) {
	body := requestAdminPage(t, alertsWithWebhook(t, nil), "/admin/alerts").Body.String()
	assert.Contains(t, body, `<h3 id="webhook-title" style="flex:1">Webhook</h3>`)
	assert.Contains(t, body, "Alerts are only on this page. To post them to a chat or another service as well, set ALERT_WEBHOOK_URL.")
	assert.NotContains(t, body, "Posting to")
}

func TestAlertsPage_WebhookNothingSentYet(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	cfg := alertingtest.ConfigFor(t, receiver)
	// Nothing to post: no trip is running.
	watcher := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	stop := alerting.StartAlertJobs(&admintest.NoopStore{}, watcher, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming())
	t.Cleanup(stop)

	body := requestAdminPage(t, newAlertsMux(t, watcher), "/admin/alerts").Body.String()
	assert.Contains(t, body, `<span class="sub">Posting to `+cfg.Host+`</span>`)
	assert.Contains(t, body, `<tr><td>Last post</td><td><span class="muted">None since the server started</span></td></tr>`)
	assert.Contains(t, body, `<tr><td>Waiting to post</td><td>None</td></tr>`)
	assert.Regexp(t, `Kept in memory since the server started at \d\d:\d\d, \d+ [A-Z][a-z]{2}\. A restart starts it again\.`, body)
}

func TestAlertsPage_WebhookSent(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	cfg := alertingtest.ConfigFor(t, receiver)
	body := alertsPageOnce(t, alertsWithWebhook(t, &cfg), `<span class="pill pill-ok">Sent</span>`)
	assert.Regexp(t, `<span class="pill pill-ok">Sent</span> \d\d:\d\d, \d+ [A-Z][a-z]{2}, Gone quiet for bus-7, raised</td>`, body)
	assert.NotContains(t, body, "pill-warn\">Failed")
}

func TestAlertsPage_WebhookFailing(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusInternalServerError)
	cfg := alertingtest.ConfigFor(t, receiver)
	body := alertsPageOnce(t, alertsWithWebhook(t, &cfg), `<span class="pill pill-warn">Retry scheduled</span>`)
	assert.Contains(t, body, `Gone quiet for bus-7, raised<span class="sub">Answered 500 Internal Server Error</span>`)
}

func TestAlertsPage_WebhookCannotConnect(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	gone := httptest.NewServer(http.NotFoundHandler())
	cfg := alertingtest.WebhookConfigAt(t, gone.URL+"/hook")
	gone.Close()
	body := alertsPageOnce(t, alertsWithWebhook(t, &cfg), `<span class="pill pill-warn">Retry scheduled</span>`)
	assert.Contains(t, body, `<span class="sub">Could not connect to `+cfg.Host+`</span>`)
}

// A chat service's webhook URL carries its credential in the path or the
// query. The page names the host and nothing more, whatever happens.
func TestAlertsPage_WebhookURLStaysHidden(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	for _, answer := range []int{http.StatusOK, http.StatusForbidden, http.StatusFound} {
		receiver := alertingtest.NewWebhookReceiver(t, answer)
		host := strings.TrimPrefix(receiver.URL, "http://")
		cfg := alertingtest.WebhookConfigAt(t, receiver.URL+"/services/T0SECRET/B0SECRET/XSECRETTOKEN?token=QSECRET&key=KSECRET")
		body := alertsPageOnce(t, alertsWithWebhook(t, &cfg), "Gone quiet for bus-7, raised")
		assert.Contains(t, body, "Posting to "+host)
		for _, secret := range []string{"SECRET", "/services", "token=", "key=", "/B0", "?" + "token"} {
			assert.NotContains(t, body, secret, "answer %d", answer)
		}
	}
}

func TestNewWebhookView(t *testing.T) {
	assert.Equal(t, webhookView{}, newWebhookView(nil, nil, 0, time.UTC, alertingtest.AlertT0), "no webhook, no host")
	waiting := func(sending bool, n int) string {
		return newWebhookView(&alerting.AlertWebhookStatus{Host: "h", Sending: sending, Waiting: n}, nil, 0, time.UTC, alertingtest.AlertT0).Waiting
	}
	assert.Equal(t, "None", waiting(false, 0))
	assert.Equal(t, "1 post waiting", waiting(false, 1))
	assert.Equal(t, "3 posts waiting", waiting(false, 3))
	assert.Equal(t, "1 being sent", waiting(true, 0))
	assert.Equal(t, "1 being sent, 2 waiting", waiting(true, 2))
	retryAt := alertingtest.AlertT0.Add(time.Minute)
	retrying := newWebhookView(&alerting.AlertWebhookStatus{Host: "h", RetryAt: retryAt}, nil, 0, time.UTC, alertingtest.AlertT0)
	assert.Contains(t, retrying.NextRetryAt, "09:01", "the page exposes the scheduled retry time")

	failed := []alerting.WebhookOutboxEntry{
		{
			ID:        12,
			EventType: "raised",
			Payload:   []byte(`{"event":"raised","kind":"quiet","vehicle_id":"bus-7","vehicle_label":"Bus 7"}`),
			Status:    "failed",
			Attempts:  4,
			LastError: "500 Internal Server Error",
			CreatedAt: alertingtest.AlertT0,
		},
	}
	v := newWebhookView(&alerting.AlertWebhookStatus{Host: "h"}, failed, 1, time.UTC, alertingtest.AlertT0)
	assert.Equal(t, 1, v.FailedCount)
	require.Len(t, v.Deliveries, 1)
	assert.Equal(t, int64(12), v.Deliveries[0].ID)
	assert.Equal(t, "Gone quiet for Bus 7, raised", v.Deliveries[0].What)
	assert.Equal(t, "failed", v.Deliveries[0].Status)
	assert.Equal(t, 4, v.Deliveries[0].Attempts)
	assert.Equal(t, "500 Internal Server Error", v.Deliveries[0].Error)
}

// With ALERT_WEBHOOK_URL unset nothing sends a post, so a retry must not take
// the failed ones off the page.
func TestAlertWebhook_RetryRefusedWithoutWebhook(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.alerts = alertingtest.QuietWatcher()
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	store := ui.alertWebhooks.(*admintest.NoopStore)
	store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:    "failed",
		LastError: "500 Internal Server Error",
	})

	for _, path := range []string{"/admin/alerts/webhooks/1/retry", "/admin/alerts/webhooks/retry-all"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusSeeOther, w.Code, path)
		assert.Contains(t, w.Header().Get("Set-Cookie"), "vp_flash=webhook_off", path)

		count, err := store.CountFailedAlertWebhooks(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, count, "%s must leave the post failed", path)
	}

	body := requestAdminPage(t, mux, "/admin/alerts").Body.String()
	assert.Contains(t, body, "Recent Deliveries")
	assert.Contains(t, body, `href="/admin/alerts/webhooks/1"`)
	assert.NotContains(t, body, "/retry")
}

func TestAlertWebhook_RetryEndpoints(t *testing.T) {
	ui := newTestAdminUI(t)
	store := ui.alertWebhooks.(*admintest.NoopStore)
	cfg := alertingtest.ConfigFor(t, alertingtest.NewWebhookReceiver(t, http.StatusOK))
	ui.alerts = alertingtest.QuietWatcher()
	stop := alerting.StartAlertJobs(&admintest.NoopStore{}, ui.alerts, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming())
	t.Cleanup(stop)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	// Add a failed outbox entry to the store
	store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:    "failed",
		LastError: "500 Internal Server Error",
	})
	count, err := store.CountFailedAlertWebhooks(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	// Invalid ID returns 404
	req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/not-a-number/retry", nil)
	req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Retry single entry succeeds and sets flash
	req = httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/1/retry", nil)
	req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/alerts", w.Header().Get("Location"))
	assert.Contains(t, w.Header().Get("Set-Cookie"), "vp_flash=webhook_retried")

	count, err = store.CountFailedAlertWebhooks(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, count)

	// Add another failed entry and test retry-all
	store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:    "failed",
		LastError: "timeout",
	})
	req = httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/retry-all", nil)
	req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/alerts", w.Header().Get("Location"))
	assert.Contains(t, w.Header().Get("Set-Cookie"), "vp_flash=webhooks_retried")

	count, err = store.CountFailedAlertWebhooks(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, count)

	// Viewer role is refused with 403 Forbidden
	req = httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/retry-all", nil)
	req.AddCookie(admintest.CookieFor(t, model.RoleViewer))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestAlertsPage_FailedWebhookDeliveries(t *testing.T) {
	ui := newTestAdminUI(t)
	store := ui.alertWebhooks.(*admintest.NoopStore)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	cfg := alertingtest.ConfigFor(t, receiver)
	watcher := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	stop := alerting.StartAlertJobs(store, watcher, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming())
	t.Cleanup(stop)
	ui.alerts = watcher

	store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:    "failed",
		EventType: "raised",
		Payload:   []byte(`{"event":"raised","kind":"quiet","vehicle_id":"bus-99","vehicle_label":"Bus 99"}`),
		Attempts:  4,
		LastError: "500 Internal Server Error",
		CreatedAt: time.Now(),
	})

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := requestAdminPage(t, mux, "/admin/alerts").Body.String()
	assert.Contains(t, body, "Recent Deliveries")
	assert.Contains(t, body, "Gone quiet for Bus 99, raised")
	assert.Contains(t, body, "500 Internal Server Error")
	assert.Contains(t, body, `action="/admin/alerts/webhooks/1/retry"`)
	assert.Contains(t, body, `action="/admin/alerts/webhooks/retry-all"`)
}

func TestAlertsPage_EndedAlertHasNoRetry(t *testing.T) {
	ui := newTestAdminUI(t)
	store := ui.alertWebhooks.(*admintest.NoopStore)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	cfg := alertingtest.ConfigFor(t, receiver)
	watcher := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	stop := alerting.StartAlertJobs(store, watcher, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming())
	t.Cleanup(stop)
	ui.alerts = watcher

	store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:    "failed",
		EventType: "raised",
		Payload:   []byte(`{"event":"raised","kind":"quiet","vehicle_id":"bus-99","vehicle_label":"Bus 99"}`),
		Attempts:  4,
		LastError: "500 Internal Server Error",
		CreatedAt: time.Now(),
		AlertOver: true,
	})
	store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:    "failed",
		EventType: "raised",
		Payload:   []byte(`{"event":"raised","kind":"quiet","vehicle_id":"bus-99","vehicle_label":"Bus 99"}`),
		Attempts:  4,
		LastError: "500 Internal Server Error",
		CreatedAt: time.Now(),
		AlertOver: false,
	})

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := requestAdminPage(t, mux, "/admin/alerts").Body.String()
	assert.NotContains(t, body, `action="/admin/alerts/webhooks/1/retry"`)
	assert.Contains(t, body, `action="/admin/alerts/webhooks/2/retry"`)
	assert.Contains(t, body, "Alert Ended!")
}

func TestAlertsPage_SupersededAlertHasNoRetry(t *testing.T) {
	ui := newTestAdminUI(t)
	store := ui.alertWebhooks.(*admintest.NoopStore)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	cfg := alertingtest.ConfigFor(t, receiver)
	watcher := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	stop := alerting.StartAlertJobs(store, watcher, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming())
	t.Cleanup(stop)
	ui.alerts = watcher

	now := time.Now()
	payload := func(event string) []byte {
		return []byte(`{"event":"` + event + `","kind":"quiet","trip_id":7,"gtfs_trip_id":"T1","vehicle_id":"bus-99","vehicle_label":"Bus 99"}`)
	}

	// 1. First raised post (alert ended)
	store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:    "failed",
		EventType: "raised",
		Payload:   payload("raised"),
		Attempts:  4,
		LastError: "500 Internal Server Error",
		CreatedAt: now.Add(-2 * time.Minute),
		AlertOver: true,
	})
	// 2. Cleared post (alert_over is false, but superseded by #3 below)
	store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:    "failed",
		EventType: "cleared",
		Payload:   payload("cleared"),
		Attempts:  4,
		LastError: "500 Internal Server Error",
		CreatedAt: now.Add(-time.Minute),
		AlertOver: false,
	})
	// 3. Newer raised post for the same alert (still retryable)
	store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:    "failed",
		EventType: "raised",
		Payload:   payload("raised"),
		Attempts:  4,
		LastError: "500 Internal Server Error",
		CreatedAt: now,
		AlertOver: false,
	})

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := requestAdminPage(t, mux, "/admin/alerts").Body.String()
	assert.NotContains(t, body, `action="/admin/alerts/webhooks/1/retry"`)
	assert.NotContains(t, body, `action="/admin/alerts/webhooks/2/retry"`)
	assert.Contains(t, body, `action="/admin/alerts/webhooks/3/retry"`)
	assert.Contains(t, body, "Alert Ended!")
	assert.Contains(t, body, "Superseded")
}

// Retry all acts on every failed post, so it is offered while any of them can
// be sent again, even one older than those the page lists.
func TestAlertsPage_RetryAllNeedsAPostToRetry(t *testing.T) {
	ended := alerting.WebhookOutboxEntry{Status: "failed", EventType: "raised", AlertOver: true}
	about := func(event, status string) alerting.WebhookOutboxEntry {
		return alerting.WebhookOutboxEntry{
			Status:    status,
			EventType: event,
			Payload:   []byte(`{"event":"` + event + `","kind":"quiet","trip_id":7,"gtfs_trip_id":"T1"}`),
		}
	}
	type posts = []alerting.WebhookOutboxEntry
	cases := []struct {
		name  string
		posts posts
		shows []string
		want  bool
	}{
		{name: "the alert is over", posts: posts{ended}, shows: []string{"Alert Ended!"}},
		{name: "a newer post follows", posts: posts{about("cleared", "failed"), about("raised", "delivered")}, shows: []string{"Superseded"}},
		{name: "one of each", posts: posts{ended, about("cleared", "failed"), about("raised", "delivered")}, shows: []string{"Alert Ended!", "Superseded"}},
		{name: "one can be retried", posts: posts{ended, about("raised", "failed")}, want: true},
		{name: "one the page leaves out can be retried", posts: append(posts{about("raised", "failed")}, slices.Repeat(posts{ended}, adminPageSize)...), want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := newTestAdminUI(t)
			cfg := alertingtest.ConfigFor(t, alertingtest.NewWebhookReceiver(t, http.StatusOK))
			ui.alerts = alertingtest.QuietWatcher()
			t.Cleanup(alerting.StartAlertJobs(&admintest.NoopStore{}, ui.alerts, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))
			store := ui.alertWebhooks.(*admintest.NoopStore)
			for i, post := range tc.posts {
				post.CreatedAt = alertingtest.AlertT0.Add(time.Duration(i) * time.Minute)
				_, err := store.EnqueueAlertWebhook(context.Background(), post)
				require.NoError(t, err)
			}
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)

			body := requestAdminPage(t, mux, "/admin/alerts").Body.String()
			assert.Contains(t, body, "Recent Deliveries", "the posts stay on the page")
			for _, label := range tc.shows {
				assert.Contains(t, body, label, "the per-row status stays on the page")
			}
			assert.Equal(t, tc.want, strings.Contains(body, `action="/admin/alerts/webhooks/retry-all"`))
			if len(tc.posts) > adminPageSize {
				assert.NotContains(t, body, `action="/admin/alerts/webhooks/1/retry"`, "the one to retry is not listed")
			}
		})
	}
}

type webhookTestRecord struct {
	status int
	plain  string
}

type recordingWebhookAdminStore struct {
	*admintest.NoopStore
	tests []webhookTestRecord
	err   error
}

func (s *recordingWebhookAdminStore) RecordAlertWebhookTest(_ context.Context, status int, plain string) error {
	if s.err != nil {
		return s.err
	}
	s.tests = append(s.tests, webhookTestRecord{status: status, plain: plain})
	return nil
}

func TestAlertWebhook_TestEndpoint(t *testing.T) {
	t.Run("success redirects with sent flash and records audit", func(t *testing.T) {
		var posts int
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts++
			w.WriteHeader(http.StatusNoContent)
		}))
		defer receiver.Close()

		ui := newTestAdminUI(t)
		rec := &recordingWebhookAdminStore{NoopStore: ui.alertWebhooks.(*admintest.NoopStore)}
		ui.alertWebhooks = rec
		cfg := alertingtest.WebhookConfigAt(t, receiver.URL+"/hook")
		ui.alerts = alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
		t.Cleanup(alerting.StartAlertJobs(&admintest.NoopStore{}, ui.alerts, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))

		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/test", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/alerts", w.Header().Get("Location"))
		assert.Contains(t, w.Header().Get("Set-Cookie"), "vp_flash=webhook_test_sent:204")
		assert.Equal(t, 1, posts)
		assert.Equal(t, []webhookTestRecord{{status: http.StatusNoContent, plain: ""}}, rec.tests)
	})

	t.Run("receiver 500 redirects with failed flash and records audit", func(t *testing.T) {
		receiver := alertingtest.NewWebhookReceiver(t, http.StatusInternalServerError)
		ui := newTestAdminUI(t)
		rec := &recordingWebhookAdminStore{NoopStore: ui.alertWebhooks.(*admintest.NoopStore)}
		ui.alertWebhooks = rec
		cfg := alertingtest.ConfigFor(t, receiver)
		ui.alerts = alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
		t.Cleanup(alerting.StartAlertJobs(&admintest.NoopStore{}, ui.alerts, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))

		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/test", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/alerts", w.Header().Get("Location"))
		assert.Contains(t, w.Header().Get("Set-Cookie"), "vp_flash=webhook_test_failed:500")
		assert.Equal(t, []webhookTestRecord{{status: http.StatusInternalServerError, plain: "Answered 500 Internal Server Error"}}, rec.tests)
	})

	t.Run("closed port redirects with connect reason flash and records audit", func(t *testing.T) {
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		receiverURL := receiver.URL
		receiver.Close()

		ui := newTestAdminUI(t)
		rec := &recordingWebhookAdminStore{NoopStore: ui.alertWebhooks.(*admintest.NoopStore)}
		ui.alertWebhooks = rec
		cfg := alertingtest.WebhookConfigAt(t, receiverURL+"/hook")
		ui.alerts = alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
		t.Cleanup(alerting.StartAlertJobs(&admintest.NoopStore{}, ui.alerts, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))

		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/test", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/alerts", w.Header().Get("Location"))
		assert.Contains(t, w.Header().Get("Set-Cookie"), "vp_flash=webhook_test_failed:0:connect")
		require.Len(t, rec.tests, 1)
		assert.Zero(t, rec.tests[0].status)
		assert.Contains(t, rec.tests[0].plain, "Could not connect")
	})

	t.Run("viewer post is forbidden without sending or auditing", func(t *testing.T) {
		var posts int
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts++
			w.WriteHeader(http.StatusOK)
		}))
		defer receiver.Close()

		ui := newTestAdminUI(t)
		rec := &recordingWebhookAdminStore{NoopStore: ui.alertWebhooks.(*admintest.NoopStore)}
		ui.alertWebhooks = rec
		cfg := alertingtest.WebhookConfigAt(t, receiver.URL+"/hook")
		ui.alerts = alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
		t.Cleanup(alerting.StartAlertJobs(&admintest.NoopStore{}, ui.alerts, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))

		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/test", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleViewer))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusForbidden, w.Code)
		assert.Zero(t, posts)
		assert.Empty(t, rec.tests)
	})

	t.Run("webhook URL unset returns 404", func(t *testing.T) {
		ui := newTestAdminUI(t)
		rec := &recordingWebhookAdminStore{NoopStore: ui.alertWebhooks.(*admintest.NoopStore)}
		ui.alertWebhooks = rec
		ui.alerts = alertingtest.QuietWatcher()

		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/test", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.Empty(t, rec.tests)
	})

	t.Run("store error returns 500 with no flash", func(t *testing.T) {
		logs := captureLogs(t)
		receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
		ui := newTestAdminUI(t)
		rec := &recordingWebhookAdminStore{NoopStore: ui.alertWebhooks.(*admintest.NoopStore), err: errors.New("audit down")}
		ui.alertWebhooks = rec
		cfg := alertingtest.ConfigFor(t, receiver)
		ui.alerts = alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
		t.Cleanup(alerting.StartAlertJobs(&admintest.NoopStore{}, ui.alerts, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))

		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/test", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.NotContains(t, w.Header().Get("Set-Cookie"), "vp_flash=")
		assert.Contains(t, logs.String(), "audit down")
	})
}

func TestAlertsPage_SendTestButtonVisibility(t *testing.T) {
	t.Run("present for admin when host is set", func(t *testing.T) {
		receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
		cfg := alertingtest.ConfigFor(t, receiver)
		body := requestAdminPage(t, alertsWithWebhook(t, &cfg), "/admin/alerts").Body.String()
		assert.Contains(t, body, `action="/admin/alerts/webhooks/test"`)
		assert.Contains(t, body, "Send test post")
	})

	t.Run("absent for viewer when host is set", func(t *testing.T) {
		receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
		cfg := alertingtest.ConfigFor(t, receiver)
		mux := alertsWithWebhook(t, &cfg)

		req := httptest.NewRequest(http.MethodGet, "/admin/alerts", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleViewer))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		assert.NotContains(t, w.Body.String(), `action="/admin/alerts/webhooks/test"`)
		assert.NotContains(t, w.Body.String(), "Send test post")
	})

	t.Run("absent when no host is set", func(t *testing.T) {
		body := requestAdminPage(t, alertsWithWebhook(t, nil), "/admin/alerts").Body.String()
		assert.NotContains(t, body, `action="/admin/alerts/webhooks/test"`)
		assert.NotContains(t, body, "Send test post")
	})
}

func TestAlertsPage_WebhookTestFlashRendering(t *testing.T) {
	mux := newAlertsMux(t, alerting.NewAlertWatcher(&apitest.FakeTripLister{}, alertingtest.Settings))
	cases := []struct {
		code string
		want string
	}{
		{"webhook_test_sent:204", "Test post sent. The receiver answered 204."},
		{"webhook_test_failed:500", "Test post failed. The receiver answered 500."},
		{"webhook_test_failed:0", "Test post failed. No answer from the receiver."},
		{"webhook_test_failed:0:timeout", "Test post failed. No answer from the receiver in time."},
		{"webhook_test_failed:0:tls", "Test post failed. The receiver&#39;s certificate is not trusted."},
		{"webhook_test_failed:0:connect", "Test post failed. Could not connect to the receiver."},
		{"webhook_test_failed:0:url", "Test post failed. The webhook URL could not be used."},
		{"webhook_test_failed:0:unknown", ""},
		{"webhook_test_sent:abc", ""},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/admin/alerts", nil)
			req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
			req.AddCookie(&http.Cookie{Name: flashCookieName, Value: tc.code})
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			body := w.Body.String()
			if tc.want == "" {
				assert.NotContains(t, body, "data-toast")
				return
			}
			assert.Contains(t, body, "data-toast")
			assert.Contains(t, body, tc.want)
		})
	}
}

type failingWebhookAdminStore struct {
	*admintest.NoopStore
	countErr           error
	listErr            error
	retryableErr       error
	retryableCallCount int
}

func (f *failingWebhookAdminStore) CountRecentAlertWebhooks(ctx context.Context, filter alerting.WebhookDeliveryFilter) (int, error) {
	if f.countErr != nil {
		return 0, f.countErr
	}
	return f.NoopStore.CountRecentAlertWebhooks(ctx, filter)
}

func (f *failingWebhookAdminStore) ListRecentAlertWebhooks(ctx context.Context, filter alerting.WebhookDeliveryFilter) ([]alerting.WebhookOutboxEntry, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.NoopStore.ListRecentAlertWebhooks(ctx, filter)
}

func (f *failingWebhookAdminStore) CountRetryableAlertWebhooks(ctx context.Context) (int, error) {
	f.retryableCallCount++
	if f.retryableErr != nil {
		return 1, f.retryableErr
	}
	return f.NoopStore.CountRetryableAlertWebhooks(ctx)
}

func TestAlertsPage_RetryAllErrors(t *testing.T) {
	newUI := func(t *testing.T, seedFailed bool, countErr, listErr, retryableErr error) (*failingWebhookAdminStore, *http.ServeMux) {
		t.Helper()
		ui := newTestAdminUI(t)
		base := ui.alertWebhooks.(*admintest.NoopStore)
		if seedFailed {
			_, err := base.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
				Status:    "failed",
				EventType: "raised",
				Payload:   []byte(`{"event":"raised","kind":"quiet","trip_id":7,"gtfs_trip_id":"T1"}`),
				CreatedAt: alertingtest.AlertT0,
			})
			require.NoError(t, err)
		}
		stub := &failingWebhookAdminStore{
			NoopStore:    base,
			countErr:     countErr,
			listErr:      listErr,
			retryableErr: retryableErr,
		}
		ui.alertWebhooks = stub
		cfg := alertingtest.ConfigFor(t, alertingtest.NewWebhookReceiver(t, http.StatusOK))
		ui.alerts = alertingtest.QuietWatcher()
		t.Cleanup(alerting.StartAlertJobs(&admintest.NoopStore{}, ui.alerts, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)
		return stub, mux
	}

	t.Run("count retryable error hides retry all", func(t *testing.T) {
		stub, mux := newUI(t, true, nil, nil, errors.New("boom"))
		w := requestAdminPage(t, mux, "/admin/alerts")
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		assert.Contains(t, body, "Recent Deliveries")
		assert.NotContains(t, body, `action="/admin/alerts/webhooks/retry-all"`)
		assert.Equal(t, 1, stub.retryableCallCount)
	})

	t.Run("list recent error still renders section and retry all", func(t *testing.T) {
		stub, mux := newUI(t, true, nil, errors.New("boom"), nil)
		w := requestAdminPage(t, mux, "/admin/alerts")
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		assert.Contains(t, body, "Recent Deliveries")
		assert.Contains(t, body, "Couldn't load deliveries")
		assert.NotContains(t, body, "No posts match.")
		assert.Contains(t, body, `action="/admin/alerts/webhooks/retry-all"`)
		assert.Equal(t, 1, stub.retryableCallCount)
	})

	t.Run("count recent error still renders section and retry all", func(t *testing.T) {
		stub, mux := newUI(t, true, errors.New("boom"), nil, nil)
		w := requestAdminPage(t, mux, "/admin/alerts")
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		assert.Contains(t, body, "Recent Deliveries")
		assert.Contains(t, body, "Couldn't load deliveries")
		assert.NotContains(t, body, "No posts match.")
		assert.Contains(t, body, `action="/admin/alerts/webhooks/retry-all"`)
		assert.Equal(t, 1, stub.retryableCallCount)
	})

	t.Run("recent error with nothing retryable still renders error note", func(t *testing.T) {
		_, mux := newUI(t, false, errors.New("boom"), nil, nil)
		w := requestAdminPage(t, mux, "/admin/alerts")
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		assert.Contains(t, body, "Recent Deliveries")
		assert.Contains(t, body, "Couldn't load deliveries")
		assert.NotContains(t, body, "No posts match.")
		assert.NotContains(t, body, `action="/admin/alerts/webhooks/retry-all"`)
	})
}

func TestReadWebhookDeliveryFilter(t *testing.T) {
	cases := []struct {
		raw      string
		wantPage int
	}{
		{"", 1},
		{"0", 1},
		{"-1", 1},
		{"abc", 1},
		{"2", 2},
		{"1000000", maxAdminPage},
		{"1000001", 1},
		{"2147483649", 1},
	}
	for _, tc := range cases {
		q := url.Values{}
		if tc.raw != "" {
			q.Set("wh_page", tc.raw)
		}
		_, _, _, page := readWebhookDeliveryFilter(q)
		assert.Equal(t, tc.wantPage, page, "wh_page=%q", tc.raw)
	}
}

func TestAlertsPage_WebhookUnsetWithActiveFilterShowsClearableEmptyState(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.alerts = alertingtest.QuietWatcher()
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := requestAdminPage(t, mux, "/admin/alerts?wh_status=failed&wh_q=NOPE").Body.String()
	assert.Contains(t, body, "Recent Deliveries")
	assert.Contains(t, body, "No posts match.")
	assert.Contains(t, body, `href="/admin/alerts?wh_status=failed#webhook-deliveries"`)
}

func TestAlertsPage_ClearedLinksPreserveWebhookParams(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.alerts = alertingtest.QuietWatcher()
	// Seed > adminPageSize cleared alerts so NextURL renders.
	cleared := make([]alerting.ClearedAlert, adminPageSize+1)
	for i := range cleared {
		cleared[i] = alerting.ClearedAlert{
			Kind:       alerting.AlertQuiet,
			VehicleID:  "v-1",
			TripID:     int64(i + 1),
			RaisedAt:   alertingtest.AlertT0,
			ClearedAt:  alertingtest.AlertT0.Add(time.Minute),
			GtfsTripID: "T1",
		}
	}
	ui.clearedAlerts = &fakeClearedAlerts{alerts: cleared}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := requestAdminPage(t, mux, "/admin/alerts?wh_status=failed&wh_q=T1&wh_page=2").Body.String()
	assert.Contains(t, body, `href="/admin/alerts?kind=quiet&amp;wh_page=2&amp;wh_q=T1&amp;wh_status=failed#cleared"`)
	assert.Contains(t, body, `href="/admin/alerts?page=2&amp;wh_page=2&amp;wh_q=T1&amp;wh_status=failed#cleared"`)
}

func TestAlertsPage_RecentDeliveries_StatusesAndSublines(t *testing.T) {
	ui := newTestAdminUI(t)
	store := ui.alertWebhooks.(*admintest.NoopStore)
	cfg := alertingtest.ConfigFor(t, alertingtest.NewWebhookReceiver(t, http.StatusOK))
	watcher := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	t.Cleanup(alerting.StartAlertJobs(&admintest.NoopStore{}, watcher, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))
	ui.alerts = watcher

	now := time.Now()
	deliveredAt := now.Add(-time.Minute)
	nextRetry := now.Add(5 * time.Minute)
	_, err := store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:      "delivered",
		EventType:   "raised",
		Payload:     []byte(`{"event":"raised","kind":"quiet","trip_id":101,"gtfs_trip_id":"T-DEL","vehicle_id":"bus-1","vehicle_label":"Bus 1"}`),
		Attempts:    2,
		LastError:   "transient once",
		CreatedAt:   now.Add(-2 * time.Minute),
		DeliveredAt: &deliveredAt,
	})
	require.NoError(t, err)
	_, err = store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:        "pending",
		EventType:     "raised",
		Payload:       []byte(`{"event":"raised","kind":"off_route","trip_id":102,"gtfs_trip_id":"T-PEND","vehicle_id":"bus-2","vehicle_label":"Bus 2"}`),
		Attempts:      1,
		CreatedAt:     now.Add(-time.Minute),
		NextAttemptAt: nextRetry,
	})
	require.NoError(t, err)

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := requestAdminPage(t, mux, "/admin/alerts").Body.String()
	assert.Contains(t, body, "Recent Deliveries")
	assert.Contains(t, body, "2 total")
	assert.Contains(t, body, `<span class="pill pill-ok">Delivered</span>`)
	assert.Contains(t, body, "Delivered ")
	assert.Contains(t, body, "transient once")
	assert.Contains(t, body, `<span class="muted">Pending</span>`)
	assert.Contains(t, body, "Next retry ")
	assert.NotContains(t, body, `action="/admin/alerts/webhooks/1/retry"`)
	assert.NotContains(t, body, `action="/admin/alerts/webhooks/2/retry"`)
}

func TestAlertsPage_RecentDeliveries_FiltersAndPagination(t *testing.T) {
	ui := newTestAdminUI(t)
	store := ui.alertWebhooks.(*admintest.NoopStore)
	cfg := alertingtest.ConfigFor(t, alertingtest.NewWebhookReceiver(t, http.StatusOK))
	watcher := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	t.Cleanup(alerting.StartAlertJobs(store, watcher, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))
	ui.alerts = watcher

	base := alertingtest.AlertT0
	for i := 1; i <= adminPageSize+1; i++ {
		_, err := store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
			Status:    "delivered",
			EventType: "raised",
			Payload:   []byte(`{"event":"raised","kind":"quiet","trip_id":500,"gtfs_trip_id":"T-PAGE","vehicle_id":"bus-5","vehicle_label":"Bus 5"}`),
			Attempts:  1,
			CreatedAt: base.Add(time.Duration(i) * time.Second),
		})
		require.NoError(t, err)
	}
	_, err := store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		Status:    "failed",
		EventType: "raised",
		Payload:   []byte(`{"event":"raised","kind":"off_route","trip_id":777,"gtfs_trip_id":"T-UNIQUE","vehicle_id":"bus-9","vehicle_label":"Bus 9"}`),
		Attempts:  4,
		LastError: "500 error",
		CreatedAt: base.Add(time.Hour),
	})
	require.NoError(t, err)

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	// Filter by status, kind, and trip search while keeping cleared params.
	body := requestAdminPage(t, mux, "/admin/alerts?kind=quiet&route_id=R1&wh_status=failed&wh_kind=off_route&wh_q=T-UNIQUE").Body.String()
	assert.Contains(t, body, "1 total")
	assert.Contains(t, body, "Off route for Bus 9, raised")
	assert.NotContains(t, body, "Gone quiet for Bus 5, raised")
	assert.Contains(t, body, `name="kind" value="quiet"`)
	assert.Contains(t, body, `name="route_id" value="R1"`)
	assert.Contains(t, body, `name="wh_status" value="failed"`)
	assert.Contains(t, body, `name="wh_kind" value="off_route"`)

	// Requesting a page past the end clamps to the last page (page 1 when 1 matches) and filter links omit wh_page.
	fromPage2 := requestAdminPage(t, mux, "/admin/alerts?kind=quiet&route_id=R1&wh_status=failed&wh_kind=off_route&wh_q=T-UNIQUE&wh_page=2").Body.String()
	assert.Contains(t, fromPage2, "Off route for Bus 9, raised")
	assert.NotContains(t, fromPage2, "No posts match.")
	assert.Contains(t, fromPage2, `href="/admin/alerts?kind=quiet&amp;route_id=R1&amp;wh_kind=off_route&amp;wh_q=T-UNIQUE#webhook-deliveries"`)

	// Unknown wh_status and wh_kind degrade to all.
	unknownBody := requestAdminPage(t, mux, "/admin/alerts?wh_status=bogus&wh_kind=nope").Body.String()
	assert.Contains(t, unknownBody, "52 total")

	// Pagination links preserve wh_* and cleared params.
	page1 := requestAdminPage(t, mux, "/admin/alerts?kind=quiet&wh_status=delivered").Body.String()
	assert.Contains(t, page1, `href="/admin/alerts?kind=quiet&amp;wh_page=2&amp;wh_status=delivered#webhook-deliveries"`)
	assert.Contains(t, page1, "Next")
	assert.NotContains(t, page1, ">Previous<")

	page2 := requestAdminPage(t, mux, "/admin/alerts?kind=quiet&wh_status=delivered&wh_page=2").Body.String()
	assert.Contains(t, page2, "Previous")
	assert.NotContains(t, page2, ">Next<")
	assert.Contains(t, page2, `href="/admin/alerts?kind=quiet&amp;wh_status=delivered#webhook-deliveries"`)
	assert.Contains(t, page2, `<input type="hidden" name="wh_page" value="2">`)

	clamped := requestAdminPage(t, mux, "/admin/alerts?kind=quiet&wh_status=delivered&wh_page=99").Body.String()
	assert.Contains(t, clamped, "Page 2 of 2")
	assert.NotContains(t, clamped, "Page 99")
	assert.Contains(t, clamped, "Previous")
	assert.NotContains(t, clamped, ">Next<")
}

func TestAlertsPage_RecentDeliveries_TotalCapped(t *testing.T) {
	ui := newTestAdminUI(t)
	store := ui.alertWebhooks.(*admintest.NoopStore)
	cfg := alertingtest.ConfigFor(t, alertingtest.NewWebhookReceiver(t, http.StatusOK))
	watcher := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	t.Cleanup(alerting.StartAlertJobs(store, watcher, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))
	ui.alerts = watcher

	base := alertingtest.AlertT0
	for i := 0; i < alerting.WebhookDeliveryCountCap; i++ {
		_, err := store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
			Status:    "delivered",
			EventType: "raised",
			Payload:   []byte(`{"event":"raised","kind":"quiet","trip_id":500,"gtfs_trip_id":"T-CAP","vehicle_id":"bus-5","vehicle_label":"Bus 5"}`),
			Attempts:  1,
			CreatedAt: base.Add(time.Duration(i) * time.Second),
		})
		require.NoError(t, err)
	}

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := requestAdminPage(t, mux, "/admin/alerts").Body.String()
	assert.Contains(t, body, "500+ total")
	assert.NotContains(t, body, "501 total")
}

func TestAlertsPage_RecentDeliveries_CappedPagination(t *testing.T) {
	ui := newTestAdminUI(t)
	store := ui.alertWebhooks.(*admintest.NoopStore)
	cfg := alertingtest.ConfigFor(t, alertingtest.NewWebhookReceiver(t, http.StatusOK))
	watcher := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	t.Cleanup(alerting.StartAlertJobs(store, watcher, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))
	ui.alerts = watcher

	base := alertingtest.AlertT0
	for i := 0; i < 600; i++ {
		_, err := store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
			Status:    "delivered",
			EventType: "raised",
			Payload:   []byte(`{"event":"raised","kind":"quiet","trip_id":500,"gtfs_trip_id":"T-CAP","vehicle_id":"bus-` + strconv.Itoa(i) + `","vehicle_label":"Bus ` + strconv.Itoa(i) + `"}`),
			Attempts:  1,
			CreatedAt: base.Add(time.Duration(i) * time.Second),
		})
		require.NoError(t, err)
	}

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	page11 := requestAdminPage(t, mux, "/admin/alerts?wh_page=11").Body.String()
	assert.Contains(t, page11, "500+ total")
	assert.NotContains(t, page11, "Page 11 of 11")
	assert.Contains(t, page11, `href="/admin/alerts?wh_page=12#webhook-deliveries"`)

	page12 := requestAdminPage(t, mux, "/admin/alerts?wh_page=12").Body.String()
	assert.Contains(t, page12, "Page 12")
	assert.NotContains(t, page12, "Page 11 of 11")
	assert.Contains(t, page12, "Gone quiet for Bus 49, raised")
	assert.NotContains(t, page12, "Bus 599")
	assert.Contains(t, page12, ">Previous<")
	assert.NotContains(t, page12, ">Next<")

	req := httptest.NewRequest(http.MethodGet, "/admin/alerts?wh_page=99", nil)
	req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "/admin/alerts?wh_page=12#webhook-deliveries", w.Header().Get("Location"))
}

func TestAlertsPage_ClearedFormCarriesWebhookFilters(t *testing.T) {
	ui := newTestAdminUI(t)
	store := ui.alertWebhooks.(*admintest.NoopStore)
	cfg := alertingtest.ConfigFor(t, alertingtest.NewWebhookReceiver(t, http.StatusOK))
	watcher := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	t.Cleanup(alerting.StartAlertJobs(store, watcher, func() *rider.Index { return nil }, &cfg, alertingtest.WebhookTiming()))
	ui.alerts = watcher

	base := alertingtest.AlertT0
	for i := 1; i <= 51; i++ {
		_, err := store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
			Status:    "delivered",
			EventType: "raised",
			Payload:   []byte(`{"event":"raised","kind":"quiet","trip_id":500,"gtfs_trip_id":"T-FORM","vehicle_id":"bus-5","vehicle_label":"Bus 5"}`),
			Attempts:  1,
			CreatedAt: base.Add(time.Duration(i) * time.Second),
		})
		require.NoError(t, err)
	}

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := requestAdminPage(t, mux, "/admin/alerts?wh_status=delivered&wh_kind=quiet&wh_q=T-FORM&wh_page=2").Body.String()
	idx := strings.Index(body, `id="alerts-q"`)
	require.Greater(t, idx, 0)
	prefix := body[:idx]
	assert.Contains(t, prefix, `name="wh_status" value="delivered"`)
	assert.Contains(t, prefix, `name="wh_kind" value="quiet"`)
	assert.Contains(t, prefix, `name="wh_q" value="T-FORM"`)
	assert.Contains(t, prefix, `name="wh_page" value="2"`)
}

type stubAlertWebhookRetryGuard struct {
	status          *alerting.AlertWebhookStatus
	inSettle        bool
	openIDs         map[int64]bool
	disallowedKinds map[string]bool
	wakeCount       int
}

func (s *stubAlertWebhookRetryGuard) WebhookStatus() *alerting.AlertWebhookStatus {
	return s.status
}

func (s *stubAlertWebhookRetryGuard) WakeWebhook() {
	s.wakeCount++
}

func (s *stubAlertWebhookRetryGuard) WebhookInSettleWindow(time.Time) bool {
	return s.inSettle
}

func (s *stubAlertWebhookRetryGuard) KnowsAlertHistoryOpen(id int64) bool {
	return s.openIDs[id]
}

func (s *stubAlertWebhookRetryGuard) WebhookAllowsKind(kind string) bool {
	return !s.disallowedKinds[kind]
}

func TestAlertWebhook_RetryWaitAndMissingOutbox(t *testing.T) {
	newStubUI := func(t *testing.T, guard *stubAlertWebhookRetryGuard) (*admintest.NoopStore, *http.ServeMux) {
		t.Helper()
		ui := newTestAdminUI(t)
		ui.alertsGuard = guard
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)
		return ui.alertWebhooks.(*admintest.NoopStore), mux
	}

	t.Run("single retry waits when raised alert is not yet known open", func(t *testing.T) {
		histID := int64(42)
		guard := &stubAlertWebhookRetryGuard{
			status:  &alerting.AlertWebhookStatus{Host: "hooks.example.org"},
			openIDs: map[int64]bool{},
		}
		store, mux := newStubUI(t, guard)
		id, err := store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
			Status:         "failed",
			EventType:      "raised",
			AlertHistoryID: &histID,
			LastError:      "500 Internal Server Error",
		})
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/"+strconv.FormatInt(id, 10)+"/retry", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/alerts", w.Header().Get("Location"))
		assert.Contains(t, w.Header().Get("Set-Cookie"), "vp_flash=webhook_retry_wait")
		assert.Zero(t, guard.wakeCount)

		failed, err := store.CountFailedAlertWebhooks(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, failed)

		// Verify the flash message renders when following the redirect.
		follow := httptest.NewRequest(http.MethodGet, "/admin/alerts", nil)
		follow.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		for _, c := range w.Result().Cookies() {
			follow.AddCookie(c)
		}
		fw := httptest.NewRecorder()
		mux.ServeHTTP(fw, follow)
		assert.Equal(t, http.StatusOK, fw.Code)
		assert.Contains(t, fw.Body.String(), "The server is still finding out which alerts are on. Try again in a minute.")

		// Once the watcher confirms the alert is still open, single retry succeeds.
		guard.openIDs[histID] = true
		req2 := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/"+strconv.FormatInt(id, 10)+"/retry", nil)
		req2.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w2 := httptest.NewRecorder()
		mux.ServeHTTP(w2, req2)

		assert.Equal(t, http.StatusSeeOther, w2.Code)
		assert.Contains(t, w2.Header().Get("Set-Cookie"), "vp_flash=webhook_retried")
		assert.Equal(t, 1, guard.wakeCount)

		failed, err = store.CountFailedAlertWebhooks(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 0, failed)
	})

	t.Run("single retry on missing outbox redirects with already_gone", func(t *testing.T) {
		guard := &stubAlertWebhookRetryGuard{
			status:  &alerting.AlertWebhookStatus{Host: "hooks.example.org"},
			openIDs: map[int64]bool{},
		}
		_, mux := newStubUI(t, guard)

		req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/999/retry", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/alerts", w.Header().Get("Location"))
		assert.Contains(t, w.Header().Get("Set-Cookie"), "vp_flash=webhook_already_gone")
		assert.Zero(t, guard.wakeCount)
	})

	t.Run("retry-all waits during settle window and succeeds once settled", func(t *testing.T) {
		histID := int64(42)
		guard := &stubAlertWebhookRetryGuard{
			status:   &alerting.AlertWebhookStatus{Host: "hooks.example.org"},
			inSettle: true,
			openIDs:  map[int64]bool{},
		}
		store, mux := newStubUI(t, guard)
		_, err := store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
			Status:         "failed",
			EventType:      "raised",
			AlertHistoryID: &histID,
			LastError:      "500 Internal Server Error",
		})
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/retry-all", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Contains(t, w.Header().Get("Set-Cookie"), "vp_flash=webhook_retry_wait")
		assert.Zero(t, guard.wakeCount)

		failed, err := store.CountFailedAlertWebhooks(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, failed)

		guard.inSettle = false
		req2 := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/retry-all", nil)
		req2.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w2 := httptest.NewRecorder()
		mux.ServeHTTP(w2, req2)

		assert.Equal(t, http.StatusSeeOther, w2.Code)
		assert.Contains(t, w2.Header().Get("Set-Cookie"), "vp_flash=webhooks_retried")
		assert.Equal(t, 1, guard.wakeCount)

		failed, err = store.CountFailedAlertWebhooks(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 0, failed)
	})

	t.Run("single retry explains when raised alert kind is turned off", func(t *testing.T) {
		histID := int64(42)
		guard := &stubAlertWebhookRetryGuard{
			status:          &alerting.AlertWebhookStatus{Host: "hooks.example.org"},
			openIDs:         map[int64]bool{},
			disallowedKinds: map[string]bool{alerting.AlertQuiet: true},
		}
		store, mux := newStubUI(t, guard)
		id, err := store.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
			Status:         "failed",
			EventType:      "raised",
			AlertHistoryID: &histID,
			Payload:        []byte(`{"event":"raised","kind":"quiet"}`),
			LastError:      "500 Internal Server Error",
		})
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/admin/alerts/webhooks/"+strconv.FormatInt(id, 10)+"/retry", nil)
		req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)

		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Contains(t, w.Header().Get("Set-Cookie"), "vp_flash=webhook_kind_off")
		assert.Zero(t, guard.wakeCount)

		failed, err := store.CountFailedAlertWebhooks(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, failed)

		// Follow redirect to confirm the explanation toast renders.
		follow := httptest.NewRequest(http.MethodGet, "/admin/alerts", nil)
		follow.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
		for _, c := range w.Result().Cookies() {
			follow.AddCookie(c)
		}
		fw := httptest.NewRecorder()
		mux.ServeHTTP(fw, follow)
		assert.Equal(t, http.StatusOK, fw.Code)
		assert.Contains(t, fw.Body.String(), "That alert kind is turned off in ALERT_WEBHOOK_KINDS, so its failed post was left as it is.")
	})
}
