package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// defaultScheduleLate is RIDER_SCHEDULE_LATE left unset, for the tests that
// are not about it.
var defaultScheduleLate = rider.DefaultThresholds().ScheduleLate

func TestNewGTFSRuntime_LoadsIndex(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt, err := newGTFSRuntime(ctx, "../rider/testdata/fixture.zip", time.Hour, defaultScheduleLate, nil)
	require.NoError(t, err)
	defer rt.Stop()
	assert.Equal(t, 4, rt.Index().Stats().Trips, "the shapeless T4 is indexed too")
	assert.Equal(t, 2, rt.Index().Stats().Routes)
	assert.Same(t, rt.refresher.Current(), rt.Index())
}

func TestNewGTFSRuntime_FailsWhenTheFeedIsMissing(t *testing.T) {
	_, err := newGTFSRuntime(context.Background(), "does/not/exist.zip", time.Hour, defaultScheduleLate, nil)
	assert.Error(t, err)
}

func TestNewGTFSRuntime_StopReturns(t *testing.T) {
	rt, err := newGTFSRuntime(context.Background(), "../rider/testdata/fixture.zip", time.Hour, defaultScheduleLate, nil)
	require.NoError(t, err)
	done := make(chan struct{})
	go func() { rt.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return")
	}
}

// fakeGTFSCache is an in-memory gtfsFeedCache.
type fakeGTFSCache struct {
	feed  *store.CachedGTFSFeed
	saves int
}

func (c *fakeGTFSCache) LoadGTFSFeed(context.Context) (*store.CachedGTFSFeed, error) {
	if c.feed == nil {
		return nil, store.ErrNoCachedGTFSFeed
	}
	return c.feed, nil
}

func (c *fakeGTFSCache) LoadGTFSFeedValidators(_ context.Context, source string) (rider.FeedValidators, error) {
	if c.feed != nil && c.feed.Source == source {
		return c.feed.Validators, nil
	}
	return rider.FeedValidators{}, nil
}

func (c *fakeGTFSCache) SaveGTFSFeed(_ context.Context, source string, body []byte, validators rider.FeedValidators) error {
	c.saves++
	c.feed = &store.CachedGTFSFeed{Source: source, Body: body, FetchedAt: time.Now(), Validators: validators}
	return nil
}

func TestNewGTFSRuntime_CachesTheFeedItLoads(t *testing.T) {
	cache := &fakeGTFSCache{}
	rt, err := newGTFSRuntime(context.Background(), "../rider/testdata/fixture.zip", time.Hour, defaultScheduleLate, cache)
	require.NoError(t, err)
	defer rt.Stop()

	want, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	require.NotNil(t, cache.feed)
	assert.Equal(t, "../rider/testdata/fixture.zip", cache.feed.Source)
	assert.Equal(t, want, cache.feed.Body)
}

