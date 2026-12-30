package api

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/config"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/retention"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// metricsTokenMinLength is the shortest METRICS_TOKEN accepted, the same floor
// as JWT_SECRET: the token is the only thing between the internet and the
// endpoint, and nothing rate-limits guesses at it.
const metricsTokenMinLength = 32

// metricsContentType is version 0.0.4 of the Prometheus text exposition
// format, the one every Prometheus server and agent can read.
const metricsContentType = "text/plain; version=0.0.4; charset=utf-8"

// metricsTokenFromEnv reads METRICS_ENABLED and METRICS_TOKEN. It returns the
// token when /metrics is on and "" when it is off. On means a token is
// required: there is no unauthenticated mode, because whether the server's
// port is reachable only from the scraper depends on a firewall or proxy the
// server cannot see.
func metricsTokenFromEnv() (string, error) {
	enabled, err := config.EnvBool("METRICS_ENABLED", false)
	if err != nil {
		return "", err
	}
	if !enabled {
		return "", nil
	}
	token := os.Getenv("METRICS_TOKEN")
	if token == "" {
		return "", errors.New("METRICS_TOKEN must be set when METRICS_ENABLED is true")
	}
	if len(token) < metricsTokenMinLength {
		return "", fmt.Errorf("METRICS_TOKEN must be at least %d characters", metricsTokenMinLength)
	}
	return token, nil
}

// MetricsSettingFromEnv is the /metrics setting main hands newMux: the token
// when /metrics is on, "" when it is off. Settings it cannot use leave the
// route off with an ERROR rather than stopping the server: off is the
// direction that exposes nothing, and the scraper reports the target down at
// its first scrape, so the mistake is seen at once without taking the feed
// down over a monitoring setting.
func MetricsSettingFromEnv() string {
	token, err := metricsTokenFromEnv()
	if err != nil {
		slog.Error("metrics disabled: invalid configuration", "error", err)
		return ""
	}
	if token != "" {
		slog.Info("metrics enabled at /metrics; scrapers must send the METRICS_TOKEN bearer token")
	}
	return token
}

// metricsRefusalLogInterval is the most often a refused /metrics request is
// logged.
const metricsRefusalLogInterval = time.Minute

// metricsRefusalLog logs refused /metrics requests at most once an interval.
// /metrics is a path internet scanners probe, so a WARN for each refusal would
// bury the lines that matter. One line a minute still shows a scraper sent the
// wrong token, and its suppressed count says how many refusals went unlogged
// since the line before, so a flood of guesses still shows.
type metricsRefusalLog struct {
	interval time.Duration
	now      func() time.Time

	mu         sync.Mutex
	next       time.Time // the zero time until the first refusal
	suppressed int
}

func newMetricsRefusalLog(interval time.Duration, now func() time.Time) *metricsRefusalLog {
	return &metricsRefusalLog{interval: interval, now: now}
}

// refused logs this refusal unless another was logged within the interval,
// in which case it only counts it.
func (l *metricsRefusalLog) refused(reason, ip string) {
	l.mu.Lock()
	now := l.now()
	if now.Before(l.next) {
		l.suppressed++
		l.mu.Unlock()
		return
	}
	suppressed := l.suppressed
	l.suppressed = 0
	l.next = now.Add(l.interval)
	l.mu.Unlock()
	slog.Warn("metrics request refused", "reason", reason, "ip", ip, "suppressed", suppressed)
}

// RequireMetricsToken admits a request carrying "Authorization: Bearer
// <token>". Both sides are hashed before the constant-time compare, so the
// comparison takes as long whatever the length of the guess.
func RequireMetricsToken(token string, trustProxy bool) func(http.Handler) http.Handler {
	return requireMetricsTokenWith(token, trustProxy, newMetricsRefusalLog(metricsRefusalLogInterval, time.Now))
}

func requireMetricsTokenWith(token string, trustProxy bool, refusals *metricsRefusalLog) func(http.Handler) http.Handler {
	want := sha256.Sum256([]byte(token))
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			reason := "no bearer token"
			if ok {
				sum := sha256.Sum256([]byte(got))
				if subtle.ConstantTimeCompare(sum[:], want[:]) == 1 {
					next.ServeHTTP(w, r)
					return
				}
				reason = "wrong token"
			}
			refusals.refused(reason, httpx.ClientIP(r, trustProxy))
			w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "a valid metrics token is required"})
		})
	}
}

// DatabasePoolStatsProvider supplies a snapshot of PostgreSQL connection-pool
// statistics without exposing the pool itself to the API package.
type DatabasePoolStatsProvider interface {
	PoolStats() store.PoolStats
}

