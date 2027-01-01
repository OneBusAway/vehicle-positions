package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	// Every GTFS feed names its agency's timezone, and the runtime image
	// ships no zoneinfo, so the database is compiled in.
	_ "time/tzdata"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/config"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/retention"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// appStore is the combined store interface required by newMux and newHandler.
// *Store implements all embedded interfaces.
type appStore interface {
	auth.UserFetcher
	store.UserLister
	store.UserPager
	store.UserGetter
	store.UserCreator
	store.UserUpdater
	store.UserDeleter
	store.UserActivator
	store.UserPasswordUpdater
	store.OwnPasswordChanger
	store.UserRoleCounter
	store.VehicleManager
	store.VehicleIdentityLister
	store.VehiclePager
	store.VehicleInfoUpdater
	store.VehicleActivator
	store.VehicleCreator
	model.LocationStore
	api.LocationHistorySaver
	store.AssignmentCreator
	store.AssignmentDeleter
	store.AssignmentListerByUser
	store.AssignmentListerByVehicle
	store.AssignmentRosterLister
	store.CSVImporter
	store.TripStarter
	store.TripEnder
	store.TripByIDEnder
	model.TripLister
	store.TripSummaryGetter
	store.TripLocationLister
	store.TripLocationPageLister
	store.TripAlertLister
	store.ActiveTripsByVehicleLister
	api.HealthChecker
	store.LocationHistoryLister
	store.VehicleChecker
	store.DriverVehicleLister
	store.AdminStatsCounter
	store.RiderRegistrar
	store.RiderReader
	store.RideStarter
	store.RidePointRecorder
	store.RideFinisher
	store.RideLister
	store.RideHistorySearcher
	store.RideDayCounter
	store.RiderStatsReader
	store.RidePointPruner
	store.APIKeyStore
	store.APIKeyManager
	store.APIKeyCounter
	store.NoticeReader
	store.EndedNoticeSearcher
	notices.Writer
	store.TokenRevoker
	store.RiderTokenRevoker
	store.TokenChecker
	store.RefreshTokenCreator
	store.RefreshTokenGetter
	store.RefreshTokenRotator
	store.RefreshTokenDeleter
	alerting.AlertHistoryStore
	alerting.AlertWebhookStore
	alerting.ClearedAlertLister
	store.AlertsRaisedLister
	audit.AuditLogLister
	audit.SignInRecorder
	auth.FailedSignInNoter
	admin.AlertWebhookAdminStore
}

// serverStore is what the server runs on: the database, with the failed
// sign-ins noted for the recorder that writes them to it in the background.
type serverStore struct {
	*store.Store
	auth.FailedSignInNoter
}

type serverStoreWithRetention struct {
	serverStore
	workerMetrics
}

type workerMetrics struct {
	*retention.Registry
	learner *arrivals.Learner
}

func (m workerMetrics) ArrivalReloadStats() *arrivals.ReloadStats {
	return m.learner.ReloadStats()
}

// These interfaces are optional at route setup, so ensure the production
// wrapper keeps exposing the metrics sources to the handler.
var (
	_ api.DatabasePoolStatsProvider  = serverStoreWithRetention{}
	_ api.RetentionStatsProvider     = serverStoreWithRetention{}
	_ api.ArrivalReloadStatsProvider = serverStoreWithRetention{}
)

// newMux wires all application routes and returns the configured ServeMux.
// Extracting route registration here allows tests to build the real mux
// without a live database, catching middleware wiring gaps like the one fixed
// in issue #82.
func newMux(store appStore, tracker *tracking.Tracker, rateLimiter *auth.VehicleRateLimiter, jwtSecret []byte, ttls auth.TokenTTLs,
	startTime time.Time, loginLimiter *auth.LoginRateLimiter, refreshLimiter *auth.RefreshRateLimiter, trustProxy, feedAuthEnabled bool,
	metricsToken string, riderSvc *api.RiderService, catalog *api.GTFSCatalog, appConfig *api.DriverAppConfig, alerts *alerting.AlertWatcher,
	reports *reporting.ServiceReporter, health *feedhealth.FeedHealth, board *notices.Board) *http.ServeMux {
	return newMuxWithAlertClock(store, tracker, rateLimiter, jwtSecret, ttls, startTime, loginLimiter, refreshLimiter, trustProxy, feedAuthEnabled,
		metricsToken, riderSvc, catalog, appConfig, alerts, reports, health, board, time.Now)
}

