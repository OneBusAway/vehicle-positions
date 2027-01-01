package rider

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"google.golang.org/protobuf/proto"
)

const (
	// trustedRequestTimeout bounds a single GTFS-RT fetch.
	trustedRequestTimeout = 15 * time.Second
	// trustedMaxBodyBytes caps how much of a feed response we are willing to read.
	trustedMaxBodyBytes = 32 << 20
)

// FeedHealth reports the state of one configured trusted feed URL.
type FeedHealth struct {
	URL         string
	LastSuccess time.Time
	LastError   string
	// Entities counts the distinct vehicles the feed reported, not the
	// entities it sent: a vehicle that appears twice counts once.
	Entities int
}

// feedState is the poller's private state for a single URL.
type feedState struct {
	url          string
	etag         string
	lastModified string
	trustedSnapshot
	lastSuccess time.Time
	lastError   string
}

// TrustedFeed polls one or more GTFS-RT VehiclePositions feeds and answers
// "where does the agency think this trip is right now?".
type TrustedFeed struct {
	client *http.Client
	maxAge time.Duration

	mu    sync.RWMutex
	feeds []*feedState
}

// NewTrustedFeed builds a poller over urls. maxAge is how old a vehicle
// position may be before Lookup ignores it.
func NewTrustedFeed(urls []string, client *http.Client, maxAge time.Duration) *TrustedFeed {
	if client == nil {
		client = http.DefaultClient
	}
	f := &TrustedFeed{client: client, maxAge: maxAge}
	for _, u := range urls {
		f.feeds = append(f.feeds, &feedState{url: u})
	}
	return f
}

// Configured reports whether any feed URL was supplied.
func (f *TrustedFeed) Configured() bool { return len(f.feeds) > 0 }

// Poll fetches every configured feed once, concurrently: a slow or hanging
// feed must not delay the others, and each feed's state is written under the
// same lock, so the fetches are independent. Completion order does not matter
// — Lookup resolves a key that several feeds carry by configuration order, not
// by which answered last. It never returns an error: per-feed failures are
// recorded in Health and leave that feed's previously fetched entities in
// place.
func (f *TrustedFeed) Poll(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	var wg sync.WaitGroup
	for _, feed := range f.feeds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.pollOne(ctx, feed)
		}()
	}
	wg.Wait()
}

// Start polls immediately and then every `every` until ctx is done.
func (f *TrustedFeed) Start(ctx context.Context, every time.Duration) {
	f.Poll(ctx)
	TickUntilDone(ctx, every, func(time.Time) { f.Poll(ctx) })
}

// pollOne fetches a single feed and folds the result into its state.
func (f *TrustedFeed) pollOne(ctx context.Context, feed *feedState) {
	f.mu.RLock()
	etag, lastModified := feed.etag, feed.lastModified
	f.mu.RUnlock()

	got, err := f.fetch(ctx, feed.url, etag, lastModified)
	now := time.Now()

	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil {
		err = withoutURL(err)
		feed.lastError = err.Error()
		slog.Warn("rider: trusted feed poll failed, keeping the previous vehicles", "url", ShownFeedURL(feed.url), "error", err)
		return
	}
	feed.lastError = ""
	feed.lastSuccess = now
	if got.notModified {
		return
	}
	got.trustedSnapshot.unassignedAt = got.unassignedTimes
	feed.trustedSnapshot = got.trustedSnapshot
	feed.etag = got.etag
	feed.lastModified = got.lastModified
}

// fetchResult is one conditional GET's answer: either the feed was unchanged,
// or these are its vehicles and the validators to send next time.
type fetchResult struct {
	trustedSnapshot
	etag            string
	lastModified    string
	notModified     bool
	unassignedTimes map[string][]time.Time
}