// RetentionStatsProvider supplies a snapshot of background retention pruner
// statistics without exposing the pruners themselves to the API package.
type RetentionStatsProvider interface {
	RetentionStats() retention.RetentionStats
}

// ArrivalReloadStatsProvider supplies a snapshot of arrivals table reads.
type ArrivalReloadStatsProvider interface {
	ArrivalReloadStats() *arrivals.ReloadStats
}

// HandleMetrics serves the counts the Health page shows, the schedule the
// Overview names and the open alerts, in the Prometheus text format. It is
// written by hand: the format is a few lines of text, and the counts already
// live in feedhealth.FeedHealth, so the Prometheus client library would only add a
// dependency and a second registry to keep in step with the first.
//
// Only counts go out, under fixed labels and the build's Go version and
// commit. The GTFS source URL is left out, since an agency's feed URL can
// carry its API key. Working out the alerts reads the active and recent trips,
// the same two queries the Alerts page makes each time it reloads.
func HandleMetrics(catalog *GTFSCatalog, alerts *alerting.AlertWatcher, health *feedhealth.FeedHealth, poolStats DatabasePoolStatsProvider, retentionStats RetentionStatsProvider, arrivalStats ArrivalReloadStatsProvider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var out bytes.Buffer
		snap := health.Snapshot()

		reports := func(p feedhealth.HealthPeriod) []metricSample {
			return []metricSample{
				{metricLabel("outcome", "accepted"), p.Reports.Accepted},
				{metricLabel("outcome", "ignored"), p.Reports.Ignored},
				{metricLabel("outcome", "invalid"), p.Reports.Invalid},
				{metricLabel("outcome", "unauthorized"), p.Reports.Unauthorized},
				{metricLabel("outcome", "rate_limited"), p.Reports.RateLimited},
				{metricLabel("outcome", "server_error"), p.Reports.ServerError},
			}
		}
		fetches := func(f feedhealth.FeedOutcomes) []metricSample {
			return []metricSample{
				{metricLabel("outcome", "served"), f.Served},
				{metricLabel("outcome", "refused"), f.Refused},
				{metricLabel("outcome", "invalid"), f.Invalid},
				{metricLabel("outcome", "server_error"), f.ServerError},
			}
		}
		writeMetric(&out, "vehicle_positions_reports_total", "counter",
			"Position reports from driver phones since the server started, by outcome.", reports(snap.Total)...)
		writeMetric(&out, "vehicle_positions_reports_last_hour", "gauge",
			"Position reports from driver phones over the last hour, by outcome, as the Health page counts them.", reports(snap.LastHour)...)
		writeMetric(&out, "vehicle_positions_feed_fetches_total", "counter",
			"Fetches of the GTFS-RT feed since the server started, by outcome.", fetches(snap.Total.Feed)...)
		writeMetric(&out, "vehicle_positions_feed_fetches_last_hour", "gauge",
			"Fetches of the GTFS-RT feed over the last hour, by outcome, as the Health page counts them.", fetches(snap.LastHour.Feed)...)
		var byFeed []metricSample
		for _, total := range health.FeedTypeTotals() {
			feedLabel := metricLabel("feed", total.Feed)
			for _, sample := range fetches(total.Outcomes) {
				sample.labels = feedLabel + "," + sample.labels
				byFeed = append(byFeed, sample)
			}
		}
		writeMetric(&out, "vehicle_positions_feed_fetches_by_type_total", "counter",
			"Fetches of each GTFS-RT feed since the server started, by feed and outcome.", byFeed...)
		writeMetric(&out, "vehicle_positions_vehicles_reporting", "gauge",
			"Vehicles with a live report accepted in the last full minute, the Health page's Vehicles reporting tile.",
			metricSample{value: uint64(feedhealth.NewHealthSummary(snap).Vehicles)})

		if poolStats != nil {
			stats := poolStats.PoolStats()

			writeMetric(&out, "vehicle_positions_db_pool_connections", "gauge",
				"Current PostgreSQL connection counts by state. Total includes acquired, idle and constructing connections.",
				metricSample{labels: metricLabel("state", "acquired"), value: uint64(stats.AcquiredConns)},
				metricSample{labels: metricLabel("state", "idle"), value: uint64(stats.IdleConns)},
				metricSample{labels: metricLabel("state", "total"), value: uint64(stats.TotalConns)},
				metricSample{labels: metricLabel("state", "constructing"), value: uint64(stats.ConstructingConns)})
			writeMetric(&out, "vehicle_positions_db_pool_max_connections", "gauge",
				"Maximum configured PostgreSQL connection-pool capacity.",
				metricSample{value: uint64(stats.MaxConns)})

			writeMetric(&out, "vehicle_positions_db_pool_acquires_total", "counter",
				"Successful PostgreSQL connection acquisitions since the server started.",
				metricSample{value: uint64(stats.AcquireCount)})
			writeMetric(&out, "vehicle_positions_db_pool_canceled_acquires_total", "counter",
				"PostgreSQL connection acquisition attempts canceled by their context since the server started.",
				metricSample{value: uint64(stats.CanceledAcquireCount)})
			writeMetric(&out, "vehicle_positions_db_pool_empty_acquires_total", "counter",
				"Successful connection acquisitions that waited because the pool was empty, since the server started.",
				metricSample{value: uint64(stats.EmptyAcquireCount)})

			writeMetric(&out, "vehicle_positions_db_pool_connections_created_total", "counter",
				"PostgreSQL connection construction attempts initiated by the pool, including failed attempts, since the server started.",
				metricSample{value: uint64(stats.NewConnsCount)})
			writeMetric(&out, "vehicle_positions_db_pool_connections_destroyed_total", "counter",
				"PostgreSQL connections destroyed by the pool since the server started, by reason.",
				metricSample{labels: metricLabel("reason", "max_lifetime"), value: uint64(stats.MaxLifetimeDestroyCount)},
				metricSample{labels: metricLabel("reason", "idle"), value: uint64(stats.MaxIdleDestroyCount)})
		}

		if ix := scheduleOf(catalog); ix != nil {
			stats := ix.Stats()
			writeMetric(&out, "vehicle_positions_gtfs_loaded_timestamp_seconds", "gauge",
				"When the GTFS schedule in use was downloaded, in Unix seconds.", metricSample{value: uint64(stats.LoadedAt.Unix())})
			writeMetric(&out, "vehicle_positions_gtfs_checked_timestamp_seconds", "gauge",
				"When the schedule in use was last loaded or confirmed unchanged, in Unix seconds.", metricSample{value: uint64(stats.CheckedAt.Unix())})
			if end := ix.ScheduledServiceEnd(); end.Unix() > 0 {
				writeMetric(&out, "vehicle_positions_gtfs_service_ends_timestamp_seconds", "gauge",
					"When the last scheduled trip of the loaded feed finishes, in Unix seconds.", metricSample{value: uint64(end.Unix())})
			}
			writeMetric(&out, "vehicle_positions_gtfs_routes", "gauge",
				"Routes in the GTFS schedule in use.", metricSample{value: uint64(stats.Routes)})
			writeMetric(&out, "vehicle_positions_gtfs_trips", "gauge",
				"Trips in the GTFS schedule in use.", metricSample{value: uint64(stats.Trips)})
		}

		if arrivalStats != nil {
			if stats := arrivalStats.ArrivalReloadStats(); stats != nil {
				writeMetric(&out, "vehicle_positions_arrival_table_reloads_total", "counter",
					"Completed reads of the learned arrival travel times since startup, by outcome.",
					metricSample{labels: metricLabel("outcome", "success"), value: stats.Success},
					metricSample{labels: metricLabel("outcome", "error"), value: stats.Errors})
				writeMetric(&out, "vehicle_positions_arrival_table_rows", "gauge",
					"Learned stop-pair, day-type and hour rows used by arrival predictions.",
					metricSample{value: uint64(stats.Rows)})
				if !stats.LastSuccess.IsZero() {
					writeMetric(&out, "vehicle_positions_arrival_table_last_success_timestamp_seconds", "gauge",
						"When the learned arrival travel times were last read successfully, in Unix seconds.",
						metricSample{value: uint64(stats.LastSuccess.Unix())})
				}
			}
		}

		listed := uint64(1)
		open, err := alerts.List(r.Context(), time.Now())
		if err != nil {
			// The rest of the scrape still goes out: failing it would read as
			// the whole server down when only the database is.
			slog.Error("metrics: failed to list alerts", "error", err)
			listed = 0
		} else {
			writeMetric(&out, "vehicle_positions_alerts", "gauge",
				"Open alerts, the ones the Alerts page lists, by kind.", alertCounts(open)...)
		}
		writeMetric(&out, "vehicle_positions_alerts_listed", "gauge",
			"1 when the open alerts were worked out for this scrape, 0 when they could not be and vehicle_positions_alerts is left out.",
			metricSample{value: listed})

		if alerts != nil {
			if stats := alerts.WebhookStats(r.Context()); stats != nil {
				if stats.Pending >= 0 {
					writeMetric(&out, "vehicle_positions_alert_webhook_outbox_pending", "gauge",
						"Number of alert webhook posts queued for delivery, including posts held in memory when the outbox could not be written.",
						metricSample{value: uint64(stats.Pending)})
				}
				writeMetric(&out, "vehicle_positions_alert_webhook_deliveries_total", "counter",
					"Total alert webhook delivery outcomes completed since the server started, by outcome; failed counts posts the server gave up on; one retried from the Alerts page is counted again by its new outcome.",
					metricSample{labels: metricLabel("outcome", "delivered"), value: stats.Delivered},
					metricSample{labels: metricLabel("outcome", "failed"), value: stats.Failed})
				writeMetric(&out, "vehicle_positions_alert_webhook_delivery_attempts_total", "counter",
					"Total HTTP post attempts initiated to the webhook endpoint since the server started.",
					metricSample{value: stats.Attempts})
			}
		}

		if retentionStats != nil {
			rs := retentionStats.RetentionStats()
			pruners := []struct {
				name  string
				stats retention.PrunerStats
			}{
				{"location", rs.Location},
				{"audit", rs.AuditLog},
				{"tokens", rs.RefreshToken},
				{"webhooks", rs.AlertWebhook},
				{"webhook_attempts", rs.AlertWebhookAttempt},
			}
			var runSamples []metricSample
			var prunedSamples []metricSample
			for _, p := range pruners {
				runSamples = append(runSamples,
					metricSample{labels: metricLabel("pruner", p.name) + "," + metricLabel("status", "success"), value: p.stats.RunsSuccess},
					metricSample{labels: metricLabel("pruner", p.name) + "," + metricLabel("status", "error"), value: p.stats.RunsError},
				)
				prunedSamples = append(prunedSamples,
					metricSample{labels: metricLabel("pruner", p.name), value: p.stats.PrunedRows},
				)
			}
			writeMetric(&out, "vehicle_positions_retention_prune_runs_total", "counter",
				"Total retention pruning sweeps executed since the server started, by pruner and status.",
				runSamples...)
			writeMetric(&out, "vehicle_positions_retention_pruned_rows_total", "counter",
				"Total expired database rows removed by retention pruning sweeps since the server started.",
				prunedSamples...)
		}

		writeMetric(&out, "vehicle_positions_build_info", "gauge",
			"Always 1, labelled with the Go version the server was built with and its source revision.",
			metricSample{labels: buildInfoLabels(), value: 1})

		w.Header().Set("Content-Type", metricsContentType)
		_, _ = w.Write(out.Bytes())
	}
}