func newMuxWithAlertClock(store appStore, tracker *tracking.Tracker, rateLimiter *auth.VehicleRateLimiter, jwtSecret []byte, ttls auth.TokenTTLs,
	startTime time.Time, loginLimiter *auth.LoginRateLimiter, refreshLimiter *auth.RefreshRateLimiter, trustProxy, feedAuthEnabled bool,
	metricsToken string, riderSvc *api.RiderService, catalog *api.GTFSCatalog, appConfig *api.DriverAppConfig, alerts *alerting.AlertWatcher,
	reports *reporting.ServiceReporter, health *feedhealth.FeedHealth, board *notices.Board, alertNow func() time.Time) *http.ServeMux {
	if alertNow == nil {
		alertNow = time.Now
	}
	mux := http.NewServeMux()

	authMiddleware := auth.RequireAuth(jwtSecret, store)
	driverMiddleware := auth.RequireDriverAPI(jwtSecret, store)
	reportMiddleware := auth.RequireDriverReports(jwtSecret, store)
	adminMiddleware := auth.RequireAdmin(trustProxy)
	if appConfig == nil {
		appConfig = &api.DriverAppConfig{}
	}
	riderEstimates, riderStatus := riderOrOff(riderSvc)

	mux.Handle("POST /api/v1/auth/login", auth.HandleLogin(store, store, store, jwtSecret, ttls, loginLimiter, trustProxy))
	mux.Handle("POST /api/v1/auth/refresh", auth.HandleRefreshToken(store, jwtSecret, ttls, refreshLimiter, trustProxy))
	mux.Handle("POST /api/v1/auth/logout", authMiddleware(auth.HandleLogout(store, store, trustProxy)))
	mux.Handle("POST /api/v1/auth/password", driverMiddleware(auth.HandleChangePassword(store, loginLimiter, trustProxy)))
	// Outermost, so a request the auth middleware refuses is counted too.
	countReports := health.Count(feedhealth.HealthReports)
	countFeed := health.Count(feedhealth.HealthFeed)
	positions := feeds.HandleGetFeed(tracker, riderEstimates)
	tripUpdates := feeds.HandleGetTripUpdates(tracker)
	serviceAlerts := feeds.HandleGetServiceAlerts(board)
	if feedAuthEnabled {
		// One middleware for every feed, so a consumer polling them shares one
		// key's grace window and last-used stamp.
		apiKey := auth.RequireAPIKey(store, trustProxy)
		mux.Handle("GET /gtfs-rt/vehicle-positions", countFeed(apiKey(positions)))
		mux.Handle("GET /gtfs-rt/trip-updates", countFeed(apiKey(tripUpdates)))
		mux.Handle("GET /gtfs-rt/service-alerts", countFeed(apiKey(serviceAlerts)))
	} else {
		mux.Handle("GET /gtfs-rt/vehicle-positions", countFeed(positions))
		mux.Handle("GET /gtfs-rt/trip-updates", countFeed(tripUpdates))
		mux.Handle("GET /gtfs-rt/service-alerts", countFeed(serviceAlerts))
	}
	mux.Handle("GET /api/v1/admin/status", authMiddleware(adminMiddleware(api.HandleAdminStatus(tracker, startTime))))
	mux.Handle("GET /api/v1/admin/vehicles", authMiddleware(adminMiddleware(api.HandleListVehicles(store))))
	mux.Handle("GET /api/v1/admin/vehicles/live", authMiddleware(adminMiddleware(api.HandleLiveVehicles(tracker, store, store))))
	mux.Handle("GET /api/v1/admin/vehicles/{id}", authMiddleware(adminMiddleware(api.HandleGetVehicle(store))))
	mux.Handle("POST /api/v1/admin/vehicles", authMiddleware(adminMiddleware(api.HandleUpsertVehicle(store))))
	mux.Handle("DELETE /api/v1/admin/vehicles/{id}", authMiddleware(adminMiddleware(api.HandleDeactivateVehicle(store, tracker))))
	mux.Handle("GET /api/v1/admin/vehicles/{vehicleID}/locations", authMiddleware(adminMiddleware(api.HandleGetLocationHistory(store, store))))
	mux.Handle("GET /api/v1/admin/trips", authMiddleware(adminMiddleware(api.HandleListTrips(store))))
	mux.Handle("GET /api/v1/admin/trips/{id}", authMiddleware(adminMiddleware(api.HandleGetTrip(store))))
	mux.Handle("GET /api/v1/admin/trips/{id}/locations", authMiddleware(adminMiddleware(api.HandleTripLocations(store))))
	mux.Handle("POST /api/v1/admin/trips/{id}/end", authMiddleware(adminMiddleware(api.HandleAdminEndTrip(store, tracker))))
	mux.Handle("GET /api/v1/admin/alerts", authMiddleware(adminMiddleware(api.HandleListAlerts(alerts))))
	mux.Handle("GET /api/v1/admin/reports/service", authMiddleware(adminMiddleware(api.HandleServiceReport(reports))))
	mux.Handle("GET /api/v1/admin/reports/drivers", authMiddleware(adminMiddleware(api.HandleDriverReport(reports))))
	mux.Handle("GET /api/v1/admin/health", authMiddleware(adminMiddleware(feedhealth.HandleFeedHealth(health))))
	mux.Handle("GET /api/v1/admin/audit", authMiddleware(adminMiddleware(api.HandleListAuditEntries(store, reports.Index))))
	mux.Handle("GET /api/v1/admin/notices", authMiddleware(adminMiddleware(api.HandleListNotices(store, board))))
	mux.Handle("GET /api/v1/admin/notices/{id}", authMiddleware(adminMiddleware(api.HandleGetNotice(store, board))))
	mux.Handle("POST /api/v1/admin/notices", authMiddleware(adminMiddleware(api.HandleCreateNotice(store, board))))
	mux.Handle("PUT /api/v1/admin/notices/{id}", authMiddleware(adminMiddleware(api.HandleUpdateNotice(store, board))))
	mux.Handle("POST /api/v1/admin/notices/{id}/end", authMiddleware(adminMiddleware(api.HandleEndNotice(store, board))))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /ready", api.HandleReadiness(store))
	if metricsToken != "" {
		poolStats, _ := store.(api.DatabasePoolStatsProvider)
		retentionStats, _ := store.(api.RetentionStatsProvider)
		arrivalStats, _ := store.(api.ArrivalReloadStatsProvider)
		mux.Handle("GET /metrics", api.RequireMetricsToken(metricsToken, trustProxy)(api.HandleMetrics(catalog, alerts, health, poolStats, retentionStats, arrivalStats)))
	}

	// The driver app's own routes. A viewer may read the admin but not drive,
	// so these refuse one; everything else a viewer signs in for is behind
	// adminMiddleware, which lets it read and refuses its writes.
	mux.Handle("POST /api/v1/locations", countReports(reportMiddleware(api.HandlePostLocation(alertFeed{LocationStore: store, alerts: alerts, now: alertNow}, tracker, rateLimiter))))
	// Built here rather than passed in like the others: it lives as long as the mux, and nothing
	// else needs to reach it.
	historyLimiter := auth.NewKeyedRateLimiter(api.HistoryUploadInterval, api.HistoryUploadBurst, false)
	mux.Handle("POST /api/v1/locations/history", countReports(reportMiddleware(api.HandlePostLocationHistory(store, historyLimiter))))
	mux.Handle("POST /api/v1/trips/start", driverMiddleware(api.HandleStartTrip(store, catalog, tracker)))
	mux.Handle("POST /api/v1/trips/end", driverMiddleware(api.HandleEndTrip(store, tracker)))
	mux.Handle("GET /api/v1/trips", driverMiddleware(api.HandleListMyTrips(store, catalog)))
	mux.Handle("GET /api/v1/vehicles", driverMiddleware(api.HandleListMyVehicles(store)))
	// Both are registered whether or not they are configured: an unconfigured
	// server answers with a null URL, so a 404 only ever means one older than the
	// route.
	mux.Handle("GET /api/v1/map", driverMiddleware(api.HandleMapConfig(appConfig.MapPMTilesURL)))
	mux.Handle("GET /api/v1/agency", driverMiddleware(api.HandleAgency(appConfig.PrivacyPolicyURL)))

	// Admin user management
	mux.Handle("GET /api/v1/admin/users", authMiddleware(adminMiddleware(api.HandleListUsers(store))))
	mux.Handle("GET /api/v1/admin/users/{id}", authMiddleware(adminMiddleware(api.HandleGetUser(store))))
	mux.Handle("POST /api/v1/admin/users", authMiddleware(adminMiddleware(api.HandleCreateUser(store))))
	mux.Handle("PUT /api/v1/admin/users/{id}", authMiddleware(adminMiddleware(api.HandleUpdateUser(store))))
	mux.Handle("DELETE /api/v1/admin/users/{id}", authMiddleware(adminMiddleware(api.HandleDeleteUser(store))))

	// Admin user-vehicle assignments
	mux.Handle("POST /api/v1/admin/assignments", authMiddleware(adminMiddleware(api.HandleCreateAssignment(store))))
	mux.Handle("DELETE /api/v1/admin/users/{userID}/vehicles/{vehicleID}", authMiddleware(adminMiddleware(api.HandleDeleteAssignment(store))))
	mux.Handle("GET /api/v1/admin/users/{id}/vehicles", authMiddleware(adminMiddleware(api.HandleListUserVehicles(store))))
	mux.Handle("GET /api/v1/admin/vehicles/{id}/users", authMiddleware(adminMiddleware(api.HandleListVehicleUsers(store))))

	// Admin feed API keys
	mux.Handle("GET /api/v1/admin/api-keys", authMiddleware(adminMiddleware(api.HandleListAPIKeys(store))))
	mux.Handle("POST /api/v1/admin/api-keys", authMiddleware(adminMiddleware(api.HandleCreateAPIKey(store))))
	mux.Handle("DELETE /api/v1/admin/api-keys/{id}", authMiddleware(adminMiddleware(api.HandleDeactivateAPIKey(store))))

	// Rider mode. The admin endpoints exist whether or not it is enabled — a
	// disabled server reports {"enabled":false} rather than 404 — while the
	// rider API itself is registered only when there is a service to serve it.
	mux.Handle("GET /api/v1/admin/rider/status", authMiddleware(adminMiddleware(api.HandleRiderAdminStatus(riderStatus))))
	mux.Handle("GET /api/v1/admin/rider/rides", authMiddleware(adminMiddleware(api.HandleRiderAdminRides(store))))
	if riderSvc != nil {
		api.RegisterRiderRoutes(mux, riderSvc, store, store)
	}

	// The GTFS catalog is served whether or not rider mode is on. newMux
	// registers its routes only when given one (404 otherwise); main always
	// passes one, because the server refuses to start without a schedule.
	// The admin's map and search read it too, so it takes any staff role.
	if catalog != nil {
		api.RegisterGTFSRoutes(mux, authMiddleware, catalog)
	}

	return mux
}

