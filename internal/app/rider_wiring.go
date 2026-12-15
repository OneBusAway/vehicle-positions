package app

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/config"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

const (
	// riderReapInterval is how often expired rides are ended and filed.
	riderReapInterval = 30 * time.Second
	// riderRetentionInterval is how often ride points past the retention
	// window are deleted.
	riderRetentionInterval = time.Hour
)

// Defaults for the rider-mode settings that have one (spec §4.1). They are
// named because each is used twice: once when reading the environment, and
// once as the fallback when a configured value could not be used.
const (
	defaultGTFSRefresh    = 24 * time.Hour
	defaultTrustedPoll    = 30 * time.Second
	defaultTrustedMaxAge  = 5 * time.Minute
	defaultRiderJWTTTL    = 8760 * time.Hour
	defaultPointRetention = 168 * time.Hour
)

// riderConfig is everything rider mode reads from the environment (spec §4.1).
// The engine itself never reads the environment: the thresholds it is tuned
// with are parsed here and handed to it.
type riderConfig struct {
	Enabled        bool
	GTFSRefresh    time.Duration
	TrustedURLs    []string
	TrustedPoll    time.Duration
	TrustedMaxAge  time.Duration
	JWTTTL         time.Duration
	PointRetention time.Duration
	Thresholds     rider.Thresholds
}

// riderConfigFromEnv reads the rider-mode configuration. Every value falls
// back to its default, logging when what was supplied could not be parsed. A
// missing GTFS schedule is fatal for the whole server, so main refuses it
// before this runs (see gtfsSourceFromEnv).
func riderConfigFromEnv() riderConfig {
	defaults := rider.DefaultThresholds()
	th := defaults
	// A non-positive distance or speed is not a stricter setting, it is a
	// broken one: zero metres rejects every point as off-route, and zero m/s
	// makes every movement implausible.
	th.MaxShapeDistance = config.EnvPositiveFloatOrDefault("RIDER_MAX_SHAPE_DISTANCE", defaults.MaxShapeDistance)
	th.MaxSpeed = config.EnvPositiveFloatOrDefault("RIDER_MAX_SPEED", defaults.MaxSpeed)
	th.ScheduleEarly = config.EnvDurationOrDefault("RIDER_SCHEDULE_EARLY", defaults.ScheduleEarly)
	th.ScheduleLate = config.EnvDurationOrDefault("RIDER_SCHEDULE_LATE", defaults.ScheduleLate)
	// Freshness of zero would expire every ride the moment it reported.
	th.PointMaxAge = config.EnvPositiveDurationOrDefault("RIDER_POINT_MAX_AGE", defaults.PointMaxAge)

	// Every duration below is one nothing downstream can survive a
	// non-positive value of, so each is clamped as it is read and the config
	// that comes back is valid by construction: a ticker interval of zero
	// panics, a non-positive staleness window discards every trusted entity, a
	// non-positive token lifetime issues tokens already expired, and a
	// non-positive retention window puts the deletion cutoff in the future and
	// takes every ride point with it.
	cfg := riderConfig{
		Enabled:        config.EnvBoolOrDefault("RIDER_MODE_ENABLED", false),
		GTFSRefresh:    config.EnvPositiveDurationOrDefault("GTFS_STATIC_REFRESH", defaultGTFSRefresh),
		TrustedURLs:    splitURLs(os.Getenv("TRUSTED_GTFS_RT_URLS")),
		TrustedPoll:    config.EnvPositiveDurationOrDefault("TRUSTED_FEED_POLL", defaultTrustedPoll),
		TrustedMaxAge:  config.EnvPositiveDurationOrDefault("TRUSTED_FEED_MAX_AGE", defaultTrustedMaxAge),
		JWTTTL:         config.EnvPositiveDurationOrDefault("RIDER_JWT_TTL", defaultRiderJWTTTL),
		PointRetention: config.EnvPositiveDurationOrDefault("RIDER_POINT_RETENTION", defaultPointRetention),
		Thresholds:     th,
	}
	return cfg
}

