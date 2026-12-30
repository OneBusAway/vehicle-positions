package app

import (
	"bufio"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth/feedhealthtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/retention"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// metricsMux is the real mux with /metrics on and what it reads: the counts,
// the schedule (nil for none) and the alerts.
func metricsMux(t *testing.T, health *feedhealth.FeedHealth, catalog *api.GTFSCatalog, alerts *alerting.AlertWatcher) *http.ServeMux {
	t.Helper()
	return metricsMuxWithToken(t, apitest.TestMetricsToken, health, catalog, alerts)
}

// metricsMuxWithToken is metricsMux with the token main would pass, "" for
// /metrics off.
func metricsMuxWithToken(t *testing.T, token string, health *feedhealth.FeedHealth, catalog *api.GTFSCatalog, alerts *alerting.AlertWatcher) *http.ServeMux {
	t.Helper()
	return newMux(&metricsTestStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, token, nil, catalog, nil, alerts, nil, health, nil)
}

type metricsTestStore struct{ admintest.NoopStore }

func (*metricsTestStore) PoolStats() store.PoolStats {
	return store.PoolStats{
		AcquiredConns:           2,
		IdleConns:               1,
		TotalConns:              3,
		MaxConns:                4,
		AcquireCount:            10,
		CanceledAcquireCount:    2,
		EmptyAcquireCount:       3,
		NewConnsCount:           6,
		MaxLifetimeDestroyCount: 7,
		MaxIdleDestroyCount:     8,
	}
}

func (*metricsTestStore) RetentionStats() retention.RetentionStats {
	return retention.RetentionStats{
		Location:            retention.PrunerStats{RunsSuccess: 5, RunsError: 1, PrunedRows: 120},
		AuditLog:            retention.PrunerStats{RunsSuccess: 12, RunsError: 0, PrunedRows: 40},
		RefreshToken:        retention.PrunerStats{RunsSuccess: 24, RunsError: 2, PrunedRows: 15},
		AlertWebhook:        retention.PrunerStats{RunsSuccess: 24, RunsError: 0, PrunedRows: 8},
		AlertWebhookAttempt: retention.PrunerStats{RunsSuccess: 10, RunsError: 1, PrunedRows: 17},
	}
}

func (*metricsTestStore) CountPendingAlertWebhooks(context.Context) (int, error) {
	return 3, nil
}

// quietAlerts is an alert watcher with no trips, for tests that only need
// /metrics mounted.
func quietAlerts() *alerting.AlertWatcher {
	return alerting.NewAlertWatcher(&apitest.FakeTripLister{}, alertingtest.Settings)
}

// scrape fetches /metrics with the token and parses it, failing the test on
// anything Prometheus would not accept.
func scrape(t *testing.T, h http.Handler) parsedMetrics {
	t.Helper()
	w := apitest.GetMetrics(h, "Bearer "+apitest.TestMetricsToken)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "text/plain; version=0.0.4; charset=utf-8", w.Header().Get("Content-Type"))
	return parseMetrics(t, w.Body.String())
}

// parsedMetrics is a scrape: each family's TYPE, and each sample's value keyed
// by the series as written, name and labels.
type parsedMetrics struct {
	types   map[string]string
	samples map[string]string
	body    string
}

// value is the sample for series, which must be there.
func (m parsedMetrics) value(t *testing.T, series string) string {
	t.Helper()
	v, ok := m.samples[series]
	require.Truef(t, ok, "no sample %s in\n%s", series, m.body)
	return v
}