// newHandler composes the full application handler: the JSON API mux, the
// optional server-rendered admin UI (mounted only when cfg.enabled), and
// CSRF protection wrapping the whole thing. It is the single place routes
// and cross-cutting middleware come together.
func newHandler(store appStore, tracker *tracking.Tracker, rateLimiter *auth.VehicleRateLimiter,
	loginLimiter, adminLoginLimiter *auth.LoginRateLimiter, refreshLimiter *auth.RefreshRateLimiter, jwtSecret []byte, ttls auth.TokenTTLs, startTime time.Time,
	cfg admin.AdminUIConfig, feedAuthEnabled bool, metricsToken string, riderSvc *api.RiderService, catalog *api.GTFSCatalog, appConfig *api.DriverAppConfig, alerts *alerting.AlertWatcher, reports *reporting.ServiceReporter, health *feedhealth.FeedHealth, board *notices.Board) (http.Handler, error) {

	mux := newMux(store, tracker, rateLimiter, jwtSecret, ttls, startTime, loginLimiter, refreshLimiter, cfg.TrustProxy, feedAuthEnabled, metricsToken, riderSvc, catalog, appConfig, alerts, reports, health, board)

	if cfg.Enabled {
		ui, err := admin.NewAdminUI(store, tracker, alerts, reports, health, jwtSecret, adminLoginLimiter, cfg)
		if err != nil {
			return nil, fmt.Errorf("init admin UI: %w", err)
		}
		// admin.NewAdminUI starts from api.RiderOff; a nil *api.RiderService
		// must not take its place, or the Rider mode page gets a nil pointer in
		// an interface.
		if riderSvc != nil {
			ui.SetRider(riderSvc)
		}
		if appConfig != nil {
			ui.SetMapFile(admin.NewMapFile(appConfig.MapPMTilesURL))
		}
		if board != nil {
			ui.SetNotices(board)
		}
		mux.Handle("GET /static/", ui.Static())
		admin.RegisterAdminUI(mux, ui)
	}

	// CSRF: rejects browser cross-origin non-safe requests; clients without
	// Sec-Fetch-Site/Origin headers (Retrofit, curl) are unaffected (spec §4.3).
	csrf := http.NewCrossOriginProtection()
	return csrf.Handler(httpx.RefuseUnstorableURL(httpx.CompressAdminSite(mux))), nil
}