func TestGTFSRuntime_RevalidatesUnchangedRemoteFeeds(t *testing.T) {
	original, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	updated := ridertest.FixtureZipEdited(t, func(name string, body []byte) []byte {
		if name == "routes.txt" {
			return []byte(strings.Replace(string(body), "Straight", "Updated Straight", 1))
		}
		return body
	})
	oldETag, newETag := `"feed-1"`, `"feed-2"`
	oldModified := "Fri, 25 Dec 2026 12:00:00 GMT"
	newModified := "Sat, 26 Dec 2026 12:00:00 GMT"
	var requests atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			w.Header().Set("ETag", oldETag)
			w.Header().Set("Last-Modified", oldModified)
			_, _ = w.Write(original)
		case 2:
			assert.Equal(t, oldETag, r.Header.Get("If-None-Match"))
			assert.Equal(t, oldModified, r.Header.Get("If-Modified-Since"))
			if r.Header.Get("If-None-Match") == oldETag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = w.Write(original)
		case 3:
			w.Header().Set("ETag", `"broken"`)
			_, _ = w.Write([]byte("an invalid schedule"))
		case 4:
			assert.Equal(t, oldETag, r.Header.Get("If-None-Match"), "failed import leaves the accepted feed's validator")
			assert.Equal(t, oldModified, r.Header.Get("If-Modified-Since"))
			w.Header().Set("ETag", newETag)
			w.Header().Set("Last-Modified", newModified)
			_, _ = w.Write(updated)
		case 5:
			assert.Equal(t, newETag, r.Header.Get("If-None-Match"))
			assert.Equal(t, newModified, r.Header.Get("If-Modified-Since"))
			w.WriteHeader(http.StatusNotModified)
		}
	}))
	defer host.Close()

	cache := &fakeGTFSCache{}
	runtime, err := newGTFSRuntime(t.Context(), host.URL, time.Hour, defaultScheduleLate, cache)
	require.NoError(t, err)
	defer runtime.Stop()
	initial := runtime.Index()
	require.Equal(t, 1, cache.saves)

	require.NoError(t, runtime.refresher.RefreshNow(t.Context()))
	confirmed := runtime.Index()
	assert.Same(t, ridertest.MustTrip(t, initial, "T1"), ridertest.MustTrip(t, confirmed, "T1"), "a 304 reuses the parsed timetable")
	assert.Equal(t, 1, cache.saves, "the archive cache is untouched on 304")
	assert.Equal(t, initial.Stats().LoadedAt, confirmed.Stats().LoadedAt)
	assert.True(t, confirmed.Stats().CheckedAt.After(initial.Stats().CheckedAt), "a 304 advances the successful check timestamp")
	assert.False(t, reporting.LoadOf(initial).Same(reporting.LoadOf(confirmed)), "the next report can pick up late location reports after a 304")

	require.Error(t, runtime.refresher.RefreshNow(t.Context()))
	assert.Same(t, confirmed, runtime.Index(), "a bad archive keeps the same index and check time")
	assert.Equal(t, 1, cache.saves)

	require.NoError(t, runtime.refresher.RefreshNow(t.Context()))
	latest := runtime.Index()
	require.NotSame(t, ridertest.MustTrip(t, initial, "T1"), ridertest.MustTrip(t, latest, "T1"), "new contents replace the schedule")
	route, found := latest.Route("R1")
	require.True(t, found)
	assert.Equal(t, "Updated Straight", route.LongName)
	assert.Equal(t, updated, cache.feed.Body)
	assert.Equal(t, 2, cache.saves)

	require.NoError(t, runtime.refresher.RefreshNow(t.Context()))
	assert.Same(t, ridertest.MustTrip(t, latest, "T1"), ridertest.MustTrip(t, runtime.Index(), "T1"))
	assert.Equal(t, 2, cache.saves)
}

func TestGTFSRuntime_RevalidatesCachedFeedOnRestart(t *testing.T) {
	body, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	const etag = `"schedule-1"`
	const modified = "Fri, 25 Dec 2026 12:00:00 GMT"
	var downloads, checks atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == etag {
			assert.Equal(t, modified, r.Header.Get("If-Modified-Since"))
			checks.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		downloads.Add(1)
		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", modified)
		_, _ = w.Write(body)
	}))
	defer host.Close()

	cache := &fakeGTFSCache{}
	first, err := newGTFSRuntime(t.Context(), host.URL, time.Hour, defaultScheduleLate, cache)
	require.NoError(t, err)
	first.Stop()
	cachedAt := cache.feed.FetchedAt

	restarted, err := newGTFSRuntime(t.Context(), host.URL, time.Hour, defaultScheduleLate, cache)
	require.NoError(t, err)
	t.Cleanup(restarted.Stop)
	assert.Equal(t, int32(1), downloads.Load())
	assert.Equal(t, int32(1), checks.Load())
	assert.Equal(t, 1, cache.saves)
	assert.Equal(t, cachedAt, restarted.Index().Stats().LoadedAt)
	assert.True(t, restarted.Index().Stats().CheckedAt.After(cachedAt))
	assert.False(t, restarted.RefreshStatus().Failed)
	assert.False(t, restarted.RefreshStatus().FromCache, "the live publisher confirmed the cached ZIP")
}

func TestGTFSRuntime_InvalidCachedFeedRestartsWithFullDownload(t *testing.T) {
	body, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	const etag = `"schedule-1"`
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			assert.Equal(t, etag, r.Header.Get("If-None-Match"))
			w.WriteHeader(http.StatusNotModified)
			return
		}
		assert.Empty(t, r.Header.Get("If-None-Match"))
		w.Header().Set("ETag", etag)
		_, _ = w.Write(body)
	}))
	t.Cleanup(host.Close)
	cache := &fakeGTFSCache{feed: &store.CachedGTFSFeed{
		Source: host.URL, Body: []byte("corrupt cached ZIP"), Validators: rider.FeedValidators{ETag: etag},
	}}
	restarted, err := newGTFSRuntime(t.Context(), host.URL, time.Hour, defaultScheduleLate, cache)
	require.NoError(t, err)
	t.Cleanup(restarted.Stop)
	assert.Equal(t, int32(2), calls.Load())
	assert.Equal(t, 1, cache.saves)
	assert.Equal(t, body, cache.feed.Body)
	assert.Equal(t, 4, restarted.Index().Stats().Trips)
}