// parseMetrics reads the text exposition format strictly: every family has
// HELP then TYPE before its samples, every sample belongs to the family above
// it (a counter's samples end in _total), and every value is a number.
func parseMetrics(t *testing.T, body string) parsedMetrics {
	t.Helper()
	m := parsedMetrics{types: make(map[string]string), samples: make(map[string]string), body: body}
	require.True(t, strings.HasSuffix(body, "\n"), "the exposition must end with a newline")
	family, helped := "", ""
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "# HELP "):
			name, help, ok := strings.Cut(strings.TrimPrefix(line, "# HELP "), " ")
			require.Truef(t, ok && help != "", "HELP without text: %q", line)
			helped = name
		case strings.HasPrefix(line, "# TYPE "):
			name, kind, ok := strings.Cut(strings.TrimPrefix(line, "# TYPE "), " ")
			require.Truef(t, ok, "bad TYPE line %q", line)
			require.Equalf(t, helped, name, "TYPE %s does not follow its HELP", name)
			require.Containsf(t, []string{"counter", "gauge"}, kind, "unexpected type in %q", line)
			_, seen := m.types[name]
			require.Falsef(t, seen, "family %s declared twice", name)
			m.types[name] = kind
			family = name
		default:
			series, value, ok := strings.Cut(line, " ")
			require.Truef(t, ok, "bad sample line %q", line)
			name, _, _ := strings.Cut(series, "{")
			require.Equalf(t, family, name, "sample %q is not under its family's TYPE", line)
			if m.types[family] == "counter" {
				require.Truef(t, strings.HasSuffix(name, "_total"), "counter %s must end in _total", name)
			}
			_, err := strconv.ParseFloat(value, 64)
			require.NoErrorf(t, err, "sample %q has no numeric value", line)
			_, dup := m.samples[series]
			require.Falsef(t, dup, "series %s written twice", series)
			m.samples[series] = value
		}
	}
	require.NoError(t, scanner.Err())
	require.NotEmpty(t, m.samples, "the scrape held no samples")
	return m
}

// fixtureCatalog is the test schedule, loaded from source so a test can
// check the source never reaches the output.
func fixtureCatalog(t *testing.T, source string, loadedAt time.Time) (*api.GTFSCatalog, *rider.Index) {
	t.Helper()
	body, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	ix, err := rider.IndexFromBytes(body, source, loadedAt)
	require.NoError(t, err)
	return api.NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds()), ix
}

// main parses the settings and hands newMux the result; newMux goes by what
// it is given and never looks at the environment, so a test or a caller
// cannot turn /metrics on or off behind main's back.
func TestMetricsRoute_GoesByTheTokenPassedNotTheEnvironment(t *testing.T) {
	t.Run("on in the environment, no token passed", func(t *testing.T) {
		t.Setenv("METRICS_ENABLED", "true")
		t.Setenv("METRICS_TOKEN", apitest.TestMetricsToken)
		mux := metricsMuxWithToken(t, "", feedhealth.NewFeedHealth(time.Now), nil, quietAlerts())

		w := apitest.GetMetrics(mux, "Bearer "+apitest.TestMetricsToken)

		assert.Equal(t, http.StatusNotFound, w.Code)
	})
	t.Run("off in the environment, a token passed", func(t *testing.T) {
		t.Setenv("METRICS_ENABLED", "")
		t.Setenv("METRICS_TOKEN", "")
		mux := metricsMuxWithToken(t, apitest.TestMetricsToken, feedhealth.NewFeedHealth(time.Now), nil, quietAlerts())

		m := scrape(t, mux)

		assert.Equal(t, "1", m.value(t, "vehicle_positions_alerts_listed"))
	})
}

// TestMain_PassesTheMetricsSetting pins the wiring Main() cannot be run to
// show: it reads the setting with api.MetricsSettingFromEnv and hands that
// value to newHandler as its metricsToken argument.
func TestMain_PassesTheMetricsSetting(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	require.NoError(t, err)

	funcs := map[string]*ast.FuncDecl{}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
			funcs[fn.Name.Name] = fn
		}
	}
	require.Contains(t, funcs, "Main")
	require.Contains(t, funcs, "newHandler")

	position, index := -1, 0
	for _, field := range funcs["newHandler"].Type.Params.List {
		for _, name := range field.Names {
			if name.Name == "metricsToken" {
				position = index
			}
			index++
		}
	}
	require.GreaterOrEqual(t, position, 0, "newHandler has no metricsToken parameter")

	parsedInto := map[string]bool{}
	var passed []string
	ast.Inspect(funcs["Main"].Body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			if len(n.Rhs) == 1 {
				if call, ok := n.Rhs[0].(*ast.CallExpr); ok {
					if fn, ok := call.Fun.(*ast.SelectorExpr); ok && fn.Sel.Name == "MetricsSettingFromEnv" {
						for _, lhs := range n.Lhs {
							if id, ok := lhs.(*ast.Ident); ok {
								parsedInto[id.Name] = true
							}
						}
					}
				}
			}
		case *ast.CallExpr:
			if fn, ok := n.Fun.(*ast.Ident); ok && fn.Name == "newHandler" {
				require.Greater(t, len(n.Args), position)
				if id, ok := n.Args[position].(*ast.Ident); ok {
					passed = append(passed, id.Name)
				} else {
					passed = append(passed, "<not a variable>")
				}
			}
		}
		return true
	})
	require.Len(t, passed, 1, "main should call newHandler once")
	assert.True(t, parsedInto[passed[0]], "main passes %s as newHandler's metricsToken, not the value api.MetricsSettingFromEnv returned", passed[0])
}