// defaultDatabaseURL is the database the server and its subcommands use when
// DATABASE_URL is unset.
const defaultDatabaseURL = "postgres://postgres:postgres@localhost:5432/vehicle_positions?sslmode=disable"

// Main runs the server until SIGINT or SIGTERM, or runs the subcommand that
// os.Args names and exits. cmd/server calls it and nothing else.
func Main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	subcommand()

	port := config.EnvOrDefault("PORT", "8080")
	databaseURL := config.EnvOrDefault("DATABASE_URL", defaultDatabaseURL)
	maxAge := config.EnvDurationOrDefault("STALENESS_THRESHOLD", 5*time.Minute)

	readTimeout := config.EnvDurationOrDefault("READ_TIMEOUT", 15*time.Second)
	writeTimeout := config.EnvDurationOrDefault("WRITE_TIMEOUT", 15*time.Second)
	idleTimeout := config.EnvDurationOrDefault("IDLE_TIMEOUT", 60*time.Second)

	jwtSecretStr := os.Getenv("JWT_SECRET")
	if jwtSecretStr == "" {
		slog.Error("JWT_SECRET environment variable is not set")
		os.Exit(1)
	}
	if len(jwtSecretStr) < 32 {
		slog.Error("JWT_SECRET must be at least 32 bytes long for HMAC-SHA256 security")
		os.Exit(1)
	}
	jwtSecret := []byte(jwtSecretStr)

	// Checked here, before the database is touched, so a missing schedule
	// fails immediately rather than after migrations.
	gtfsSource, err := gtfsSourceFromEnv()
	if err != nil {
		slog.Error("refusing to start: drivers pick their route and run from a GTFS schedule, and none is configured", "error", err)
		os.Exit(1)
	}

	// Feed auth is opt-in: enabling it rejects every existing consumer that
	// does not yet send a key, so an upgrade must not turn it on silently.
	// A value that isn't a boolean is fatal rather than defaulted: ParseBool
	// rejects "yes" and "on", and falling back to false would leave the feed
	// public while the operator believes it is locked. Checked before the
	// database is touched so a typo fails immediately.
	feedAuthEnabled, err := config.EnvBool("FEED_AUTH_ENABLED", false)
	if err != nil {
		slog.Error("refusing to start: cannot tell whether the GTFS-RT feed should be public", "error", err)
		os.Exit(1)
	}
	if feedAuthEnabled {
		slog.Info("GTFS-RT feed authentication enabled; consumers must send an X-API-Key header")
	}

	// Checked before the database is touched, like the settings above, so a
	// typo fails at once rather than being handed to every driver.
	mapPMTilesURL, err := api.ParseMapPMTilesURL(os.Getenv("MAP_PMTILES_URL"))
	if err != nil {
		slog.Error("refusing to start: invalid driver map file URL", "error", err)
		os.Exit(1)
	}
	api.LogMapPMTilesURL(mapPMTilesURL)
	privacyPolicyURL, err := api.ParsePrivacyPolicyURL(os.Getenv("PRIVACY_POLICY_URL"))
	if err != nil {
		slog.Error("refusing to start: invalid privacy policy URL", "error", err)
		os.Exit(1)
	}
	riderStopURL, err := admin.ParseRiderStopURL(os.Getenv("RIDER_STOP_URL"))
	if err != nil {
		slog.Error("refusing to start: invalid rider app stop page URL", "error", err)
		os.Exit(1)
	}
	appConfig := &api.DriverAppConfig{MapPMTilesURL: mapPMTilesURL, PrivacyPolicyURL: privacyPolicyURL}

	// Checked before the database is touched too. The webhook is off when
	// ALERT_WEBHOOK_URL is unset.
	webhookCfg, err := alerting.AlertWebhookConfigFromEnv()
	if err != nil {
		slog.Error("refusing to start: invalid alert webhook setting", "error", err)
		os.Exit(1)
	}

	// Read with the settings above, but unlike them a value it cannot use
	// only leaves /metrics off: see api.MetricsSettingFromEnv.
	metricsToken := api.MetricsSettingFromEnv()

	ttls := auth.TokenTTLs{
		Access:  config.EnvDurationOrDefault("ACCESS_TOKEN_TTL", auth.DefaultAccessTokenTTL),
		Refresh: config.EnvDurationOrDefault("REFRESH_TOKEN_TTL", auth.DefaultRefreshTokenTTL),
	}
	if err := auth.ValidateTokenTTLs(ttls); err != nil {
		slog.Error("invalid token lifetime configuration", "error", err)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	poolOpts := poolOptionsFromEnv()
	store, err := store.NewStore(ctx, databaseURL, poolOpts)
	if err != nil {
		slog.Error("failed to initialize store", "error", err)
		os.Exit(1)
	}

	if err := store.Migrate(databaseURL); err != nil {
		slog.Error("could not run migrations", "error", err)
		os.Exit(1)
	}

	defer store.Close()

	if be, bp := os.Getenv("ADMIN_BOOTSTRAP_EMAIL"), os.Getenv("ADMIN_BOOTSTRAP_PASSWORD"); be != "" && bp != "" {
		if err := bootstrapAdmin(ctx, store, be, bp); err != nil {
			slog.Error("admin bootstrap failed", "error", err)
			os.Exit(1)
		}
	}
	warnIfNoActiveAdmin(ctx, store)

	// Deferred after the store's Close, so it runs first: the failed sign-ins
	// still to be written need the database.
	failedSignIns := auth.NewFailedSignInRecorder(store, time.Now, time.Tick(auth.FailedSignInSweep))
	defer failedSignIns.Stop()

	tracker := tracking.NewTracker(maxAge)
	defer tracker.Stop()

	rateLimiter := auth.NewVehicleRateLimiter()
	defer rateLimiter.Stop()

	loginLimiter := auth.NewLoginRateLimiter()
	defer loginLimiter.Stop()

	// The admin sign-in has its own budget: drivers starting a shift behind
	// the dispatcher's address must not be able to use it up.
	adminLoginLimiter := auth.NewLoginRateLimiter()
	defer adminLoginLimiter.Stop()

	refreshLimiter := auth.NewRefreshRateLimiter()
	defer refreshLimiter.Stop()

	// Expired refresh tokens are unusable by every path that reads them, and an
	// expired access token is refused whether or not it was revoked, so pruning
	// their rows is garbage collection rather than a retention policy — it runs
	// by default and has no "keep forever" setting. A bad interval only turns the
	// job off: an optional cleanup is not worth refusing to serve vehicles over.
	tokenPruneInterval := config.EnvDurationOrDefault("REFRESH_TOKEN_PRUNE_INTERVAL", time.Hour)
	tokenPruner, err := retention.NewTokenPruner(store, tokenPruneInterval)
	if err != nil {
		slog.Error("token pruning disabled: invalid configuration", "error", err)
	} else {
		defer tokenPruner.Stop()
		slog.Info("token pruning enabled", "interval", tokenPruneInterval.String())
	}

	// Retention is opt-in: a zero period means keep location history forever,
	// which is the behavior every existing deployment has today. Any other value
	// is a deliberate request to delete data, so a bad one is reported rather
	// than quietly ignored.
	// locationRetention is the period the pruner deletes reports after, zero
	// while it is off; the Analytics warmer stops at the same cutoff.
	var locationPruner *retention.LocationPruner
	var locationRetention time.Duration
	if retentionPeriod := config.EnvDurationOrDefault("LOCATION_RETENTION_PERIOD", 0); retentionPeriod != 0 {
		pruneInterval := config.EnvDurationOrDefault("LOCATION_PRUNE_INTERVAL", time.Hour)
		batchSize := config.EnvInt32OrDefault("LOCATION_PRUNE_BATCH_SIZE", 10_000)

		var err error
		locationPruner, err = retention.NewLocationPruner(store, retentionPeriod, pruneInterval, batchSize)
		if err != nil {
			// Refusing to start the whole server would take live vehicle
			// tracking down over an optional feature, so carry on with
			// retention off — the safe direction, since nothing is deleted.
			slog.Error("location retention disabled: invalid configuration", "error", err)
		} else {
			defer locationPruner.Stop()
			locationRetention = retentionPeriod

			if pruneInterval > retentionPeriod {
				slog.Warn("prune interval is longer than the retention period, so points outlive it by up to one interval",
					"interval", pruneInterval.String(), "retention", retentionPeriod.String())
			}

			slog.Info("location retention enabled",
				"retention", retentionPeriod.String(), "interval", pruneInterval.String(), "batch_size", batchSize)
		}
	}

	// The audit log is kept whole by default too; see retention.StartAuditLogRetention.
	auditPruner := retention.StartAuditLogRetention(store)
	if auditPruner != nil {
		defer auditPruner.Stop()
	}

	webhookPruner := retention.StartAlertWebhookRetention(store)
	if webhookPruner != nil {
		defer webhookPruner.Stop()
	}

	webhookAttemptPruner := retention.StartAlertWebhookAttemptRetention(store)
	if webhookAttemptPruner != nil {
		defer webhookAttemptPruner.Stop()
	}

	riderCfg := riderConfigFromEnv()
	// The driver catalog serves the schedule, and rider mode verifies against
	// it when enabled. An empty source was already refused above.
	schedule, err := newGTFSRuntime(ctx, gtfsSource, riderCfg.GTFSRefresh, riderCfg.Thresholds.ScheduleLate, store)
	if err != nil {
		slog.Error("failed to load GTFS", "source", rider.ShownGTFSSource(gtfsSource), "error", err)
		os.Exit(1)
	}
	defer schedule.Stop()
	var riderSvc *api.RiderService
	if riderCfg.Enabled {
		rt, err := newRiderRuntime(ctx, riderCfg, schedule.Index, store, jwtSecret, httpx.TrustProxyHeaders(), tracker)
		if err != nil {
			slog.Error("failed to start rider mode", "error", err)
			os.Exit(1)
		}
		defer rt.Stop()
		riderSvc = rt.svc
	}
	catalog := api.NewGTFSCatalog(schedule.Index, riderCfg.Thresholds)
	learner := startArrivalLearning(store, schedule.Index, riderCfg.Thresholds.MaxShapeDistance)
	defer learner.Stop()
	retentionRegistry := workerMetrics{
		Registry: retention.NewRegistry(locationPruner, auditPruner, tokenPruner, webhookPruner, webhookAttemptPruner),
		learner:  learner,
	}
	// Driver vehicles are placed on their trips against the same schedule, and
	// called off route at the same distance the catalog gives the driver apps.
	tracker.SetTripLocator(tripLocator(schedule.Index, riderCfg.Thresholds.MaxShapeDistance, learner.Predictor()))
	reports := reporting.NewServiceReporter(store, schedule.Index, reporting.ReportSettings{
		OnTimeEarly:      config.EnvNonNegativeDurationOrDefault("REPORT_ON_TIME_EARLY", reporting.DefaultReportOnTimeEarly),
		OnTimeLate:       config.EnvNonNegativeDurationOrDefault("REPORT_ON_TIME_LATE", reporting.DefaultReportOnTimeLate),
		MaxShapeDistance: riderCfg.Thresholds.MaxShapeDistance,
	})
	// Past days of Analytics are worked out ahead of the first look at them.
	reports.SetRetention(locationRetention)
	// The warmer is stopped first (its defer is registered below), then the
	// reporter rejects new reads, cancels unfinished calculations, and waits
	// for detached service-day saves before the store's deferred Close.
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), reporting.ReportShutdownTimeout)
		defer shutdownCancel()
		if err := reports.Stop(shutdownCtx); err != nil {
			slog.Error("analytics report shutdown error", "error", err)
		}
	}()
	warmer := reporting.StartReportWarmer(reports, reporting.ReportWarmInterval)
	defer warmer.Stop()
	// The alerts judge off route against the same schedule, and bunching from
	// where the tracker has placed each vehicle on its trip.
	alerts := alerting.NewAlertWatcher(store, alerting.AlertSettingsFromEnv(riderCfg.Thresholds.MaxShapeDistance))
	alerts.WatchRoutes(schedule.Index)
	alerts.WatchBlocks(store)
	alerts.WatchBunching(tracker.ActiveVehicles)
	stopAlerts := alerting.StartAlertJobs(store, alerts, schedule.Index, webhookCfg, alerting.DefaultAlertWebhookTiming())
	defer stopAlerts()
	if webhookCfg != nil {
		// The host only: a chat service's webhook URL carries its credential.
		slog.Info("alert webhook enabled", "host", webhookCfg.Host, "signed", webhookCfg.Secret != nil,
			"links", webhookCfg.PublicURL != "", "text_only", webhookCfg.TextOnly)
	}

	cutoff := time.Now().Add(-maxAge)
	recentLocations, err := store.GetRecentLocations(ctx, cutoff)
	if err != nil {
		slog.Warn("failed to seed tracker from database", "error", err)
	} else {
		seeded := 0
		for _, loc := range recentLocations {
			// A vehicle whose latest row is an uploaded backlog has nothing
			// current to publish: the feed is for where vehicles are now.
			if loc.Timestamp < cutoff.Unix() {
				continue
			}
			tracker.Update(loc)
			seeded++
		}
		slog.Info("seeded tracker", "active_vehicles", seeded)
	}

	// The service alerts feed serves the rider notices from memory, so it has
	// to know them before the first fetch: without them it would publish an
	// empty feed, and apps would take every notice down.
	openNotices, err := store.ListOpenNotices(ctx, time.Now())
	if err != nil {
		slog.Error("refusing to start: the rider notices could not be read", "error", err)
		os.Exit(1)
	}
	board := notices.NewBoard(openNotices, schedule.Index)

	startTime := time.Now()
	// Counted from here, so the counts and the uptime start together.
	health := feedhealth.NewFeedHealth(time.Now)
	// Saves changes to the hour in progress every minute. Stop is deferred
	// after the store's Close, so it runs first and saves what is left once
	// the server below has stopped taking requests.
	healthHours := feedhealth.StartHealthHours(ctx, health, store, time.Minute)
	defer healthHours.Stop()

	handler, err := newHandler(serverStoreWithRetention{serverStore{store, failedSignIns}, retentionRegistry}, tracker, rateLimiter, loginLimiter, adminLoginLimiter, refreshLimiter, jwtSecret, ttls, startTime,
		admin.AdminUIConfig{Enabled: admin.AdminUIEnabled(), TrustProxy: httpx.TrustProxyHeaders(), StalenessThreshold: maxAge, RiderStopURL: riderStopURL, ScheduleRefresh: schedule.RefreshStatus}, feedAuthEnabled, metricsToken, riderSvc, catalog, appConfig, alerts, reports, health, board)
	if err != nil {
		slog.Error("failed to build handler", "error", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      httpx.RequestLogger(handler),
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
	}

	go func() {
		slog.Info("starting server", "port", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown error", "error", err)
	}
}

// gtfsSourceFromEnv reads GTFS_STATIC_URL, which the server cannot start
// without. A value of only whitespace counts as unset rather than being tried
// as a file path.
func gtfsSourceFromEnv() (string, error) {
	v := os.Getenv("GTFS_STATIC_URL")
	if strings.TrimSpace(v) == "" {
		return "", errors.New("GTFS_STATIC_URL must be set to a GTFS static zip, as an http(s):// URL or a local file path")
	}
	return v, nil
}
