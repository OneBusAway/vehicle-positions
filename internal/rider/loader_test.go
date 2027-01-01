package rider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadStatic_FileAndHTTP(t *testing.T) {
	zipBytes := buildFixtureZip(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "gtfs.zip")
	require.NoError(t, os.WriteFile(path, zipBytes, 0o644))

	static, err := LoadStatic(context.Background(), path, http.DefaultClient)
	require.NoError(t, err)
	assert.Len(t, static.Trips, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(zipBytes) }))
	defer srv.Close()
	static, err = LoadStatic(context.Background(), srv.URL+"/gtfs.zip", srv.Client())
	require.NoError(t, err)
	assert.Len(t, static.Trips, 4)

	_, err = LoadStatic(context.Background(), filepath.Join(dir, "missing.zip"), http.DefaultClient)
	assert.Error(t, err)

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer bad.Close()
	_, err = LoadStatic(context.Background(), bad.URL, bad.Client())
	assert.Error(t, err)
}

func TestLoadIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gtfs.zip")
	require.NoError(t, os.WriteFile(path, buildFixtureZip(t), 0o644))

	ix, err := LoadIndex(context.Background(), path, http.DefaultClient, fixtureLoadedAt)
	require.NoError(t, err)
	assert.Equal(t, []string{"T1", "T2", "T3", "T4"}, ix.TripIDs())
	assert.Equal(t, path, ix.Stats().Source)

	_, err = LoadIndex(context.Background(), filepath.Join(t.TempDir(), "missing.zip"), http.DefaultClient, fixtureLoadedAt)
	assert.Error(t, err)
}

// TestLoadIndex_RejectsFeedWithNoUsableTrips keeps an empty schedule from
// reaching drivers: at startup it fails the load, and on a refresh the
// Refresher keeps the index it had.
func TestLoadIndex_RejectsFeedWithNoUsableTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gtfs.zip")
	files := fixtureFiles(fixtureTimezone, 1)
	for i := range files {
		if files[i].name == "stop_times.txt" {
			files[i].body = "trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n"
		}
	}
	require.NoError(t, os.WriteFile(path, zipFixtureFiles(t, files), 0o644))

	_, err := LoadIndex(context.Background(), path, http.DefaultClient, fixtureLoadedAt)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no usable trips")

	first := fixtureIndex(t)
	r := NewRefresher(first, func(ctx context.Context) (*Index, error) {
		return LoadIndex(ctx, path, http.DefaultClient, time.Now())
	})
	assert.Error(t, r.RefreshNow(context.Background()))
	assert.Same(t, first, r.Current(), "an empty schedule never replaces a populated one")
}

// The startup and the refresh log what LoadIndex returns, so its errors name
// the feed only as it is shown.
func TestLoadIndex_ErrorLeavesOutTheURL(t *testing.T) {
	files := fixtureFiles(fixtureTimezone, 1)
	for i := range files {
		if files[i].name == "stop_times.txt" {
			files[i].body = "trip_id,arrival_time,departure_time,stop_id,stop_sequence,shape_dist_traveled\n"
		}
	}
	noTrips := zipFixtureFiles(t, files)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/no-trips.zip" {
			_, _ = w.Write(noTrips)
			return
		}
		_, _ = w.Write([]byte("not a zip"))
	}))
	defer srv.Close()

	feeds := append(failingFeeds(t),
		failingFeed{name: "no usable trips", address: withCredentials(srv.URL + "/no-trips.zip"), shown: srv.URL + "/no-trips.zip", reason: "no usable trips"},
		failingFeed{name: "not a zip", address: withCredentials(srv.URL + "/bad.zip"), shown: srv.URL + "/bad.zip", reason: "not a valid zip file"},
		// Read as a path, being neither http:// nor https://.
		failingFeed{name: "upper case scheme", address: "HTTPS://secret:secret@feed.example/gtfs.zip?api_key=secret", shown: "https://feed.example/gtfs.zip", reason: "rider: read GTFS file"},
	)
	for _, feed := range feeds {
		t.Run(feed.name, func(t *testing.T) {
			_, err := LoadIndex(context.Background(), feed.address, http.DefaultClient, fixtureLoadedAt)
			require.Error(t, err)
			if feed.errIs != nil {
				assert.ErrorIs(t, err, feed.errIs)
			}
			if feed.name == "upper case scheme" {
				var errno syscall.Errno
				assert.ErrorAs(t, err, &errno)
			}
			assert.Contains(t, err.Error(), feed.shown)
			assert.Contains(t, err.Error(), feed.reason)
			assert.NotContains(t, err.Error(), "secret")
		})
	}
}

func TestLoadIndex_ErrorNamesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.zip")
	_, err := LoadIndex(context.Background(), path, nil, fixtureLoadedAt)
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.EqualError(t, err, fmt.Sprintf("rider: read GTFS file %q: %s", path, syscall.ENOENT.Error()))
}

func TestRefresher_SwapsOnSuccessKeepsOnFailure(t *testing.T) {
	first := fixtureIndex(t)
	var calls atomic.Int32
	loader := func(ctx context.Context) (*Index, error) {
		n := calls.Add(1)
		if n == 1 {
			return nil, errors.New("boom")
		}
		return BuildIndex(fixtureStatic(t, fixtureTimezone), "second", time.Now())
	}
	r := NewRefresher(first, loader)
	assert.Same(t, first, r.Current())
	assert.Error(t, r.RefreshNow(context.Background()))
	assert.Same(t, first, r.Current(), "failed refresh keeps the old index")
	require.NoError(t, r.RefreshNow(context.Background()))
	assert.Equal(t, "second", r.Current().Stats().Source)

	// Old TripInfo pointers stay valid for rides in progress.
	trip, ok := first.Trip("T1")
	require.True(t, ok)
	assert.Equal(t, "T1", trip.ID)
}

// TestTickUntilDone_NoCallOnceTheContextIsDone: a call that ends the context
// and outlasts the interval leaves a tick waiting, and select picks it as
// readily as the done context. After the slow reload that ended the cached
// copy's retries, the extra call failed and logged that the server was
// staying on the cached copy. Run fifty times, one extra call fails it.
func TestTickUntilDone_NoCallOnceTheContextIsDone(t *testing.T) {
	const every = time.Millisecond
	for range 50 {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		TickUntilDone(ctx, every, func(time.Time) {
			calls++
			cancel()
			time.Sleep(3 * every) // stands in for a reload slower than the interval
		})
		require.Equal(t, 1, calls, "fn ran again after the context was done")
	}
}

func TestRefresher_StartRefreshesUntilContextDone(t *testing.T) {
	first := fixtureIndex(t)
	refreshed := make(chan struct{}, 1)
	r := NewRefresher(first, func(ctx context.Context) (*Index, error) {
		select {
		case refreshed <- struct{}{}:
		default:
		}
		return BuildIndex(fixtureStatic(t, fixtureTimezone), "ticked", fixtureLoadedAt)
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Start(ctx, time.Millisecond)
	}()

	<-refreshed
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return after the context was cancelled")
	}
	assert.Equal(t, "ticked", r.Current().Stats().Source)
}