// splitURLs parses a comma-separated URL list, dropping surrounding spaces and
// empty entries so that a trailing comma is not a feed.
func splitURLs(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if u := strings.TrimSpace(part); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// riderRuntime owns everything rider mode runs in the background: the schedule
// refresher, the trusted-feed poller, and the reap and retention tickers. It
// exists so main.go grows by one block: build it, hand its service to the
// router, and Stop it on shutdown.
type riderRuntime struct {
	cfg     riderConfig
	trusted *rider.TrustedFeed
	svc     *api.RiderService
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// newRiderRuntime brings rider mode up (spec §4.1) on a schedule the GTFS
// runtime already loaded: end every ride left active by the previous
// process, then wire the engine, the service and the background tickers.
// The returned runtime must be Stopped.
// `index` reads the schedule in force right now (gtfsRuntime.Index), which is
// all rider mode needs of the refresher behind it.
func newRiderRuntime(ctx context.Context, cfg riderConfig, index func() *rider.Index, store api.RiderStore, jwtSecret []byte, trustProxy bool, tracker *tracking.Tracker) (*riderRuntime, error) {
	// Sessions live in memory only, so no ride survives a restart. Ending them
	// here is what lets a session trust its own history (spec §4.6).
	//
	// This sweep is deployment-wide, not per-instance: rides have no column
	// naming the process that owns them. Running more than one instance —
	// which idx_rides_one_active_per_rider is there to make safe — therefore
	// means each start ends every ride in flight on its siblings. Those riders
	// get "ride ended" on their next batch and start again. Give the rides
	// table an owner column before running a second instance if that is not
	// acceptable.
	// Retained batches first, so the rides the sweep below is about to end
	// get their points before they are ended (#1108). A row left by a failed
	// recovery can still be written on a later start, to the ended ride
	// (#1125).
	recovered, recoverErr := store.RecoverPendingRideBatches(ctx)
	if recovered > 0 {
		slog.Info("rider: flushed position batches retained by the previous process", "count", recovered)
	}
	if recoverErr != nil {
		// The rows that failed stay for the next start: recovery is
		// best-effort and must not keep the server from booting.
		slog.Error("rider: some retained position batches could not be flushed", "error", recoverErr)
	}

	ended, err := store.EndAllActiveRides(ctx, "server_restart")
	if err != nil {
		return nil, err
	}
	if ended > 0 {
		slog.Info("rider: ended rides left active by the previous process", "count", ended)
	}

	// http.DefaultClient carries no timeout of its own, and that is intended:
	// the trusted-feed poller applies its own per-request timeout (see
	// internal/rider/trusted.go).
	trusted := rider.NewTrustedFeed(cfg.TrustedURLs, http.DefaultClient, cfg.TrustedMaxAge)
	agg := rider.NewAggregator(cfg.Thresholds, index().Timezone())
	svc := api.NewRiderService(store, agg, index, api.TrustedSources{Feed: trusted, Tracker: tracker}, jwtSecret, cfg.JWTTTL, trustProxy)

	runCtx, cancel := context.WithCancel(ctx)
	rt := &riderRuntime{cfg: cfg, trusted: trusted, svc: svc, cancel: cancel}

	if trusted.Configured() {
		rt.goroutine(func() { trusted.Start(runCtx, cfg.TrustedPoll) })
	}
	rt.goroutine(func() { rt.reapLoop(runCtx) })
	rt.goroutine(func() { rt.retentionLoop(runCtx, store) })
	return rt, nil
}

// goroutine runs fn in the background and records it, so Stop can wait for it.
func (rt *riderRuntime) goroutine(fn func()) {
	rt.wg.Add(1)
	go func() {
		defer rt.wg.Done()
		fn()
	}()
}

// reapLoop ends rides that have gone quiet or run too long and files what they
// amounted to, every riderReapInterval (see ReapRides).
func (rt *riderRuntime) reapLoop(ctx context.Context) {
	rider.TickUntilDone(ctx, riderReapInterval, func(now time.Time) {
		rt.svc.ReapRides(ctx, now)
	})
}

// retentionLoop enforces the ride-point retention window (spec §4.1).
func (rt *riderRuntime) retentionLoop(ctx context.Context, store store.RidePointPruner) {
	rider.TickUntilDone(ctx, riderRetentionInterval, func(now time.Time) {
		deleted, err := store.DeleteRidePointsBefore(ctx, now.Add(-rt.cfg.PointRetention))
		if err != nil {
			slog.Warn("rider: ride point retention sweep failed", "error", err)
			return
		}
		if deleted > 0 {
			slog.Info("rider: deleted expired ride points", "count", deleted)
		}
	})
}

// Stop shuts the background loops down and waits for them, then stops the
// service's rate limiters. It must be called exactly once.
func (rt *riderRuntime) Stop() {
	rt.cancel()
	rt.wg.Wait()
	rt.svc.Stop()
}

// riderOrOff is the rider service, or the null object when rider mode is off.
// It exists because passing a nil *api.RiderService straight through would
// hand a handler a non-nil interface holding a nil pointer.
func riderOrOff(svc *api.RiderService) (feeds.EstimateSource, api.RiderStatusProvider) {
	if svc == nil {
		return api.RiderOff{}, api.RiderOff{}
	}
	return svc, svc
}
