package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// gtfsFeedCache keeps the last GTFS static zip that loaded cleanly, so the
// server can start on it while the agency's GTFS host is down.
type gtfsFeedCache interface {
	LoadGTFSFeed(ctx context.Context) (*store.CachedGTFSFeed, error)
	LoadGTFSFeedValidators(ctx context.Context, source string) (rider.FeedValidators, error)
	SaveGTFSFeed(ctx context.Context, source string, body []byte, validators rider.FeedValidators) error
}

// gtfsRuntime owns the schedule: the index loaded at startup and the
// background refresh that replaces it. It stands on its own because two
// consumers read the schedule — rider mode and the driver catalog — and
// neither should have to own it for the other. The returned runtime must be
// Stopped.
type gtfsRuntime struct {
	refresher *rider.Refresher
	status    atomic.Pointer[admin.ScheduleRefreshStatus]
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// newGTFSRuntime loads the feed at source and starts reloading it every
// `refresh`. Every feed that loads cleanly is saved to cache (which may be
// nil). When the feed cannot be loaded at startup the server starts on the
// cached copy of the same source instead, with a WARN, so an outage at the
// agency's GTFS host cannot keep the realtime feed down. With no usable cached
// copy a failure to load is fatal by policy (spec §4.1), even when only the
// driver catalog needs the schedule and rider mode is off, so a misconfigured
// feed is noticed at deploy time rather than as an empty picker. A failed
// reload keeps the previous index and logs. After a start on the cached copy
// the feed is asked for again every gtfsCachedRetry until it loads, so the
// server leaves the copy soon after the host is back rather than a whole
// `refresh` later. Every index, loaded or cached, takes scheduleLate
// (RIDER_SCHEDULE_LATE) as how late a run may be and still be the day
// before's.
func newGTFSRuntime(ctx context.Context, source string, refresh, scheduleLate time.Duration, cache gtfsFeedCache) (*gtfsRuntime, error) {
	return newGTFSRuntimeRetrying(ctx, source, refresh, gtfsCachedRetry, scheduleLate, cache)
}

// gtfsCachedRetry is how often the feed is asked for again while the server
// runs on the cached copy.
const gtfsCachedRetry = 5 * time.Minute

// newGTFSRuntimeRetrying is newGTFSRuntime with the wait between tries while
// on the cached copy given, which is never longer than `refresh`.
func newGTFSRuntimeRetrying(ctx context.Context, source string, refresh, cachedRetry, scheduleLate time.Duration, cache gtfsFeedCache) (*gtfsRuntime, error) {
	// http.DefaultClient carries no timeout of its own, which is what the
	// download wants: it applies its own, and a static feed is far too large
	// for a short one.
	client := http.DefaultClient

	var accepted *rider.Index
	var validators rider.FeedValidators
	if cache != nil {
		cachedValidators, err := cache.LoadGTFSFeedValidators(ctx, source)
		if err != nil {
			slog.Warn("gtfs: could not read cached schedule validators", "error", err)
		} else {
			validators = cachedValidators
		}
	}
	load := func(ctx context.Context) (*rider.Index, error) {
		download, err := rider.FetchFeedConditionally(ctx, source, client, validators)
		if err != nil {
			return nil, err
		}
		if download.NotModified && accepted == nil {
			cached, known, cacheErr := loadCachedGTFS(ctx, cache, source, scheduleLate)
			if cacheErr == nil && known == validators {
				accepted = cached
			} else {
				// The prior ZIP no longer matches the response, so ask for a fresh body.
				validators = rider.FeedValidators{}
				download, err = rider.FetchFeedConditionally(ctx, source, client, validators)
				if err != nil {
					return nil, err
				}
			}
		}
		if download.NotModified {
			return accepted.Revalidated(time.Now()), nil
		}
		index, err := rider.IndexFromBytes(download.Body, source, time.Now())
		if err != nil {
			return nil, err
		}
		index = index.WithLateGrace(scheduleLate)
		if cache != nil {
			// The schedule is already loaded; a cache that cannot be
			// written only costs the fallback, not this load.
			if err := cache.SaveGTFSFeed(ctx, source, download.Body, download.Validators); err != nil {
				slog.Warn("gtfs: could not cache the schedule for a later outage", "error", err)
			}
		}
		accepted, validators = index, download.Validators
		return index, nil
	}

	rt := &gtfsRuntime{}
	check := func(ctx context.Context) (*rider.Index, error) {
		index, err := load(ctx)
		previous := rt.status.Load()
		rt.status.Store(&admin.ScheduleRefreshStatus{
			CheckedAt: time.Now().UTC(),
			Failed:    err != nil,
			FromCache: err != nil && previous != nil && previous.FromCache,
		})
		return index, err
	}

	onCache := false
	index, err := check(ctx)
	if err != nil {
		cached, cachedValidators, cacheErr := loadCachedGTFS(ctx, cache, source, scheduleLate)
		if cacheErr != nil {
			return nil, fmt.Errorf("%w (and no cached copy to fall back on: %v)", err, cacheErr)
		}
		slog.Warn("gtfs: could not load the schedule, starting on the cached copy",
			"source", rider.ShownGTFSSource(source), "cached_at", cached.Stats().LoadedAt, "error", err)
		index = cached
		accepted, validators = cached, cachedValidators
		onCache = true
		status := rt.RefreshStatus()
		status.FromCache = true
		rt.status.Store(&status)
	}
	stats := index.Stats()
	slog.Info("gtfs: loaded schedule", "source", rider.ShownGTFSSource(source), "routes", stats.Routes, "trips", stats.Trips,
		"shapes", stats.Shapes, "stop_shapes", stats.StopShapes, "timezone", index.Timezone().String())

	refresher := rider.NewRefresher(index, check)

	runCtx, cancel := context.WithCancel(ctx)
	rt.refresher, rt.cancel = refresher, cancel
	rt.wg.Add(1)
	go func() {
		defer rt.wg.Done()
		if onCache && !reloadUntilLoaded(runCtx, refresher, min(cachedRetry, refresh)) {
			return
		}
		refresher.Start(runCtx, refresh)
	}()
	return rt, nil
}

// reloadUntilLoaded reloads the schedule every `every` until one reload
// succeeds, and reports whether one did before ctx was done.
func reloadUntilLoaded(ctx context.Context, refresher *rider.Refresher, every time.Duration) bool {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	loaded := false
	rider.TickUntilDone(ctx, every, func(time.Time) {
		if err := refresher.RefreshNow(ctx); err != nil {
			slog.Warn("gtfs: still could not load the schedule, staying on the cached copy", "error", err)
			return
		}
		slog.Info("gtfs: loaded the schedule, no longer on the cached copy")
		loaded = true
		stop()
	})
	return loaded
}

// loadCachedGTFS indexes the cached feed, which must be from source: a copy
// of a feed the operator has since replaced is not the schedule they asked
// for. The index's LoadedAt is when the cached copy was downloaded.
func loadCachedGTFS(ctx context.Context, cache gtfsFeedCache, source string, scheduleLate time.Duration) (*rider.Index, rider.FeedValidators, error) {
	var none rider.FeedValidators
	if cache == nil {
		return nil, none, store.ErrNoCachedGTFSFeed
	}
	feed, err := cache.LoadGTFSFeed(ctx)
	if err != nil {
		return nil, none, err
	}
	if feed.Source != source {
		cached, configured := rider.ShownGTFSSource(feed.Source), rider.ShownGTFSSource(source)
		if cached == configured {
			return nil, none, fmt.Errorf("the cached copy is of %s, but its address differs in a part that is not shown, such as a key", cached)
		}
		return nil, none, fmt.Errorf("the cached copy is of %s, not %s", cached, configured)
	}
	index, err := rider.IndexFromBytes(feed.Body, source, feed.FetchedAt)
	if err != nil {
		return nil, none, err
	}
	return index.WithLateGrace(scheduleLate), feed.Validators, nil
}

// Index returns the schedule in force right now.
func (rt *gtfsRuntime) Index() *rider.Index { return rt.refresher.Current() }

func (rt *gtfsRuntime) RefreshStatus() admin.ScheduleRefreshStatus { return *rt.status.Load() }

// Stop ends the refresh loop and waits for it. It must be called exactly once.
func (rt *gtfsRuntime) Stop() {
	rt.cancel()
	rt.wg.Wait()
}
