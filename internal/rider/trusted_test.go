package rider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func feedBytes(t *testing.T, entities ...*gtfsrt.FeedEntity) []byte {
	t.Helper()
	v, inc := "2.0", gtfsrt.FeedHeader_FULL_DATASET
	b, err := proto.Marshal(&gtfsrt.FeedMessage{
		Header: &gtfsrt.FeedHeader{GtfsRealtimeVersion: &v, Incrementality: &inc, Timestamp: proto.Uint64(uint64(time.Now().Unix()))},
		Entity: entities,
	})
	require.NoError(t, err)
	return b
}

func vpEntity(id, tripID, startDate string, lat, lon float64, ts time.Time) *gtfsrt.FeedEntity {
	trip := &gtfsrt.TripDescriptor{TripId: proto.String(tripID)}
	if startDate != "" {
		trip.StartDate = proto.String(startDate)
	}
	return &gtfsrt.FeedEntity{
		Id: proto.String(id),
		Vehicle: &gtfsrt.VehiclePosition{
			Trip:      trip,
			Vehicle:   &gtfsrt.VehicleDescriptor{Id: proto.String("veh-" + id)},
			Position:  &gtfsrt.Position{Latitude: proto.Float32(float32(lat)), Longitude: proto.Float32(float32(lon))},
			Timestamp: proto.Uint64(uint64(ts.Unix())),
		},
	}
}