func TestMetricsRoute_RequiresTheToken(t *testing.T) {
	adminToken, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	refused := []struct {
		name          string
		authorization string
		logged        string
	}{
		{"no header", "", "no bearer token"},
		{"wrong token", "Bearer " + strings.Repeat("x", len(apitest.TestMetricsToken)), "wrong token"},
		{"the token with one character more", "Bearer " + apitest.TestMetricsToken + "x", "wrong token"},
		{"the token without its last character", "Bearer " + apitest.TestMetricsToken[:len(apitest.TestMetricsToken)-1], "wrong token"},
		{"not a bearer token", "Basic " + apitest.TestMetricsToken, "no bearer token"},
		{"an admin's token is not the metrics token", "Bearer " + adminToken, "wrong token"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			// A mux of its own, so this refusal is the first one and logged.
			mux := metricsMux(t, feedhealth.NewFeedHealth(time.Now), nil, quietAlerts())

			w := apitest.GetMetrics(mux, tc.authorization)

			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Equal(t, `Bearer realm="metrics"`, w.Header().Get("WWW-Authenticate"))
			assert.Equal(t, "a valid metrics token is required", apitest.DecodeError(t, w))
			assert.NotContains(t, w.Body.String(), "vehicle_positions_")
			assert.Contains(t, logs.String(), "level=WARN msg=\"metrics request refused\" reason=\""+tc.logged+"\" ip=192.0.2.1 suppressed=0")
			assert.NotContains(t, logs.String(), apitest.TestMetricsToken)
		})
	}

	t.Run("the token", func(t *testing.T) {
		m := scrape(t, metricsMux(t, feedhealth.NewFeedHealth(time.Now), nil, quietAlerts()))
		assert.Equal(t, "1", m.value(t, "vehicle_positions_alerts_listed"))
	})
}