// TestNewGTFSRuntime_StartsOnCacheWhenTheFeedIsDown is the outage the cache
// exists for: the GTFS host fails at startup, and the server starts on the
// last copy it loaded rather than exiting.
func TestNewGTFSRuntime_StartsOnCacheWhenTheFeedIsDown(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer down.Close()
	source := down.URL + "/gtfs.zip"
	body, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	cachedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	cache := &fakeGTFSCache{feed: &store.CachedGTFSFeed{Source: source, Body: body, FetchedAt: cachedAt}}

	rt, err := newGTFSRuntime(context.Background(), source, time.Hour, defaultScheduleLate, cache)
	require.NoError(t, err)
	defer rt.Stop()
	assert.Equal(t, 4, rt.Index().Stats().Trips)
	assert.Equal(t, cachedAt, rt.Index().Stats().LoadedAt, "the index says how old the schedule is")
	assert.Zero(t, cache.saves, "a failed download must not overwrite the cache")
	status := rt.RefreshStatus()
	assert.True(t, status.Failed)
	assert.True(t, status.FromCache)
	assert.True(t, status.CheckedAt.After(cachedAt))
}

// TestNewGTFSRuntime_LeavesTheCacheSoonAfterTheFeedIsBack: a server that
// started on the cached copy asks for the feed again at the short wait, not a
// whole refresh interval later, and goes back to the long one once it loads.
func TestNewGTFSRuntime_LeavesTheCacheSoonAfterTheFeedIsBack(t *testing.T) {
	body, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	var up atomic.Bool
	var asked atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(body)
	}))
	defer host.Close()
	source := host.URL + "/gtfs.zip"
	cachedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	cache := &fakeGTFSCache{feed: &store.CachedGTFSFeed{Source: source, Body: body, FetchedAt: cachedAt}}

	rt, err := newGTFSRuntimeRetrying(context.Background(), source, time.Hour, 5*time.Millisecond, defaultScheduleLate, cache)
	require.NoError(t, err)
	defer rt.Stop()
	require.Equal(t, cachedAt, rt.Index().Stats().LoadedAt, "started on the cached copy")

	// Still down: it keeps asking, and stays on the copy.
	assert.Eventually(t, func() bool { return asked.Load() >= 3 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, cachedAt, rt.Index().Stats().LoadedAt)

	up.Store(true)
	assert.Eventually(t, func() bool { return rt.Index().Stats().LoadedAt.After(cachedAt) },
		time.Second, 5*time.Millisecond, "the live feed replaces the copy at the next try")

	status := rt.RefreshStatus()
	assert.False(t, status.Failed)
	assert.False(t, status.FromCache)

	// Loaded: the next try is an hour away, so the host is asked no more.
	after := asked.Load()
	assert.Never(t, func() bool { return asked.Load() > after }, 50*time.Millisecond, 10*time.Millisecond)
}

func TestNewGTFSRuntime_IgnoresCacheOfAnotherSource(t *testing.T) {
	body, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	cache := &fakeGTFSCache{feed: &store.CachedGTFSFeed{Source: "https://old.example/gtfs.zip", Body: body}}

	_, err = newGTFSRuntime(context.Background(), "does/not/exist.zip", time.Hour, defaultScheduleLate, cache)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the cached copy is of https://old.example/gtfs.zip")
}

// An agency that has just been given a new key has a cached copy of the same
// feed under its old one, and neither key belongs in the startup log.
func TestNewGTFSRuntime_IgnoresCacheOfAnotherKey(t *testing.T) {
	body, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	down := httptest.NewServer(http.NotFoundHandler())
	defer down.Close()
	source := down.URL + "/gtfs.zip?api_key="
	cache := &fakeGTFSCache{feed: &store.CachedGTFSFeed{Source: source + "old-secret", Body: body}}

	_, err = newGTFSRuntime(context.Background(), source+"new-secret", time.Hour, defaultScheduleLate, cache)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the cached copy is of "+down.URL+"/gtfs.zip, but its address differs in a part that is not shown")
	assert.NotContains(t, err.Error(), "secret")

	cache.feed.Source = "https://agency:old-secret@old.example/gtfs.zip?api_key=old-secret"
	_, err = newGTFSRuntime(context.Background(), source+"new-secret", time.Hour, defaultScheduleLate, cache)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the cached copy is of https://old.example/gtfs.zip, not "+down.URL+"/gtfs.zip")
	assert.NotContains(t, err.Error(), "secret")
}