// fetch performs one conditional GET and decodes the vehicle positions in it.
func (f *TrustedFeed) fetch(ctx context.Context, url, etag, lastModified string) (fetchResult, error) {
	ctx, cancel := context.WithTimeout(ctx, trustedRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fetchResult{}, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}

	resp, err := f.client.Do(req)
	if err != nil {
		return fetchResult{}, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNotModified:
		return fetchResult{notModified: true}, nil
	case http.StatusOK:
	default:
		return fetchResult{}, fmt.Errorf("status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, trustedMaxBodyBytes+1))
	if err != nil {
		return fetchResult{}, err
	}
	if len(body) > trustedMaxBodyBytes {
		return fetchResult{}, fmt.Errorf("feed body exceeds %d bytes", trustedMaxBodyBytes)
	}

	var msg gtfsrt.FeedMessage
	if err := proto.Unmarshal(body, &msg); err != nil {
		return fetchResult{}, fmt.Errorf("decode GTFS-RT: %w", err)
	}
	if mode := msg.GetHeader().GetIncrementality(); mode != gtfsrt.FeedHeader_FULL_DATASET {
		return fetchResult{}, fmt.Errorf("unsupported GTFS-RT incrementality %s: expected FULL_DATASET", mode)
	}
	return fetchResult{
		trustedSnapshot: newTrustedSnapshot(vehiclesByTrip(&msg)),
		etag:            resp.Header.Get("ETag"),
		lastModified:    resp.Header.Get("Last-Modified"),
		unassignedTimes: unassignedVehicleTimes(&msg),
	}, nil
}

// trustedSnapshot also indexes repeated observations of a named vehicle
// across trip assignments. Clocks are checked at lookup, so a future fix
// cannot mask the vehicle's most recent usable assignment.
type trustedSnapshot struct {
	// entities groups vehicles by the trip they reported. A headway trip can
	// have more than one vehicle reporting the same trip ID.
	entities map[TripKey][]TrustedVehicle
	repeated map[string][]time.Time
	vehicles int
	// unassignedAt records recent positions with a vehicle ID but no trip.
	unassignedAt map[string][]time.Time
}

func newTrustedSnapshot(entities map[TripKey][]TrustedVehicle) trustedSnapshot {
	s := trustedSnapshot{entities: entities, repeated: make(map[string][]time.Time)}
	first := make(map[string]time.Time)
	for _, positions := range entities {
		for _, v := range positions {
			if v.VehicleID == "" {
				s.vehicles++
				continue
			}
			at, seen := first[v.VehicleID]
			if !seen {
				first[v.VehicleID] = v.Timestamp
				continue
			}
			times := s.repeated[v.VehicleID]
			if len(times) == 0 {
				times = append(times, at)
			}
			s.repeated[v.VehicleID] = append(times, v.Timestamp)
		}
	}
	s.vehicles += len(first)
	for _, times := range s.repeated {
		slices.SortFunc(times, time.Time.Compare)
	}
	return s
}

// vehiclesByTrip indexes the usable vehicle positions in a feed by trip.
// Entities with no trip ID, position or timestamp, or with implausible
// coordinates, are dropped. A trip keeps every
// vehicle the feed has on it, and every entity the feed carries for that
// vehicle is kept here: duplicates of a vehicle id are resolved at lookup by
// eligibleVehicles, after the freshness filter. With no id to tell by, each
// entity is taken for a vehicle of its own.
func vehiclesByTrip(msg *gtfsrt.FeedMessage) map[TripKey][]TrustedVehicle {
	out := make(map[TripKey][]TrustedVehicle, len(msg.GetEntity()))
	for _, ent := range msg.GetEntity() {
		vp := ent.GetVehicle()
		if vp == nil || vp.GetPosition() == nil || vp.GetTimestamp() == 0 {
			continue
		}
		tripID := vp.GetTrip().GetTripId()
		if tripID == "" {
			continue
		}
		pos := LatLon{Lat: float64(vp.Position.GetLatitude()), Lon: float64(vp.Position.GetLongitude())}
		if !plausiblePos(pos) {
			continue
		}
		key := TripKey{TripID: tripID, StartDate: vp.GetTrip().GetStartDate()}
		v := TrustedVehicle{
			VehicleID: vp.GetVehicle().GetId(),
			Pos:       pos,
			Timestamp: time.Unix(int64(vp.GetTimestamp()), 0),
		}
		out[key] = append(out[key], v)
	}
	return out
}

// Lookup returns the freshest agency position for key: an exact {trip,
// start_date} match wins over a feed that publishes the trip without a date.
// Positions older than maxAge are ignored. When several feeds carry the same
// key, the later-configured feed wins.
//
// A rider's points are checked against this position. When a feed has two or
// more vehicles on the trip, as on a route run from frequencies.txt, it isn't
// known which one the rider is on, and the wrong one would contradict a rider
// who is right, so none is given. Covers still reports the trip.
func (f *TrustedFeed) Lookup(key TripKey, now time.Time) (TrustedVehicle, bool) {
	v, vehicles := f.resolve(key, now)
	if vehicles != 1 {
		return TrustedVehicle{}, false
	}
	return v, true
}

// resolve finds key's trip in the feeds as Lookup describes. It returns how
// many vehicles are on the trip, and the vehicle when it is the only one.
func (f *TrustedFeed) resolve(key TripKey, now time.Time) (TrustedVehicle, int) {
	f.mu.RLock()
	defer f.mu.RUnlock()

	v, vehicles := f.lookupLocked(key, now)
	if vehicles == 0 && key.StartDate != "" {
		return f.lookupLocked(TripKey{TripID: key.TripID}, now)
	}
	return v, vehicles
}

// unassignedVehicleTimes collects newer observations that have no trip
// assignment, for matching against the last trip's timestamp.
func unassignedVehicleTimes(msg *gtfsrt.FeedMessage) map[string][]time.Time {
	var byVehicle map[string][]time.Time
	for _, entity := range msg.GetEntity() {
		v := entity.GetVehicle()
		id := v.GetVehicle().GetId()
		timestamp := v.GetTimestamp()
		if id == "" || timestamp == 0 || v.GetPosition() == nil || v.GetTrip().GetTripId() != "" {
			continue
		}
		pos := LatLon{Lat: float64(v.Position.GetLatitude()), Lon: float64(v.Position.GetLongitude())}
		if !plausiblePos(pos) {
			continue
		}
		if byVehicle == nil {
			byVehicle = make(map[string][]time.Time)
		}
		byVehicle[id] = append(byVehicle[id], time.Unix(int64(timestamp), 0))
	}
	for _, times := range byVehicle {
		slices.SortFunc(times, time.Time.Compare)
	}
	return byVehicle
}

// lookupLocked counts the fresh vehicles on key in each feed. It returns the
// most any one feed has and, when that is one, the last configured feed's
// vehicle: two feeds with a vehicle each on a key are taken to report the same
// vehicle.
func (f *TrustedFeed) lookupLocked(key TripKey, now time.Time) (TrustedVehicle, int) {
	var found TrustedVehicle
	most := 0
	for _, feed := range f.feeds {
		eligible := feed.eligibleVehicles(key, now, f.maxAge)
		if len(eligible) > 0 {
			found = eligible[len(eligible)-1]
		}
		most = max(most, len(eligible))
	}
	return found, most
}

// eligibleVehicles returns the vehicles on a key that may be used right now, one
// per vehicle id. A position older than maxAge, or dated more than
// model.MaxTimestampSkew ahead of now, is not usable, and where a feed repeats
// a vehicle id the freshest usable position stands, with feed order breaking ties. Filtering before
// the duplicate is resolved is what keeps a bad copy from hiding a good one.
func (s trustedSnapshot) eligibleVehicles(key TripKey, now time.Time, maxAge time.Duration) []TrustedVehicle {
	candidates := s.entities[key]
	latest := now.Add(model.MaxTimestampSkew)
	out := make([]TrustedVehicle, 0, len(candidates))
	index := make(map[string]int, len(candidates))
	for _, v := range candidates {
		if now.Sub(v.Timestamp) > maxAge {
			continue
		}
		if v.Timestamp.After(latest) || s.unassignedSince(v.VehicleID, v.Timestamp, latest) {
			continue
		}
		if v.VehicleID == "" {
			out = append(out, v)
			continue
		}
		if times := s.repeated[v.VehicleID]; len(times) != 0 {
			after := sort.Search(len(times), func(i int) bool { return times[i].After(latest) })
			if after > 0 && v.Timestamp.Before(times[after-1]) {
				continue
			}
		}
		if at, ok := index[v.VehicleID]; ok {
			out[at] = v
			continue
		}
		index[v.VehicleID] = len(out)
		out = append(out, v)
	}
	return out
}

// unassignedSince reports whether a newer eligible observation of the same
// vehicle leaves that trip assignment behind.
func (s trustedSnapshot) unassignedSince(vehicleID string, at, latest time.Time) bool {
	times := s.unassignedAt[vehicleID]
	i := sort.Search(len(times), func(i int) bool { return times[i].After(latest) })
	return i > 0 && times[i-1].After(at)
}

// Covers reports whether the feeds have key's trip right now, however many
// vehicles run it.
func (f *TrustedFeed) Covers(key TripKey, now time.Time) bool {
	_, vehicles := f.resolve(key, now)
	return vehicles > 0
}

// Health returns one entry per configured feed, in configuration order.
func (f *TrustedFeed) Health() []FeedHealth {
	f.mu.RLock()
	defer f.mu.RUnlock()

	out := make([]FeedHealth, 0, len(f.feeds))
	for _, feed := range f.feeds {
		out = append(out, FeedHealth{
			URL:         feed.url,
			LastSuccess: feed.lastSuccess,
			LastError:   feed.lastError,
			Entities:    feed.vehicles,
		})
	}
	return out
}