func TestMetrics_SeparatesGTFSRealtimeFeedFetches(t *testing.T) {
	const key = "test-metrics-feed-key"
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	health := feedhealth.NewFeedHealth(time.Now)
	mux := newMux(&apiKeyStubStore{rawKey: key}, tracker, nil, authtest.TestSecret, authtest.TestTTLs,
		time.Time{}, nil, nil, false, true, apitest.TestMetricsToken, nil, nil, nil, quietAlerts(), nil, health, emptyBoard(t))

	for _, req := range []struct {
		path   string
		key    string
		status int
	}{
		{"/gtfs-rt/vehicle-positions", key, http.StatusOK},
		{"/gtfs-rt/vehicle-positions?format=json", key, http.StatusOK},
		{"/gtfs-rt/vehicle-positions?source=unknown", key, http.StatusBadRequest},
		{"/gtfs-rt/trip-updates", key, http.StatusOK},
		{"/gtfs-rt/service-alerts", "", http.StatusUnauthorized},
		{"/gtfs-rt/service-alerts", key, http.StatusOK},
		{"/gtfs-rt/unknown", "", http.StatusNotFound},
	} {
		r := httptest.NewRequest(http.MethodGet, req.path, nil)
		r.Header.Set("X-API-Key", req.key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		require.Equal(t, req.status, w.Code, req.path)
	}

	m := scrape(t, mux)
	const base = "vehicle_positions_feed_fetches_by_type_total"
	assert.Equal(t, "counter", m.types[base])
	assert.Equal(t, "2", m.value(t, base+`{feed="vehicle_positions",outcome="served"}`))
	assert.Equal(t, "1", m.value(t, base+`{feed="vehicle_positions",outcome="invalid"}`))
	assert.Equal(t, "1", m.value(t, base+`{feed="trip_updates",outcome="served"}`))
	assert.Equal(t, "0", m.value(t, base+`{feed="trip_updates",outcome="refused"}`))
	assert.Equal(t, "1", m.value(t, base+`{feed="service_alerts",outcome="refused"}`))
	assert.Equal(t, "1", m.value(t, base+`{feed="service_alerts",outcome="served"}`))
	assert.Equal(t, "4", m.value(t, `vehicle_positions_feed_fetches_total{outcome="served"}`))
	assert.Equal(t, "1", m.value(t, `vehicle_positions_feed_fetches_total{outcome="refused"}`))
	assert.NotContains(t, m.body, "feed=\"unknown\"")
}

func TestMetrics_Output(t *testing.T) {
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	health := feedhealth.NewFeedHealth(clock.Now)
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
			feedhealthtest.Record(health, s.endpoint, s.status)
		}
	}
	for _, vehicle := range []string{"bus-1", "bus-2"} {
		feedhealthtest.SendReport(t, health, "/api/v1/locations", vehicle, http.StatusCreated)
	}
	// An hour and more later the first minute's counts have left the hour but
	// stay in the totals, so the two families must differ.
	clock.Advance(time.Hour)
	feedhealthtest.Record(health, feedhealth.HealthReports, http.StatusCreated)
	feedhealthtest.Record(health, feedhealth.HealthFeed, http.StatusUnauthorized)
	feedhealthtest.SendReport(t, health, "/api/v1/locations", "bus-3", http.StatusCreated)
	clock.Advance(time.Minute)

	loadedAt := time.Date(2026, 11, 14, 4, 0, 0, 0, time.UTC)
	_, ix := fixtureCatalog(t, "../rider/testdata/fixture.zip", loadedAt)

	now := time.Now()
	trips := &alertingtest.TripLister{}
	quiet, quiet2, still := alertingtest.AlertTrip("bus-quiet", now.Add(-time.Hour)), alertingtest.AlertTrip("bus-quiet-2", now.Add(-time.Hour)), alertingtest.AlertTrip("bus-still", now.Add(-time.Hour))
	quiet2.ID, still.ID = 8, 9
	trips.Trips = []model.TripSummary{quiet, quiet2, still}

	alerts := alerting.NewAlertWatcher(trips, alertingtest.Settings)
	alerts.SetWatchingSince(now.Add(-time.Hour))
	alertingtest.ReportAt(alerts, "bus-quiet", alertingtest.AlertStop, now.Add(-5*time.Minute))
	alertingtest.ReportAt(alerts, "bus-quiet-2", alertingtest.AlertStop, now.Add(-6*time.Minute))
	alertingtest.ReportEvery(alerts, "bus-still", alertingtest.AlertStop, now.Add(-12*time.Minute), now, 5*time.Second)

	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK, http.StatusInternalServerError, http.StatusOK)
	cfg := alertingtest.ConfigFor(t, receiver)
	timing := alertingtest.WebhookTiming()
	// One burst attempt and a durable cap of one: the receiver's 500 is
	// terminal, keeping delivered/failed/attempt counts deterministic
	// for the scrape below. Durable rescheduling is covered in alerting.
	timing.Backoff = nil
	timing.MaxAttempts = 1
	stop := alerting.StartAlertJobs(&metricsTestStore{}, alerts, func() *rider.Index { return ix }, &cfg, timing)
	t.Cleanup(stop)

	receiver.WaitFor(t, 3)
	require.Eventually(t, func() bool {
		s := alerts.WebhookStats(context.Background())
		return s != nil && s.Delivered == 2 && s.Failed == 1 && s.Attempts == 3
	}, 2*time.Second, 10*time.Millisecond)

	checkedAt := loadedAt.Add(time.Minute)
	ix = ix.Revalidated(checkedAt)
	catalog := api.NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds())
	m := scrape(t, metricsMux(t, health, catalog, alerts))

	wantTypes := map[string]string{
		"vehicle_positions_reports_total":                         "counter",
		"vehicle_positions_reports_last_hour":                     "gauge",
		"vehicle_positions_feed_fetches_total":                    "counter",
		"vehicle_positions_feed_fetches_by_type_total":            "counter",
		"vehicle_positions_feed_fetches_last_hour":                "gauge",
		"vehicle_positions_vehicles_reporting":                    "gauge",
		"vehicle_positions_db_pool_connections":                   "gauge",
		"vehicle_positions_db_pool_max_connections":               "gauge",
		"vehicle_positions_db_pool_acquires_total":                "counter",
		"vehicle_positions_db_pool_canceled_acquires_total":       "counter",
		"vehicle_positions_db_pool_empty_acquires_total":          "counter",
		"vehicle_positions_db_pool_connections_created_total":     "counter",
		"vehicle_positions_db_pool_connections_destroyed_total":   "counter",
		"vehicle_positions_gtfs_checked_timestamp_seconds":        "gauge",
		"vehicle_positions_gtfs_loaded_timestamp_seconds":         "gauge",
		"vehicle_positions_gtfs_service_ends_timestamp_seconds":   "gauge",
		"vehicle_positions_gtfs_routes":                           "gauge",
		"vehicle_positions_gtfs_trips":                            "gauge",
		"vehicle_positions_alerts":                                "gauge",
		"vehicle_positions_alerts_listed":                         "gauge",
		"vehicle_positions_build_info":                            "gauge",
		"vehicle_positions_retention_prune_runs_total":            "counter",
		"vehicle_positions_retention_pruned_rows_total":           "counter",
		"vehicle_positions_alert_webhook_outbox_pending":          "gauge",
		"vehicle_positions_alert_webhook_deliveries_total":        "counter",
		"vehicle_positions_alert_webhook_delivery_attempts_total": "counter",
	}
	assert.Equal(t, wantTypes, m.types)

	wantSamples := map[string]string{
		`vehicle_positions_reports_total{outcome="accepted"}`:              "13",
		`vehicle_positions_reports_total{outcome="ignored"}`:               "0",
		`vehicle_positions_reports_total{outcome="invalid"}`:               "1",
		`vehicle_positions_reports_total{outcome="unauthorized"}`:          "2",
		`vehicle_positions_reports_total{outcome="rate_limited"}`:          "3",
		`vehicle_positions_reports_total{outcome="server_error"}`:          "4",
		`vehicle_positions_reports_last_hour{outcome="accepted"}`:          "2",
		`vehicle_positions_reports_last_hour{outcome="ignored"}`:           "0",
		`vehicle_positions_reports_last_hour{outcome="invalid"}`:           "0",
		`vehicle_positions_reports_last_hour{outcome="unauthorized"}`:      "0",
		`vehicle_positions_reports_last_hour{outcome="rate_limited"}`:      "0",
		`vehicle_positions_reports_last_hour{outcome="server_error"}`:      "0",
		`vehicle_positions_feed_fetches_total{outcome="served"}`:           "8",
		`vehicle_positions_feed_fetches_total{outcome="refused"}`:          "6",
		`vehicle_positions_feed_fetches_total{outcome="invalid"}`:          "6",
		`vehicle_positions_feed_fetches_total{outcome="server_error"}`:     "7",
		`vehicle_positions_feed_fetches_last_hour{outcome="served"}`:       "0",
		`vehicle_positions_feed_fetches_last_hour{outcome="refused"}`:      "1",
		`vehicle_positions_feed_fetches_last_hour{outcome="invalid"}`:      "0",
		`vehicle_positions_feed_fetches_last_hour{outcome="server_error"}`: "0",
		// The last full minute, as the Health page's tile counts it: bus-3.
		`vehicle_positions_vehicles_reporting`:                                                     "1",
		`vehicle_positions_db_pool_connections{state="acquired"}`:                                  "2",
		`vehicle_positions_db_pool_connections{state="idle"}`:                                      "1",
		`vehicle_positions_db_pool_connections{state="total"}`:                                     "3",
		`vehicle_positions_db_pool_connections{state="constructing"}`:                              "0",
		`vehicle_positions_db_pool_max_connections`:                                                "4",
		`vehicle_positions_db_pool_acquires_total`:                                                 "10",
		`vehicle_positions_db_pool_canceled_acquires_total`:                                        "2",
		`vehicle_positions_db_pool_empty_acquires_total`:                                           "3",
		`vehicle_positions_db_pool_connections_created_total`:                                      "6",
		`vehicle_positions_db_pool_connections_destroyed_total{reason="max_lifetime"}`:             "7",
		`vehicle_positions_db_pool_connections_destroyed_total{reason="idle"}`:                     "8",
		`vehicle_positions_gtfs_checked_timestamp_seconds`:                                         strconv.FormatInt(checkedAt.Unix(), 10),
		`vehicle_positions_gtfs_loaded_timestamp_seconds`:                                          strconv.FormatInt(loadedAt.Unix(), 10),
		`vehicle_positions_gtfs_service_ends_timestamp_seconds`:                                    strconv.FormatInt(time.Date(2036, time.January, 1, 1, 20, 0, 0, ix.Timezone()).Unix(), 10),
		`vehicle_positions_gtfs_routes`:                                                            strconv.Itoa(ix.Stats().Routes),
		`vehicle_positions_gtfs_trips`:                                                             strconv.Itoa(ix.Stats().Trips),
		`vehicle_positions_alerts{kind="bunched"}`:                                                 "0",
		`vehicle_positions_alerts{kind="not_moving"}`:                                              "1",
		`vehicle_positions_alerts{kind="not_started"}`:                                             "0",
		`vehicle_positions_alerts{kind="off_route"}`:                                               "0",
		`vehicle_positions_alerts{kind="quiet"}`:                                                   "2",
		`vehicle_positions_alerts_listed`:                                                          "1",
		`vehicle_positions_retention_prune_runs_total{pruner="location",status="success"}`:         "5",
		`vehicle_positions_retention_prune_runs_total{pruner="location",status="error"}`:           "1",
		`vehicle_positions_retention_prune_runs_total{pruner="audit",status="success"}`:            "12",
		`vehicle_positions_retention_prune_runs_total{pruner="audit",status="error"}`:              "0",
		`vehicle_positions_retention_prune_runs_total{pruner="tokens",status="success"}`:           "24",
		`vehicle_positions_retention_prune_runs_total{pruner="tokens",status="error"}`:             "2",
		`vehicle_positions_retention_prune_runs_total{pruner="webhooks",status="success"}`:         "24",
		`vehicle_positions_retention_prune_runs_total{pruner="webhooks",status="error"}`:           "0",
		`vehicle_positions_retention_prune_runs_total{pruner="webhook_attempts",status="success"}`: "10",
		`vehicle_positions_retention_prune_runs_total{pruner="webhook_attempts",status="error"}`:   "1",
		`vehicle_positions_retention_pruned_rows_total{pruner="location"}`:                         "120",
		`vehicle_positions_retention_pruned_rows_total{pruner="audit"}`:                            "40",
		`vehicle_positions_retention_pruned_rows_total{pruner="tokens"}`:                           "15",
		`vehicle_positions_retention_pruned_rows_total{pruner="webhooks"}`:                         "8",
		`vehicle_positions_retention_pruned_rows_total{pruner="webhook_attempts"}`:                 "17",
		`vehicle_positions_alert_webhook_outbox_pending`:                                           "3",
		`vehicle_positions_alert_webhook_deliveries_total{outcome="delivered"}`:                    "2",
		`vehicle_positions_alert_webhook_deliveries_total{outcome="failed"}`:                       "1",
		`vehicle_positions_alert_webhook_delivery_attempts_total`:                                  "3",
	}
	for _, feed := range []string{"vehicle_positions", "trip_updates", "service_alerts"} {
		for _, outcome := range []string{"served", "refused", "invalid", "server_error"} {
			wantSamples[`vehicle_positions_feed_fetches_by_type_total{feed="`+feed+`",outcome="`+outcome+`"}`] = "0"
		}
	}
	require.Positive(t, ix.Stats().Routes)
	require.Positive(t, ix.Stats().Trips)
	for series, want := range wantSamples {
		assert.Equal(t, want, m.value(t, series), series)
	}

	buildInfo := ""
	for series, value := range m.samples {
		if strings.HasPrefix(series, "vehicle_positions_build_info{") {
			require.Empty(t, buildInfo, "one build_info series")
			buildInfo = series
			assert.Equal(t, "1", value)
		}
	}
	assert.Contains(t, buildInfo, `goversion="`+runtime.Version()+`"`)
	assert.Contains(t, buildInfo, `revision="`)
	assert.Len(t, m.samples, len(wantSamples)+1, "no series beyond the ones listed")

	assert.Contains(t, m.body, "# HELP vehicle_positions_reports_total Position reports from driver phones since the server started, by outcome.\n# TYPE vehicle_positions_reports_total counter\n")
	assert.Contains(t, m.body, "# HELP vehicle_positions_db_pool_connections Current PostgreSQL connection counts by state. Total includes acquired, idle and constructing connections.\n# TYPE vehicle_positions_db_pool_connections gauge\n")
}