// scheduleOf is the schedule in force, nil when there is none.
func scheduleOf(catalog *GTFSCatalog) *rider.Index {
	if catalog == nil {
		return nil
	}
	return catalog.index()
}

// alertCounts counts the open alerts by kind. Every kind the server raises is
// listed, at zero when none is open, so a query for a kind finds 0 rather than
// no data; a kind not in that list still counts under its own name.
func alertCounts(open []alerting.AlertEntry) []metricSample {
	counts := map[string]uint64{alerting.AlertQuiet: 0, alerting.AlertNotMoving: 0, alerting.AlertOffRoute: 0, alerting.AlertNotStarted: 0, alerting.AlertBunched: 0}
	for _, a := range open {
		counts[a.Kind]++
	}
	kinds := make([]string, 0, len(counts))
	for kind := range counts {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	samples := make([]metricSample, 0, len(kinds))
	for _, kind := range kinds {
		samples = append(samples, metricSample{metricLabel("kind", kind), counts[kind]})
	}
	return samples
}

// buildInfoLabels names the Go version and, when the binary was built from a
// git checkout, the commit. The published image is built without .git, so
// there the revision is "unknown".
func buildInfoLabels() string {
	revision := "unknown"
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return metricLabel("goversion", "unknown") + "," + metricLabel("revision", revision)
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && s.Value != "" {
			revision = s.Value
		}
	}
	return metricLabel("goversion", info.GoVersion) + "," + metricLabel("revision", revision)
}

// metricSample is one series of a family: its labels, written as
// metricLabel joins them, and its value.
type metricSample struct {
	labels string
	value  uint64
}

// writeMetric writes one family: its HELP and TYPE lines, then its samples.
func writeMetric(out *bytes.Buffer, name, kind, help string, samples ...metricSample) {
	fmt.Fprintf(out, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	for _, s := range samples {
		out.WriteString(name)
		if s.labels != "" {
			out.WriteString("{" + s.labels + "}")
		}
		out.WriteString(" " + strconv.FormatUint(s.value, 10) + "\n")
	}
}

// metricLabel writes name="value", escaping the value as the text format
// requires.
func metricLabel(name, value string) string {
	value = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(value)
	return name + `="` + value + `"`
}