// The schedule is logged by the address it is shown by, whether it loads or
// the server starts on the cached copy.
func TestNewGTFSRuntime_LogLeavesOutCredentials(t *testing.T) {
	body, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	var down atomic.Bool
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(body)
	}))
	defer feed.Close()
	source := strings.Replace(feed.URL, "://", "://secret:secret@", 1) + "/gtfs.zip?api_key=secret#secret"
	cache := &fakeGTFSCache{}
	logs := captureLogs(t)

	rt, err := newGTFSRuntime(context.Background(), source, time.Hour, defaultScheduleLate, cache)
	require.NoError(t, err)
	rt.Stop()
	assert.Contains(t, logs.String(), `msg="gtfs: loaded schedule" source=`+feed.URL+"/gtfs.zip ")

	down.Store(true)
	rt, err = newGTFSRuntime(context.Background(), source, time.Hour, defaultScheduleLate, cache)
	require.NoError(t, err)
	rt.Stop()
	assert.Contains(t, logs.String(), `starting on the cached copy" source=`+feed.URL+"/gtfs.zip ")
	assert.Contains(t, logs.String(), "status 404")
	assert.NotContains(t, logs.String(), "secret")
}

func TestNewGTFSRuntime_FailsWithNoCachedCopy(t *testing.T) {
	_, err := newGTFSRuntime(context.Background(), "does/not/exist.zip", time.Hour, defaultScheduleLate, &fakeGTFSCache{})
	require.Error(t, err)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// TestNewGTFSRuntime_IndexFollowsScheduleLate: how late a run may be and still
// be the day before's is RIDER_SCHEDULE_LATE, on the schedule loaded at startup
// and on the cached copy alike. The fixture's T3 runs on weekdays from 25:00
// to 25:20, so at 04:00 on a Saturday Friday's run is 2 h 40 min past its last
// stop: too late for the default 90 minutes, and Friday's still with 3 hours.
func TestNewGTFSRuntime_IndexFollowsScheduleLate(t *testing.T) {
	body, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer down.Close()

	for _, from := range []string{"loaded", "cached"} {
		for _, tc := range []struct {
			late time.Duration
			want string
		}{
			{defaultScheduleLate, "20260912"},
			{3 * time.Hour, "20260911"},
		} {
			t.Run(from+" with "+tc.late.String(), func(t *testing.T) {
				source, cache := "../rider/testdata/fixture.zip", gtfsFeedCache(nil)
				if from == "cached" {
					source = down.URL + "/gtfs.zip"
					cache = &fakeGTFSCache{feed: &store.CachedGTFSFeed{Source: source, Body: body, FetchedAt: time.Now()}}
				}
				rt, err := newGTFSRuntime(context.Background(), source, time.Hour, tc.late, cache)
				require.NoError(t, err)
				defer rt.Stop()

				ix := rt.Index()
				t3, ok := ix.Trip("T3")
				require.True(t, ok)
				saturday := time.Date(2026, 9, 12, 4, 0, 0, 0, ix.Timezone())
				assert.Equal(t, tc.want, ix.ServiceDateFor(t3, saturday))
			})
		}
	}
}

// zipWithoutStopTimes returns the fixture feed with every stop time removed,
// so it parses but has no trip a driver could pick.
func zipWithoutStopTimes(t *testing.T) []byte {
	t.Helper()
	return ridertest.FixtureZipEdited(t, func(name string, body []byte) []byte {
		if name == "stop_times.txt" {
			return []byte("trip_id,arrival_time,departure_time,stop_id,stop_sequence\n")
		}
		return body
	})
}

// TestNewGTFSRuntime_RefusesFeedWithNoUsableTrips: a refresh that downloads a
// feed with no usable trip keeps the schedule in force and leaves the cached
// copy alone, so a later outage still falls back on a good one.
func TestNewGTFSRuntime_RefusesFeedWithNoUsableTrips(t *testing.T) {
	good, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	var empty atomic.Bool
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if empty.Load() {
			_, _ = w.Write(zipWithoutStopTimes(t))
			return
		}
		_, _ = w.Write(good)
	}))
	defer feed.Close()
	cache := &fakeGTFSCache{}

	rt, err := newGTFSRuntime(context.Background(), feed.URL+"/gtfs.zip", time.Hour, defaultScheduleLate, cache)
	require.NoError(t, err)
	defer rt.Stop()
	first := rt.Index()
	require.Equal(t, 1, cache.saves)

	empty.Store(true)
	err = rt.refresher.RefreshNow(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no usable trips")
	assert.Same(t, first, rt.Index(), "the schedule in force stays")
	assert.Equal(t, 1, cache.saves, "the good cached copy is not overwritten")
	assert.Equal(t, good, cache.feed.Body)
}