func TestTrustedFeed_LookupExactThenDateless(t *testing.T) {
	now := time.Now()
	body := feedBytes(t,
		vpEntity("1", "T1", "20260902", 47.60, -122.33, now),
		vpEntity("2", "T3", "", 47.61, -122.32, now),
		vpEntity("3", "T9", "20260902", 47.62, -122.31, now.Add(-10*time.Minute)), // stale
		&gtfsrt.FeedEntity{Id: proto.String("4"), Vehicle: &gtfsrt.VehiclePosition{Position: &gtfsrt.Position{Latitude: proto.Float32(1), Longitude: proto.Float32(1)}}}, // no trip
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()

	f := NewTrustedFeed([]string{srv.URL}, srv.Client(), 5*time.Minute)
	assert.True(t, f.Configured())
	f.Poll(context.Background())

	v, ok := f.Lookup(TripKey{"T1", "20260902"}, now)
	require.True(t, ok)
	assert.Equal(t, "veh-1", v.VehicleID)
	assert.InDelta(t, 47.60, v.Pos.Lat, 0.0001)

	_, ok = f.Lookup(TripKey{"T1", "20260903"}, now)
	assert.False(t, ok, "different start_date does not match a dated entity")

	v, ok = f.Lookup(TripKey{"T3", "20260902"}, now)
	require.True(t, ok, "dateless entity matches any start_date")
	assert.Equal(t, "veh-2", v.VehicleID)
	assert.True(t, f.Covers(TripKey{"T3", "20261231"}, now))

	_, ok = f.Lookup(TripKey{"T9", "20260902"}, now)
	assert.False(t, ok, "stale entity filtered")
	assert.False(t, f.Covers(TripKey{"T9", "20260902"}, now))

	h := f.Health()
	require.Len(t, h, 1)
	assert.Equal(t, 3, h[0].Entities, "entity without a trip is dropped")
	assert.Empty(t, h[0].LastError)
	assert.WithinDuration(t, now, h[0].LastSuccess, 5*time.Second)
}

func TestTrustedFeed_ETagAnd304KeepsEntities(t *testing.T) {
	now := time.Now()
	body := feedBytes(t, vpEntity("1", "T1", "20260902", 47.60, -122.33, now))
	var hits atomic.Int32
	var sawIfNoneMatch atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("If-None-Match") == `"abc"` {
			sawIfNoneMatch.Store(true)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"abc"`)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	f := NewTrustedFeed([]string{srv.URL}, srv.Client(), 5*time.Minute)
	f.Poll(context.Background())
	f.Poll(context.Background())
	assert.Equal(t, int32(2), hits.Load())
	assert.True(t, sawIfNoneMatch.Load())
	_, ok := f.Lookup(TripKey{"T1", "20260902"}, now)
	assert.True(t, ok, "304 keeps the previous entities")
	assert.Equal(t, 1, f.Health()[0].Entities)
}

func TestTrustedFeedRejects304WithoutAValidator(t *testing.T) {
	now := time.Now()
	body := feedBytes(t, vpEntity("1", "T1", "20260902", 47.60, -122.33, now))
	var replyWithFeed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("If-None-Match"))
		assert.Empty(t, r.Header.Get("If-Modified-Since"))
		if replyWithFeed.Load() {
			_, _ = w.Write(body)
			return
		}
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()

	f := NewTrustedFeed([]string{srv.URL}, srv.Client(), 5*time.Minute)
	f.Poll(t.Context())
	cold := f.Health()[0]
	assert.Contains(t, cold.LastError, "304")
	assert.True(t, cold.LastSuccess.IsZero())
	assert.Zero(t, cold.Entities)

	replyWithFeed.Store(true)
	f.Poll(t.Context())
	warm := f.Health()[0]
	require.NotZero(t, warm.LastSuccess)
	require.Empty(t, warm.LastError)

	replyWithFeed.Store(false)
	f.Poll(t.Context())
	failed := f.Health()[0]
	assert.Contains(t, failed.LastError, "304")
	assert.Equal(t, warm.LastSuccess, failed.LastSuccess)
	assert.Equal(t, 1, failed.Entities)
	assert.True(t, f.Covers(TripKey{"T1", "20260902"}, now))
}

func TestTrustedFeed_ErrorFeedDoesNotPoisonHealthyOne(t *testing.T) {
	now := time.Now()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(feedBytes(t, vpEntity("1", "T1", "20260902", 47.60, -122.33, now)))
	}))
	defer good.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer bad.Close()

	f := NewTrustedFeed([]string{bad.URL, good.URL}, http.DefaultClient, 5*time.Minute)
	f.Poll(context.Background())
	_, ok := f.Lookup(TripKey{"T1", "20260902"}, now)
	assert.True(t, ok)
	h := f.Health()
	require.Len(t, h, 2)
	assert.Contains(t, h[0].LastError, "503")
	assert.True(t, h[0].LastSuccess.IsZero())
	assert.Empty(t, h[1].LastError)

	garbage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not protobuf at all, definitely not"))
	}))
	defer garbage.Close()
	g := NewTrustedFeed([]string{garbage.URL}, http.DefaultClient, 5*time.Minute)
	g.Poll(context.Background())
	assert.NotEmpty(t, g.Health()[0].LastError)
}

// The address in the client's own errors is whole, any key in its query
// included, and Health gives the address beside the error anyway.
func TestTrustedFeed_ErrorLeavesOutTheURL(t *testing.T) {
	redirects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", r.URL.Query().Get("to"))
		w.WriteHeader(http.StatusFound)
	}))
	defer redirects.Close()
	// Bind and close after redirects is already listening so redirects cannot
	// be reassigned down's freed port.
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	redirect := func(to string) string { return redirects.URL + "/?to=" + url.QueryEscape(to) }
	f := NewTrustedFeed([]string{
		down.URL + "/feed?api_key=secret",
		"https://feed.example/%zz?api_key=secret",
		// The password's slash ends the host, so it parses as a bad port.
		"https://agency:secret/word@feed.example/feed",
		redirect("/%zz?api_key=secret"),
		redirect(down.URL + "/feed?api_key=secret"),
	}, http.DefaultClient, time.Minute)
	f.Poll(context.Background())

	h := f.Health()
	require.Len(t, h, 5)
	assert.Contains(t, h[0].LastError, "connection refused", "what went wrong is kept")
	assert.Equal(t, "not a valid URL", h[1].LastError)
	assert.Equal(t, "not a valid URL", h[2].LastError)
	assert.Equal(t, "redirected to an address that is not a valid URL", h[3].LastError)
	assert.Contains(t, h[4].LastError, "connection refused", "a redirect that parses says what went wrong there")
	for _, feed := range h {
		assert.NotContains(t, feed.LastError, "secret")
	}
}

// A poll is logged every time it fails, so an address with its key in it would
// be too. What is logged still says which feed failed and why.
func TestTrustedFeed_LogLeavesOutTheURL(t *testing.T) {
	feeds := append(failingFeeds(t),
		failingFeed{"no scheme", "secret:secret@feed.example/feed", "not a valid URL", "unsupported protocol scheme"})
	for _, feed := range feeds {
		t.Run(feed.name, func(t *testing.T) {
			logs := captureLogs(t)
			f := NewTrustedFeed([]string{feed.address}, http.DefaultClient, time.Minute)
			f.Poll(context.Background())

			assert.Contains(t, logs.String(), "trusted feed poll failed")
			assert.Contains(t, logs.String(), feed.shown)
			assert.Contains(t, logs.String(), feed.reason)
			assert.NotContains(t, logs.String(), "secret")
			assert.NotContains(t, f.Health()[0].LastError, "secret")
		})
	}
}

func TestTrustedFeed_Unconfigured(t *testing.T) {
	f := NewTrustedFeed(nil, http.DefaultClient, time.Minute)
	assert.False(t, f.Configured())
	_, ok := f.Lookup(TripKey{"T1", "x"}, time.Now())
	assert.False(t, ok)
	assert.Empty(t, f.Health())
	f.Poll(context.Background()) // must not panic
}

func TestTrustedFeed_StartPollsUntilCancelled(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(feedBytes(t))
	}))
	defer srv.Close()
	f := NewTrustedFeed([]string{srv.URL}, srv.Client(), time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.Start(ctx, 20*time.Millisecond); close(done) }()
	assert.Eventually(t, func() bool { return hits.Load() >= 3 }, 2*time.Second, 10*time.Millisecond)
	cancel()
	<-done
}

// onTrip is a feed entity for vehicle on a trip; "" is an entity that names no
// vehicle.
func onTrip(entity, vehicle, tripID, startDate string, ts time.Time) *gtfsrt.FeedEntity {
	e := vpEntity(entity, tripID, startDate, 47.60, -122.33, ts)
	e.Vehicle.Vehicle = nil
	if vehicle != "" {
		e.Vehicle.Vehicle = &gtfsrt.VehicleDescriptor{Id: proto.String(vehicle)}
	}
	return e
}

// TestTrustedFeed_SeveralVehiclesOnATrip: on a route run by headway every
// vehicle out reports the one trip id, and the feed kept only the last of them
// it decoded, so a rider aboard another was checked against the wrong vehicle.
// A trip a feed has two or more fresh vehicles on gives none to check against
// and still counts as covered.
func TestTrustedFeed_SeveralVehiclesOnATrip(t *testing.T) {
	now := time.Now()
	stale := now.Add(-10 * time.Minute)
	const day, nextDay = "20260902", "20260903"
	type feed = []*gtfsrt.FeedEntity

	tests := []struct {
		name        string
		feeds       []feed // in the order they are configured
		wantVehicle string // "" when Lookup gives none
		wantAt      time.Time
		wantCovers  bool
		wantCounted int // the vehicles Health counts, over every feed
	}{
		{
			name:       "two vehicles on the trip",
			feeds:      []feed{{onTrip("1", "a", "T1", day, now), onTrip("2", "b", "T1", day, now)}},
			wantCovers: true, wantCounted: 2,
		},
		{
			name:        "one of the two gone stale",
			feeds:       []feed{{onTrip("1", "a", "T1", day, now), onTrip("2", "b", "T1", day, stale)}},
			wantVehicle: "a", wantCovers: true, wantCounted: 2,
		},
		{
			name:        "both gone stale",
			feeds:       []feed{{onTrip("1", "a", "T1", day, stale), onTrip("2", "b", "T1", day, stale)}},
			wantCounted: 2,
		},
		{
			name:        "the same vehicle twice is one vehicle, as it is later in the feed",
			feeds:       []feed{{onTrip("1", "a", "T1", day, now.Add(-time.Minute)), onTrip("2", "a", "T1", day, now.Add(-30*time.Second))}},
			wantVehicle: "a", wantAt: now.Add(-30 * time.Second), wantCovers: true, wantCounted: 1,
		},
		{
			name:       "two entities that name no vehicle",
			feeds:      []feed{{onTrip("1", "", "T1", day, now), onTrip("2", "", "T1", day, now)}},
			wantCovers: true, wantCounted: 2,
		},
		{
			name:       "one that names its vehicle and one that does not",
			feeds:      []feed{{onTrip("1", "a", "T1", day, now), onTrip("2", "", "T1", day, now)}},
			wantCovers: true, wantCounted: 2,
		},
		{
			name:       "two on the dated trip are not passed over for one without a date",
			feeds:      []feed{{onTrip("1", "a", "T1", day, now), onTrip("2", "b", "T1", day, now), onTrip("3", "c", "T1", "", now)}},
			wantCovers: true, wantCounted: 3,
		},
		{
			name:       "two on the trip without a date",
			feeds:      []feed{{onTrip("1", "a", "T1", "", now), onTrip("2", "b", "T1", "", now)}},
			wantCovers: true, wantCounted: 2,
		},
		{
			name:        "the trip on another date and another trip are not this trip's vehicles",
			feeds:       []feed{{onTrip("1", "a", "T1", day, now), onTrip("2", "b", "T1", nextDay, now), onTrip("3", "c", "T2", day, now)}},
			wantVehicle: "a", wantCovers: true, wantCounted: 3,
		},
		{
			name:        "two feeds with a vehicle each: the later configured feed's, as before",
			feeds:       []feed{{onTrip("1", "a", "T1", day, now)}, {onTrip("1", "b", "T1", day, now)}},
			wantVehicle: "b", wantCovers: true, wantCounted: 2,
		},
		{
			name:       "an earlier feed with two and a later feed with one",
			feeds:      []feed{{onTrip("1", "a", "T1", day, now), onTrip("2", "b", "T1", day, now)}, {onTrip("1", "c", "T1", day, now)}},
			wantCovers: true, wantCounted: 3,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var urls []string
			for _, entities := range tc.feeds {
				body := feedBytes(t, entities...)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
				defer srv.Close()
				urls = append(urls, srv.URL)
			}
			f := NewTrustedFeed(urls, http.DefaultClient, 5*time.Minute)
			f.Poll(context.Background())

			key := TripKey{TripID: "T1", StartDate: day}
			v, ok := f.Lookup(key, now)
			assert.Equal(t, tc.wantVehicle != "", ok)
			assert.Equal(t, tc.wantVehicle, v.VehicleID)
			if !tc.wantAt.IsZero() {
				assert.Equal(t, tc.wantAt.Unix(), v.Timestamp.Unix())
			}
			assert.Equal(t, tc.wantCovers, f.Covers(key, now))

			counted := 0
			for _, h := range f.Health() {
				require.Empty(t, h.LastError)
				counted += h.Entities
			}
			assert.Equal(t, tc.wantCounted, counted)
		})
	}
}

func TestTrustedFeed_FutureTimestampIsNotFresh(t *testing.T) {
	now := time.Now()
	body := feedBytes(t,
		vpEntity("1", "T1", "20260902", 47.60, -122.33, now.Add(2*time.Minute)),   // inside the skew
		vpEntity("2", "T2", "20260902", 47.61, -122.32, now.Add(10*time.Minute)),  // beyond it
		vpEntity("3", "T3", "20260902", 47.62, -122.31, now.Add(-10*time.Minute)), // ordinary stale
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()

	f := NewTrustedFeed([]string{srv.URL}, srv.Client(), 5*time.Minute)
	f.Poll(context.Background())

	_, ok := f.Lookup(TripKey{"T1", "20260902"}, now)
	assert.True(t, ok, "a timestamp inside MaxTimestampSkew of now is still fresh")
	assert.True(t, f.Covers(TripKey{"T1", "20260902"}, now))

	_, ok = f.Lookup(TripKey{"T2", "20260902"}, now)
	assert.False(t, ok, "a timestamp beyond MaxTimestampSkew in the future is not fresh")
	assert.False(t, f.Covers(TripKey{"T2", "20260902"}, now))

	_, ok = f.Lookup(TripKey{"T3", "20260902"}, now)
	assert.False(t, ok, "an ordinary stale timestamp is still filtered")
}

// A duplicate of a vehicle whose later copy is dated too far ahead must not
// replace the good copy: doing so drops that vehicle from the count and leaves
// another vehicle as the only match, which would contradict a rider who is
// right. Both vehicles stay counted, so the trip is covered but ambiguous.
func TestTrustedFeed_FutureDuplicateDoesNotHideAFreshVehicle(t *testing.T) {
	now := time.Now()
	body := feedBytes(t,
		onTrip("1", "a", "T1", "20260902", now),
		onTrip("2", "b", "T1", "20260902", now),
		onTrip("3", "b", "T1", "20260902", now.Add(10*time.Minute)),
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()

	f := NewTrustedFeed([]string{srv.URL}, srv.Client(), 5*time.Minute)
	f.Poll(context.Background())

	key := TripKey{TripID: "T1", StartDate: "20260902"}
	v, ok := f.Lookup(key, now)
	assert.False(t, ok, "two fresh vehicles on the trip stay ambiguous")
	assert.Empty(t, v.VehicleID, "neither vehicle is offered as the only match")
	assert.True(t, f.Covers(key, now))
	assert.Equal(t, 2, f.Health()[0].Entities, "vehicle b counts once in Health")
}

// The ingest clock and the lookup clock are not the same one, so a duplicate
// dated between the two bounds must not cost the good copy its place: with the
// duplicate kept as a separate candidate and filtered at lookup, the vehicle it
// duplicates stays counted and the trip stays ambiguous.
func TestTrustedFeed_FutureDuplicateAcrossClocks(t *testing.T) {
	now := time.Now()
	lookupAt := now.Add(-2 * time.Minute)
	body := feedBytes(t,
		onTrip("1", "a", "T1", "20260902", now),
		onTrip("2", "b", "T1", "20260902", now),
		onTrip("3", "b", "T1", "20260902", now.Add(4*time.Minute)),
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()

	f := NewTrustedFeed([]string{srv.URL}, srv.Client(), 5*time.Minute)
	f.Poll(context.Background())

	key := TripKey{TripID: "T1", StartDate: "20260902"}
	v, ok := f.Lookup(key, lookupAt)
	assert.False(t, ok, "both vehicles stay counted, so neither is offered alone")
	assert.Empty(t, v.VehicleID)
	assert.True(t, f.Covers(key, lookupAt))
	assert.Equal(t, 2, f.Health()[0].Entities, "the duplicate does not add a vehicle")
}

func TestTrustedFeedUsesCurrentTripAssignment(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	body := feedBytes(t,
		onTrip("new", "bus", "T2", "20260902", now),
		onTrip("old", "bus", "T1", "20260902", now.Add(-time.Minute)),
		onTrip("future", "bus", "T3", "20260902", now.Add(10*time.Minute)),
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()
	f := NewTrustedFeed([]string{srv.URL}, srv.Client(), 5*time.Minute)
	f.Poll(context.Background())

	assert.False(t, f.Covers(TripKey{"T1", "20260902"}, now))
	vehicle, ok := f.Lookup(TripKey{"T2", "20260902"}, now)
	require.True(t, ok)
	assert.Equal(t, "bus", vehicle.VehicleID)
	assert.False(t, f.Covers(TripKey{"T3", "20260902"}, now))
	assert.Equal(t, 1, f.Health()[0].Entities)
}

func TestTrustedFeedKeepsSnapshotAfterDifferentialUpdate(t *testing.T) {
	now := time.Now()
	full := feedBytes(t, onTrip("1", "bus-1", "T1", "20260902", now))
	partial, err := proto.Marshal(&gtfsrt.FeedMessage{Header: &gtfsrt.FeedHeader{
		GtfsRealtimeVersion: proto.String("2.0"), Incrementality: gtfsrt.FeedHeader_DIFFERENTIAL.Enum(),
	}})
	require.NoError(t, err)
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch polls.Add(1) {
		case 1:
			w.Header().Set("ETag", `"full"`)
			_, _ = w.Write(full)
		case 2:
			w.Header().Set("ETag", `"diff"`)
			_, _ = w.Write(partial)
		default:
			assert.Equal(t, `"full"`, r.Header.Get("If-None-Match"))
			_, _ = w.Write(full)
		}
	}))
	defer srv.Close()
	f := NewTrustedFeed([]string{srv.URL}, srv.Client(), 5*time.Minute)
	f.Poll(context.Background())
	f.Poll(context.Background())
	assert.True(t, f.Covers(TripKey{"T1", "20260902"}, now))
	assert.Contains(t, f.Health()[0].LastError, "DIFFERENTIAL")
	f.Poll(context.Background())
	assert.Empty(t, f.Health()[0].LastError)
}