// TestMetrics_NoSchedule leaves the schedule's series out, rather than
// reporting a load at the Unix epoch.
func TestMetrics_NoSchedule(t *testing.T) {
	for name, catalog := range map[string]*api.GTFSCatalog{
		"no catalog":      nil,
		"no index loaded": api.NewGTFSCatalog(func() *rider.Index { return nil }, rider.DefaultThresholds()),
	} {
		t.Run(name, func(t *testing.T) {
			m := scrape(t, metricsMux(t, feedhealth.NewFeedHealth(time.Now), catalog, quietAlerts()))

			for family := range m.types {
				assert.False(t, strings.HasPrefix(family, "vehicle_positions_gtfs_"), "%s with no schedule", family)
			}
			assert.Equal(t, "0", m.value(t, `vehicle_positions_reports_total{outcome="accepted"}`))
		})
	}
}

// TestMetrics_AlertsUnreadable keeps the rest of the scrape when the alerts
// cannot be worked out, and says so in a series of its own: a failed scrape
// would read as the whole server down.
func TestMetrics_AlertsUnreadable(t *testing.T) {
	logs := captureLogs(t)
	health := feedhealth.NewFeedHealth(time.Now)
	feedhealthtest.Record(health, feedhealth.HealthReports, http.StatusCreated)
	alerts := alerting.NewAlertWatcher(&apitest.FakeTripLister{Err: errors.New("database down")}, alertingtest.Settings)

	m := scrape(t, metricsMux(t, health, nil, alerts))

	assert.Equal(t, "0", m.value(t, "vehicle_positions_alerts_listed"))
	assert.NotContains(t, m.types, "vehicle_positions_alerts")
	assert.Equal(t, "1", m.value(t, `vehicle_positions_reports_total{outcome="accepted"}`))
	assert.Contains(t, logs.String(), "level=ERROR msg=\"metrics: failed to list alerts\"")
	assert.Contains(t, logs.String(), "database down")
}

