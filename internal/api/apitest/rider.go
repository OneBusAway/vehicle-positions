package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// FakeRiderStore is an in-memory api.RiderStore for handler tests.
type FakeRiderStore struct {
	mu              sync.Mutex
	Riders          map[string]*store.Rider // by id
	byInst          map[string]string       // installation → id
	Rides           map[string]*store.Ride
	Points          map[string][]store.RidePointRecord
	Pending         map[string]store.PendingRideBatch // retained batches, by ride id
	FailNext        error                             // returned once by the next mutating call
	ClearPendingErr error                             // returned by every pending-row delete until cleared

	RecordRidePointsErr      error
	RecordRidePointsErrCount int
	FinishRideErr            error
}

// NewFakeRiderStore is an empty FakeRiderStore.
func NewFakeRiderStore() *FakeRiderStore {
	return &FakeRiderStore{Riders: map[string]*store.Rider{}, byInst: map[string]string{}, Rides: map[string]*store.Ride{}, Points: map[string][]store.RidePointRecord{}, Pending: map[string]store.PendingRideBatch{}}
}

func (f *FakeRiderStore) takeErr() error { e := f.FailNext; f.FailNext = nil; return e }

func (f *FakeRiderStore) RegisterRider(_ context.Context, inst, platform, appID, appVersion string) (*store.Rider, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.takeErr(); err != nil {
		return nil, false, err
	}
	if id, ok := f.byInst[inst]; ok {
		r := f.Riders[id]
		r.AppVersion = appVersion
		r.LastSeenAt = time.Now()
		return r, false, nil
	}
	r := &store.Rider{ID: uuid.NewString(), InstallationID: inst, Platform: platform, AppID: appID, AppVersion: appVersion, Tier: "new", CreatedAt: time.Now(), LastSeenAt: time.Now()}
	f.Riders[r.ID] = r
	f.byInst[inst] = r.ID
	return r, true, nil
}

func (f *FakeRiderStore) GetRider(_ context.Context, id string) (*store.Rider, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.Riders[id]; ok {
		return r, nil
	}
	return nil, store.ErrRiderNotFound
}

func (f *FakeRiderStore) StartRide(_ context.Context, ride *store.Ride) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.takeErr(); err != nil {
		return err
	}
	ride.Status, ride.State, ride.StartedAt = "active", "pending", time.Now()
	cp := *ride
	f.Rides[ride.ID] = &cp
	return nil
}

func (f *FakeRiderStore) RecordRidePoints(_ context.Context, rideID, riderID string, pts []store.RidePointRecord, p store.RideProgress) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.RecordRidePointsErrCount > 0 {
		f.RecordRidePointsErrCount--
		return f.RecordRidePointsErr
	}
	if err := f.takeErr(); err != nil {
		return err
	}
	r, ok := f.Rides[rideID]
	if !ok {
		return store.ErrRideNotFound
	}
	// The real store inserts ride points ON CONFLICT (ride_id, timestamp)
	// DO NOTHING (migration 000038), so re-flushing an already-stored
	// pending batch stores nothing new. Mirror that here.
	seen := make(map[int64]bool, len(f.Points[rideID]))
	for _, p := range f.Points[rideID] {
		seen[p.Timestamp] = true
	}
	for _, p := range pts {
		if seen[p.Timestamp] {
			continue
		}
		seen[p.Timestamp] = true
		f.Points[rideID] = append(f.Points[rideID], p)
	}
	r.State, r.Corroborated, r.PointsTotal, r.PointsMatched, r.PointsCorroborated, r.PointsContradicted = p.State, p.Corroborated, p.PointsTotal, p.PointsMatched, p.PointsCorroborated, p.PointsContradicted
	return nil
}

func (f *FakeRiderStore) FinishRide(_ context.Context, rideID string, o store.RideOutcome) (*store.Rider, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.FinishRideErr != nil {
		err := f.FinishRideErr
		f.FinishRideErr = nil
		return nil, err
	}
	if err := f.takeErr(); err != nil {
		return nil, err
	}
	r, ok := f.Rides[rideID]
	if !ok || r.Status != "active" {
		return nil, store.ErrRideNotFound
	}
	now := time.Now()
	r.Status, r.EndedAt, r.EndReason = "ended", &now, o.EndReason
	r.State, r.Corroborated = o.Progress.State, o.Progress.Corroborated
	r.PointsTotal, r.PointsMatched, r.PointsCorroborated, r.PointsContradicted = o.Progress.PointsTotal, o.Progress.PointsMatched, o.Progress.PointsCorroborated, o.Progress.PointsContradicted
	rd := f.Riders[r.RiderID]
	rd.Score = rider.Clamp(rd.Score + o.ScoreDelta)
	rd.Tier = string(rider.TierFor(rd.Score))
	rd.RidesTotal++
	if o.Rejected {
		rd.RidesRejected++
	}
	if o.Corroborated {
		rd.RidesCorroborated++
	}
	return rd, nil
}

func (f *FakeRiderStore) EndAllActiveRides(_ context.Context, reason string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, r := range f.Rides {
		if r.Status == "active" {
			if _, held := f.Pending[r.ID]; held {
				// Matches EndAllActiveRides: a ride with an unflushed
				// retained batch stays open, or its points are lost (#1125).
				continue
			}
			r.Status, r.EndReason = "ended", reason
			n++
		}
	}
	return n, nil
}