// TestMetrics_AgreeWithTheHealthPage reads the same counts through the Health
// page and /metrics on one server, so the two cannot drift apart.
func TestMetrics_AgreeWithTheHealthPage(t *testing.T) {
	clock := feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart)
	health := feedhealth.NewFeedHealth(clock.Now)
	// Distinct counts per outcome, so a label swapped in /metrics shows.
	statuses := []struct {
		endpoint feedhealth.HealthEndpoint
		status   int
		times    int
	}{
		{feedhealth.HealthReports, http.StatusCreated, 9},
		{feedhealth.HealthReports, http.StatusConflict, 1},
		{feedhealth.HealthReports, http.StatusForbidden, 2},
		{feedhealth.HealthReports, http.StatusTooManyRequests, 3},
		{feedhealth.HealthReports, http.StatusBadGateway, 4},
		{feedhealth.HealthFeed, http.StatusOK, 8},
		{feedhealth.HealthFeed, http.StatusUnauthorized, 5},
		{feedhealth.HealthFeed, http.StatusBadRequest, 6},
		{feedhealth.HealthFeed, http.StatusInternalServerError, 7},
	}
	for _, s := range statuses {
		for range s.times {
			feedhealthtest.Record(health, s.endpoint, s.status)
		}
	}
	for _, vehicle := range []string{"bus-1", "bus-2", "bus-3"} {
		feedhealthtest.SendReport(t, health, "/api/v1/locations", vehicle, http.StatusCreated)
	}
	// Push the first minute out of the hour, so the hour and the total differ.
	clock.Advance(time.Hour)
	for range 2 {
		feedhealthtest.Record(health, feedhealth.HealthReports, http.StatusCreated)
	}
	feedhealthtest.Record(health, feedhealth.HealthFeed, http.StatusOK)
	feedhealthtest.SendReport(t, health, "/api/v1/locations", "bus-1", http.StatusCreated)
	clock.Advance(time.Minute)

	h := newHealthTestHandler(t, health)
	req := httptest.NewRequest(http.MethodGet, "/admin/health", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	page := w.Body.String()
	summary := admintest.HealthTableRows(t, page, "health-summary")
	require.Len(t, summary, 10)

	m := scrape(t, h)

	series := func(family string) []string {
		return []string{
			m.value(t, `vehicle_positions_reports_`+family+`{outcome="accepted"}`),
			m.value(t, `vehicle_positions_reports_`+family+`{outcome="ignored"}`),
			m.value(t, `vehicle_positions_reports_`+family+`{outcome="invalid"}`),
			m.value(t, `vehicle_positions_reports_`+family+`{outcome="unauthorized"}`),
			m.value(t, `vehicle_positions_reports_`+family+`{outcome="rate_limited"}`),
			m.value(t, `vehicle_positions_reports_`+family+`{outcome="server_error"}`),
			m.value(t, `vehicle_positions_feed_fetches_`+family+`{outcome="served"}`),
			m.value(t, `vehicle_positions_feed_fetches_`+family+`{outcome="refused"}`),
			m.value(t, `vehicle_positions_feed_fetches_`+family+`{outcome="invalid"}`),
			m.value(t, `vehicle_positions_feed_fetches_`+family+`{outcome="server_error"}`),
		}
	}
	lastHour, total := admintest.HealthColumn(summary, 0), admintest.HealthColumn(summary, 1)
	require.NotEqual(t, lastHour, total, "the fixture must tell the hour from the total")
	assert.Equal(t, lastHour, series("last_hour"))
	assert.Equal(t, total, series("total"))
	assert.Equal(t, []string{"15", "0", "1", "2", "3", "4", "9", "5", "6", "7"}, total)

	vehicles := m.value(t, "vehicle_positions_vehicles_reporting")
	assert.Equal(t, "1", vehicles)
	assert.Contains(t, page, `<span class="tile-label">Vehicles reporting</span><span class="tile-value"><span class="count-up" data-count="`+vehicles+`">`)
}