func (f *FakeRiderStore) ListRides(_ context.Context, status string, limit, offset int) ([]store.Ride, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.Ride
	for _, r := range f.Rides {
		if status == "" || r.Status == status {
			out = append(out, *r)
		}
	}
	if offset > len(out) {
		return nil, nil
	}
	out = out[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *FakeRiderStore) CountRidersByTier(_ context.Context) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := map[string]int{}
	for _, r := range f.Riders {
		m[r.Tier]++
	}
	return m, nil
}

func (f *FakeRiderStore) DeleteRidePointsBefore(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func (f *FakeRiderStore) SavePendingRideBatch(_ context.Context, batch store.PendingRideBatch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Pending[batch.RideID] = batch
	return nil
}

func (f *FakeRiderStore) ClearPendingRideBatch(_ context.Context, rideID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ClearPendingErr != nil {
		return f.ClearPendingErr
	}
	delete(f.Pending, rideID)
	return nil
}

// RecoverPendingRideBatches has nothing to recover: the fake's batches never
// outlive the process that made them.
func (f *FakeRiderStore) RecoverPendingRideBatches(_ context.Context) (int, error) {
	return 0, nil
}

// FakeTrusted is a scriptable api.TrustedLookup.
type FakeTrusted struct {
	mu         sync.Mutex
	vehicles   map[rider.TripKey]rider.TrustedVehicle
	FeedHealth []rider.FeedHealth
}

func newFakeTrusted() *FakeTrusted {
	return &FakeTrusted{vehicles: map[rider.TripKey]rider.TrustedVehicle{}}
}

func (f *FakeTrusted) Configured() bool { return true }

func (f *FakeTrusted) Lookup(k rider.TripKey, _ time.Time) (rider.TrustedVehicle, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.vehicles[k]
	return v, ok
}

func (f *FakeTrusted) Covers(k rider.TripKey, now time.Time) bool {
	_, ok := f.Lookup(k, now)
	return ok
}

func (f *FakeTrusted) Health() []rider.FeedHealth { return f.FeedHealth }

// Set makes the trusted feed report v on k's trip.
func (f *FakeTrusted) Set(k rider.TripKey, v rider.TrustedVehicle) {
	f.mu.Lock()
	f.vehicles[k] = v
	f.mu.Unlock()
}

// Clear makes the trusted feed report nothing on k's trip.
func (f *FakeTrusted) Clear(k rider.TripKey) {
	f.mu.Lock()
	delete(f.vehicles, k)
	f.mu.Unlock()
}

// RiderEnv is what a rider service under test runs against: a schedule, a
// fake store, a fake trusted feed, the clock the service reads, and the mux
// the rider routes are on. The rider API's tests and the server's tests that
// drive a rider service share it.
type RiderEnv struct {
	Store   *FakeRiderStore
	Trusted *FakeTrusted
	Index   *rider.Index
	Mux     *http.ServeMux
	Now     time.Time
}

// NewRiderEnv is a RiderEnv on ix at 08:00 on its service day 2 September,
// with nothing on its mux yet.
func NewRiderEnv(ix *rider.Index) *RiderEnv {
	env := &RiderEnv{Store: NewFakeRiderStore(), Trusted: newFakeTrusted(), Index: ix, Mux: http.NewServeMux()}
	env.Now = time.Date(2026, 9, 2, 8, 0, 0, 0, ix.Timezone())
	return env
}

// Do sends a request to the env's mux, with body as JSON when it is not nil
// and token as the bearer token when it is not empty.
func (e *RiderEnv) Do(t *testing.T, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	e.Mux.ServeHTTP(w, req)
	return w
}

// Register registers a new rider and returns its id and token.
func (e *RiderEnv) Register(t *testing.T) (riderID, token string) {
	t.Helper()
	w := e.Do(t, "POST", "/api/v1/rider/register", "", map[string]any{"installation_id": uuid.NewString(), "platform": "ios", "app_id": "org.test", "app_version": "1"})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var resp struct {
		RiderID string `json:"rider_id"`
		Token   string `json:"token"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	return resp.RiderID, resp.Token
}

// WalkPoints returns n on-schedule T1 uploads starting `along` metres in,
// 10 m and 6 s apart, in wire form. It advances env.now past the last point.
func (e *RiderEnv) WalkPoints(along float64, n int) []map[string]any {
	trip, _ := e.Index.Trip("T1")
	base := time.Date(2026, 9, 2, 8, 0, 0, 0, e.Index.Timezone())
	var out []map[string]any
	var last time.Time
	for i := 0; i < n; i++ {
		a := along + float64(i*10)
		ts := base.Add(time.Duration(a/1001*600) * time.Second)
		p := trip.Shape.PointAt(a)
		out = append(out, map[string]any{"latitude": p.Lat, "longitude": p.Lon, "accuracy": 5, "speed": 1.7, "bearing": 0, "timestamp": ts.Unix()})
		last = ts
	}
	e.Now = last.Add(2 * time.Second)
	return out
}