// TestMetrics_NoSecrets fills the server with everything private it holds and
// checks none of it reaches the scrape: the counts are all /metrics carries.
func TestMetrics_NoSecrets(t *testing.T) {
	const gtfsKey = "gtfs-agency-key-5ecret"
	source := "https://gtfs.example.org/feed.zip?api_key=" + gtfsKey
	catalog, _ := fixtureCatalog(t, source, time.Now())

	now := time.Now()
	trips := &apitest.FakeTripLister{}
	alerts := alerting.NewAlertWatcher(trips, alertingtest.Settings)
	alerts.SetWatchingSince(now.Add(-time.Hour))
	alertingtest.ReportAt(alerts, "bus-quiet", alertingtest.AlertStop, now.Add(-5*time.Minute))
	trip := alertingtest.AlertTrip("bus-quiet", now.Add(-time.Hour))
	trip.DriverName = "driver.private@agency.example"
	trips.Trips = []model.TripSummary{trip}

	health := feedhealth.NewFeedHealth(time.Now)
	feedhealthtest.SendReport(t, health, "/api/v1/locations", "bus-quiet", http.StatusCreated)

	m := scrape(t, metricsMux(t, health, catalog, alerts))
	require.Equal(t, "1", m.value(t, `vehicle_positions_alerts{kind="quiet"}`), "the alert holding the driver's address must be counted")

	for _, secret := range []string{
		apitest.TestMetricsToken, string(authtest.TestSecret), gtfsKey, "gtfs.example.org",
		"driver.private@agency.example", "@", "bus-quiet", "Bus 7", "T1",
	} {
		assert.NotContains(t, m.body, secret)
	}
}

// TestMetricsRoute_RefusalsAreNotLoggedEachTime sends a scanner's burst at
// /metrics through the real mux: one WARN line, not one per request.
func TestMetricsRoute_RefusalsAreNotLoggedEachTime(t *testing.T) {
	logs := captureLogs(t)
	mux := metricsMux(t, feedhealth.NewFeedHealth(time.Now), nil, quietAlerts())

	for range 50 {
		require.Equal(t, http.StatusUnauthorized, apitest.GetMetrics(mux, "Bearer wrong").Code)
	}

	assert.Equal(t, 1, strings.Count(logs.String(), "metrics request refused"), logs.String())
}
