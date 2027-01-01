package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"log/slog"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/google/uuid"
)

const (
	// riderReportIntervalSeconds is how often the app is told to report.
	riderReportIntervalSeconds = 5
	// riderMaxBatchSize is the most positions one report may carry.
	riderMaxBatchSize = 12
	// riderMaxBodyBytes caps a rider request body. The largest of them is a
	// batch of riderMaxBatchSize positions, which is comfortably under this.
	riderMaxBodyBytes = 1 << 16
	// riderMaxFieldLen bounds the free-text identifiers a client may send, in
	// characters, so nothing absurd reaches the database.
	riderMaxFieldLen = 100
	// riderBatchInterval and riderBatchBurst rate-limit position reports per
	// rider: one report every riderReportIntervalSeconds, with enough slack for
	// a retry.
	riderBatchInterval = 2 * time.Second
	riderBatchBurst    = 2
	// riderRideInterval and riderRideBurst rate-limit ride starts and ends per
	// rider. Each one is a store write and a supersede transaction, and a
	// token lasts a year: a rider changing their mind a few times in quick
	// succession fits; a client looping on POST /rides does not.
	riderRideInterval = 10 * time.Second
	riderRideBurst    = 3
	// riderLockStripes is how many mutexes ride starts are spread across by
	// rider id. One start per rider at a time is what matters; the count only
	// bounds how often two riders share one.
	riderLockStripes = 64
	// pendingBatchPersistTimeout bounds the detached durable write of a
	// retained position batch: it runs while holding the ride's position
	// lock, so it must not hang forever.
	pendingBatchPersistTimeout = 5 * time.Second
)

// errRideNotActive is returned by finishRide when the ride is no longer one
// the server can end: the aggregator has let go of it, or the database says it
// already ended. Either way the client must start a new ride.
var errRideNotActive = errors.New("ride is not active")

// riderPlatforms are the platform values a registration may claim.
var riderPlatforms = map[string]bool{"ios": true, "android": true, "other": true}

// RiderStore is everything the rider API needs from persistence.
type RiderStore interface {
	store.RiderRegistrar
	store.RiderReader
	store.RideStarter
	store.RidePointRecorder
	store.RideFinisher
	store.RideLister
	store.RiderStatsReader
	store.RidePointPruner
	store.PendingRideBatcher
}

// TrustedLookup is the agency's own view of where a trip is, as far as the
// rider API is concerned: TrustedSources in production, which answers from the
// configured feeds and this server's own driver Tracker. Configured reports
// only whether remote feeds exist, for the status page; Lookup and Covers are
// always worth asking.
type TrustedLookup interface {
	Configured() bool
	Lookup(key rider.TripKey, now time.Time) (rider.TrustedVehicle, bool)
	Covers(key rider.TripKey, now time.Time) bool
	Health() []rider.FeedHealth
}

// TrustedSources is the agency's own view of where its trips are, as the rider
// API sees it: the configured trusted feeds, and behind them this server's own
// driver Tracker. A trip a driver is reporting through this server is covered
// exactly as one an external feed reports — the feed must never carry a rider
// estimate beside it (spec §3), and rider points are corroborated against it —
// without the operator having to point TRUSTED_GTFS_RT_URLS back at the
// server itself.
type TrustedSources struct {
	Feed    *rider.TrustedFeed
	Tracker *tracking.Tracker // nil when there is no local driver half to consult
}

func (t TrustedSources) Configured() bool           { return t.Feed.Configured() }
func (t TrustedSources) Health() []rider.FeedHealth { return t.Feed.Health() }

func (t TrustedSources) Lookup(key rider.TripKey, now time.Time) (rider.TrustedVehicle, bool) {
	if v, ok := t.Feed.Lookup(key, now); ok {
		return v, true
	}
	// The feed reports the trip and gives no vehicle: it has several on it,
	// and a driver here is one of them or one more, so there is still no
	// telling which the rider is on.
	if t.Tracker == nil || t.Feed.Covers(key, now) {
		return rider.TrustedVehicle{}, false
	}
	// A rider's points are checked against this position. With two or more
	// vehicles on the trip, as on a route run from frequencies.txt, it isn't
	// known which one the rider is on, and the wrong one would contradict a
	// rider who is right, so none is given.
	v, vehicles := t.Tracker.ResolveTrip(key.TripID, key.StartDate)
	if vehicles != 1 {
		return rider.TrustedVehicle{}, false
	}
	return rider.TrustedVehicle{
		VehicleID: v.VehicleID,
		Pos:       rider.LatLon{Lat: v.Latitude, Lon: v.Longitude},
		Timestamp: time.Unix(v.Timestamp, 0),
	}, true
}

// Covers reports whether the feed or a driver here reports key's trip, however
// many vehicles run it.
func (t TrustedSources) Covers(key rider.TripKey, now time.Time) bool {
	if t.Feed.Covers(key, now) {
		return true
	}
	if t.Tracker == nil {
		return false
	}
	_, vehicles := t.Tracker.ResolveTrip(key.TripID, key.StartDate)
	return vehicles > 0
}

// registrationLimiter is what the service asks of the limiter on rider
// registration: whether another one from an address fits in its window, how
// long a refused one waits, and to stop.
type registrationLimiter interface {
	Allow(ip string) bool
	RetryAfter() time.Duration
	Stop()
}

// RiderService is the rider API: the HTTP surface over the rider engine, its
// store and the trusted feed.
type RiderService struct {
	store        RiderStore
	agg          *rider.Aggregator
	index        func() *rider.Index // current index (Refresher.Current in production)
	trusted      TrustedLookup
	regLimiter   registrationLimiter
	batchLimiter *auth.VehicleRateLimiter
	rideLimiter  *auth.VehicleRateLimiter
	jwtSecret    []byte
	jwtTTL       time.Duration
	trustProxy   bool
	now          func() time.Time

	// rideLocks serialise the starts of one rider (see riderLock).
	rideLocks [riderLockStripes]sync.Mutex

	// positionLocks serialise position ingestion and ride finalisation for
	// one ride, keyed by ride id: a slow database write on one ride must not
	// hold up unrelated rides that a shared stripe would have queued it
	// behind. Entries are reference-counted and removed when the last holder
	// releases (positionLock/releasePositionLock).
	positionMu    sync.Mutex
	positionLocks map[string]*ridePositionLock

	pendingMu              sync.Mutex
	pendingPositionBatches map[string]pendingPositionBatch
}

// NewRiderService wires the rider API together. It starts both rate limiters,
// so every caller must Stop the service it gets back.
func NewRiderService(store RiderStore, agg *rider.Aggregator, index func() *rider.Index, trusted TrustedLookup,
	jwtSecret []byte, jwtTTL time.Duration, trustProxy bool) *RiderService {
	return &RiderService{
		store:                  store,
		agg:                    agg,
		index:                  index,
		trusted:                trusted,
		regLimiter:             auth.NewRegistrationRateLimiter(),
		batchLimiter:           auth.NewKeyedRateLimiter(riderBatchInterval, riderBatchBurst, true),
		rideLimiter:            auth.NewKeyedRateLimiter(riderRideInterval, riderRideBurst, true),
		jwtSecret:              jwtSecret,
		jwtTTL:                 jwtTTL,
		trustProxy:             trustProxy,
		now:                    time.Now,
		pendingPositionBatches: make(map[string]pendingPositionBatch),
		positionLocks:          make(map[string]*ridePositionLock),
	}
}

// Stop shuts down the service's rate limiters.
func (s *RiderService) Stop() {
	s.regLimiter.Stop()
	s.batchLimiter.Stop()
	s.rideLimiter.Stop()
}

// SetClock replaces the service's clock, which stamps rides and judges their
// points. The server never calls it: tests do, to ride the fixture schedule's
// trips at the times they run.
func (s *RiderService) SetClock(now func() time.Time) { s.now = now }

// Index is the schedule the service works against now. The server never
// calls it: a test checks that rider mode is handed the schedule the rest of
// the server shares.
func (s *RiderService) Index() *rider.Index { return s.index() }

// ReapRides ends the rides that have gone quiet or run too long by now and
// files what they amounted to; the rider runtime calls it on a ticker. Reap
// ends its sessions in place and leaves them registered, so each one is filed
// through finishRide — the single ride-ending path — which keeps the
// session's own end reason and unregisters it only once the store has
// accepted the outcome. A write that fails leaves the ride registered and
// ended, so the next call simply tries again.
func (s *RiderService) ReapRides(ctx context.Context, now time.Time) {
	for _, rideID := range s.agg.Reap(now) {
		// Every id Reap returns names an already-ended session, so
		// finishRide files it under the reason the session ended with;
		// this one is never the one recorded.
		if _, err := s.finishRide(ctx, rideID, rider.EndIdle); err != nil && !errors.Is(err, errRideNotActive) {
			slog.Error("rider: could not file a reaped ride, retrying next sweep",
				"ride_id", rideID, "error", err)
		}
	}
}

// TripNow is handleTripStatus's answer for one trip at the service's clock:
// whether the riders' position for it is in the feed, and how many riders
// count towards it.
func (s *RiderService) TripNow(key rider.TripKey) (inFeed bool, riders int) {
	now := s.now()
	return s.agg.TripStatus(key, now, s.coveredFunc(now))
}

// riderLock is the mutex that serialises one rider's ride starts. Two starts
// from the same rider at once — a retry racing the request it retries — would
// each see no active ride, each insert one, and leave the first orphaned until
// the reaper found it. Striping by rider id keeps the lock table fixed-size.
func (s *RiderService) riderLock(riderID string) *sync.Mutex {
	h := fnv.New32a()
	h.Write([]byte(riderID))
	return &s.rideLocks[h.Sum32()%riderLockStripes]
}

// ridePositionLock is one ride's lock and the number of holders and waiters
// that still need it.
type ridePositionLock struct {
	mu   sync.Mutex
	refs int
}

// positionLock hands out the lock for one ride. It is separate from riderLock
// because position reports are keyed by ride id, and keyed rather than striped
// so a slow database write on one ride holds only that ride's lock. Every call
// must be paired with releasePositionLock once the caller is done with the
// mutex.
func (s *RiderService) positionLock(rideID string) *sync.Mutex {
	s.positionMu.Lock()
	defer s.positionMu.Unlock()
	l, ok := s.positionLocks[rideID]
	if !ok {
		l = &ridePositionLock{}
		s.positionLocks[rideID] = l
	}
	l.refs++
	return &l.mu
}

// releasePositionLock drops the reference positionLock took, deleting the
// entry once no holder or waiter remains, so the table holds only the rides
// actually in flight.
func (s *RiderService) releasePositionLock(rideID string) {
	s.positionMu.Lock()
	defer s.positionMu.Unlock()
	l, ok := s.positionLocks[rideID]
	if !ok {
		return
	}
	l.refs--
	if l.refs == 0 {
		delete(s.positionLocks, rideID)
	}
}

func (s *RiderService) getPendingPositionBatch(rideID string) (pendingPositionBatch, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	b, ok := s.pendingPositionBatches[rideID]
	return b, ok
}

func (s *RiderService) setPendingPositionBatch(rideID string, batch pendingPositionBatch) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.pendingPositionBatches[rideID] = batch
}

func (s *RiderService) clearPendingPositionBatch(rideID string) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	delete(s.pendingPositionBatches, rideID)
}

// retainPendingPositionBatch keeps the batch in memory and, best effort, in
// the store, so a restart before the flush does not lose the rider's points
// (#1108). The durable copy outlives the request. A failure to persist leaves
// the in-memory copy — the behaviour before this existed — and is logged
// rather than failed: the request is already answering for a failed write.
func (s *RiderService) retainPendingPositionBatch(ctx context.Context, rideID string, batch pendingPositionBatch) {
	s.setPendingPositionBatch(rideID, batch)

	records, _ := json.Marshal(batch.records)
	progress, _ := json.Marshal(batch.progress)
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pendingBatchPersistTimeout)
	defer cancel()
	if err := s.store.SavePendingRideBatch(persistCtx, store.PendingRideBatch{
		RideID:   rideID,
		RiderID:  batch.riderID,
		Records:  records,
		Progress: progress,
	}); err != nil {
		slog.Error("failed to persist retained position batch", "ride_id", rideID, "error", err)
	}
}

// dropPendingPositionBatch deletes the batch's durable copy first and only
// then forgets it in memory, returning the store's error. While the row
// exists the batch stays pending, so no newer batch can advance the ride's
// progress past this incomplete cleanup: a stale row replayed after a
// restart must never replace newer progress with its own. The delete runs
// detached from the request, under the ride's position lock, so it carries
// the same deadline as the save (#1121 review).
func (s *RiderService) dropPendingPositionBatch(ctx context.Context, rideID string) error {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pendingBatchPersistTimeout)
	defer cancel()
	if err := s.store.ClearPendingRideBatch(persistCtx, rideID); err != nil {
		slog.Error("failed to delete persisted position batch", "ride_id", rideID, "error", err)
		return err
	}
	s.clearPendingPositionBatch(rideID)
	return nil
}

// flushPendingPositionBatch commits the last accepted batch before another
// batch can be applied or the ride can be finalised. The per-ride position
// lock must be held by the caller.
func (s *RiderService) flushPendingPositionBatch(ctx context.Context, rideID string) error {
	b, ok := s.getPendingPositionBatch(rideID)
	if !ok {
		return nil
	}

	err := s.store.RecordRidePoints(ctx, rideID, b.riderID, b.records, b.progress)
	if err != nil {
		if errors.Is(err, store.ErrRideNotFound) {
			// The ride is gone: keep no copy in memory (the next startup
			// drops the row), whatever the delete does.
			_ = s.dropPendingPositionBatch(ctx, rideID)
			s.clearPendingPositionBatch(rideID)
		}
		return err
	}

	// The points are stored, but until the durable copy is gone the batch
	// stays pending: failing here keeps newer batches out until a later
	// flush retries the delete (the points themselves dedup).
	return s.dropPendingPositionBatch(ctx, rideID)
}

// positionBatchFingerprint identifies a retried request independently of JSON
// whitespace or object-key ordering. positionUpload contains only JSON-safe
// scalar fields, so marshaling it cannot fail.
func positionBatchFingerprint(positions []positionUpload) string {
	encoded, _ := json.Marshal(positions)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// riderRegisterRequest is the body of POST /api/v1/rider/register.
type riderRegisterRequest struct {
	InstallationID string           `json:"installation_id"`
	Platform       string           `json:"platform"`
	AppID          string           `json:"app_id"`
	AppVersion     string           `json:"app_version"`
	Attestation    *json.RawMessage `json:"attestation"`
}

type riderRegisterResponse struct {
	RiderID               string `json:"rider_id"`
	Token                 string `json:"token"`
	ReportIntervalSeconds int    `json:"report_interval_seconds"`
	MaxBatchSize          int    `json:"max_batch_size"`
}

// startRideRequest is the body of POST /api/v1/rider/rides.
type startRideRequest struct {
	TripID            string `json:"trip_id"`
	StartDate         string `json:"start_date"`
	RouteID           string `json:"route_id"`
	VehicleID         string `json:"vehicle_id"`
	BoardingStopID    string `json:"boarding_stop_id"`
	DestinationStopID string `json:"destination_stop_id"`
}

// rideDestination is where the rider said they are getting off, positioned.
type rideDestination struct {
	StopID    string  `json:"stop_id"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

type startRideResponse struct {
	RideID                string           `json:"ride_id"`
	State                 string           `json:"state"`
	ReportIntervalSeconds int              `json:"report_interval_seconds"`
	MaxBatchSize          int              `json:"max_batch_size"`
	Destination           *rideDestination `json:"destination,omitempty"`
}

// endRideRequest is the body of POST /api/v1/rider/rides/{id}/end.
type endRideRequest struct {
	Reason string `json:"reason"`
}

type rideSummaryJSON struct {
	Points          int `json:"points"`
	Matched         int `json:"matched"`
	Corroborated    int `json:"corroborated"`
	DurationSeconds int `json:"duration_seconds"`
}

type endRideResponse struct {
	Status  string          `json:"status"`
	Summary rideSummaryJSON `json:"summary"`
}

// positionUpload is one location report from the device. Accuracy, Speed and
// Bearing are pointers because a device that has no reading for them must be
// able to say so rather than claim a zero.
type positionUpload struct {
	Latitude  float64  `json:"latitude"`
	Longitude float64  `json:"longitude"`
	Accuracy  *float64 `json:"accuracy"`
	Speed     *float64 `json:"speed"`
	Bearing   *float64 `json:"bearing"`
	Timestamp int64    `json:"timestamp"`
}

// positionsRequest is the body of POST /api/v1/rider/rides/{id}/positions.
type positionsRequest struct {
	Positions []positionUpload `json:"positions"`
}

type positionsResponse struct {
	State          string `json:"state"`
	Published      bool   `json:"published"`
	Corroboration  string `json:"corroboration"`
	Accepted       int    `json:"accepted"`
	Ignored        int    `json:"ignored"`
	OffRouteStreak int    `json:"off_route_streak"`
	Ended          bool   `json:"ended"`
	EndReason      string `json:"end_reason"`
}

// pendingPositionBatch is a batch the aggregator accepted but the store did
// not commit. It is retained until persistence succeeds, so a retry cannot
// advance the session twice and a newer batch cannot overtake it.
type pendingPositionBatch struct {
	riderID     string
	fingerprint string
	records     []store.RidePointRecord
	progress    store.RideProgress
	response    positionsResponse
}

type tripStatusResponse struct {
	TripID        string `json:"trip_id"`
	StartDate     string `json:"start_date"`
	Trusted       bool   `json:"trusted"`
	RiderReported bool   `json:"rider_reported"`
	Riders        int    `json:"riders"`
}

// decodeRiderJSON reads one JSON object of at most riderMaxBodyBytes from the
// request into dst. It reports whether it did, having answered when it didn't.
func decodeRiderJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	return httpx.RequireJSON(w, r) && httpx.DecodeJSONBody(w, r, dst, riderMaxBodyBytes)
}

// handleRegister creates (or refreshes) the anonymous rider behind an
// installation id and hands back a session token. A first registration answers
// 201; a returning installation answers 200 with the same rider id.
func (s *RiderService) handleRegister() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The limit is checked before the body is read: registration mints
		// credentials, so a flood must cost as little as possible.
		if !s.regLimiter.Allow(httpx.ClientIP(r, s.trustProxy)) {
			httpx.SetRetryAfter(w, s.regLimiter.RetryAfter())
			httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many registrations, try again later"})
			return
		}

		var req riderRegisterRequest
		if !decodeRiderJSON(w, r, &req) {
			return
		}
		if msg, ok := req.validate(); !ok {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
			return
		}

		rd, created, err := s.store.RegisterRider(r.Context(), req.InstallationID, req.Platform, req.AppID, req.AppVersion)
		if err != nil {
			slog.Error("failed to register rider", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		token, err := auth.GenerateRiderJWT(rd.ID, s.jwtSecret, s.jwtTTL)
		if err != nil {
			slog.Error("failed to sign rider token", "rider_id", rd.ID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		httpx.WriteJSON(w, status, riderRegisterResponse{
			RiderID:               rd.ID,
			Token:                 token,
			ReportIntervalSeconds: riderReportIntervalSeconds,
			MaxBatchSize:          riderMaxBatchSize,
		})
	}
}

// validate reports whether the registration is acceptable, and why not.
func (req *riderRegisterRequest) validate() (string, bool) {
	if _, err := uuid.Parse(req.InstallationID); err != nil {
		return "installation_id must be a UUID", false
	}
	if !riderPlatforms[req.Platform] {
		return "platform must be one of ios, android, other", false
	}
	if !model.StorableText(req.AppID) || !model.StorableText(req.AppVersion) {
		return "app_id and app_version have a character that can't be saved", false
	}
	if tooLong(req.AppID) || tooLong(req.AppVersion) {
		return "app_id and app_version must be at most 100 characters", false
	}
	// Attestation is accepted by the schema so clients can be built against
	// the final shape, but nothing here verifies one yet; silently ignoring it
	// would let a client believe it had attested.
	if req.Attestation != nil && !bytes.Equal(bytes.TrimSpace(*req.Attestation), []byte("null")) {
		return "attestation not supported", false
	}
	return "", true
}

// handleStartRide opens a ride on a scheduled trip, superseding whatever ride
// the same rider had open.
func (s *RiderService) handleStartRide() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		riderID, ok := auth.RiderIDFromContext(r.Context())
		if !ok {
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}
		if !s.rideLimiter.Allow(riderID) {
			httpx.SetRetryAfter(w, s.rideLimiter.RetryAfter())
			httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many ride changes, slow down"})
			return
		}

		var req startRideRequest
		if !decodeRiderJSON(w, r, &req) {
			return
		}
		if req.TripID == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "trip_id is required"})
			return
		}
		for _, id := range []string{req.TripID, req.RouteID, req.BoardingStopID, req.DestinationStopID} {
			if !model.StorableText(id) {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "identifiers have a character that can't be saved"})
				return
			}
		}
		if tooLong(req.TripID) || tooLong(req.RouteID) || tooLong(req.BoardingStopID) || tooLong(req.DestinationStopID) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "identifiers must be at most 100 characters"})
			return
		}
		// A vehicle id names the same thing here as everywhere else in the
		// API, so it is held to the same shape.
		if req.VehicleID != "" {
			if err := ValidateVehicleID(req.VehicleID); err != nil {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		}
		if req.StartDate != "" && !model.ValidServiceDate(req.StartDate) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "start_date must be a valid date in YYYYMMDD format"})
			return
		}

		index := s.index()
		if index == nil {
			httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "schedule data unavailable"})
			return
		}
		trip, ok := index.Trip(req.TripID)
		if !ok {
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "unknown trip"})
			return
		}
		// A client that names no service date gets the one this trip actually
		// runs on, which for an after-midnight departure is not always the one
		// the 03:00 cutoff derives; a client that names one is held to it. A
		// trip in frequencies.txt is dated by the window that holds its run's
		// start, or that ended just before a late run left, which can run
		// past midnight while its pattern of stop times does not, and a rider
		// boards partway along the run. A timetabled trip's stop times
		// already place its run, so RunServiceDate gives it ServiceDateFor's
		// date from the boarding time itself: shifting it back could cross
		// midnight into a day its run is not on.
		startDate := req.StartDate
		if startDate == "" {
			startedAt := s.now()
			if trip.InFrequencies() {
				// A run start in no window while the boarding time is in one
				// is a rider who tapped before that window's first run reached
				// their stop, as at a window that opens at midnight, so the
				// boarding time dates the ride.
				runStart := boardedRunStart(trip, req.BoardingStopID, startedAt)
				if index.InWindow(trip, runStart) || !index.InWindow(trip, startedAt) {
					startedAt = runStart
				}
			}
			startDate = index.RunServiceDate(trip, startedAt)
		}
		if !index.ActiveOn(trip, startDate) {
			httpx.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "trip not active on start_date"})
			return
		}
		if req.RouteID != "" && req.RouteID != trip.RouteID {
			httpx.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "route_id does not match the trip"})
			return
		}

		// One start per rider at a time, from here to the new session's
		// registration: see riderLock.
		mu := s.riderLock(riderID)
		mu.Lock()
		defer mu.Unlock()

		// One rider rides one vehicle. The old ride goes through finishRide so
		// its reputation outcome is applied and its session stops publishing.
		// A ride that has already gone is nothing to supersede. finishRide
		// hands back the rider it has just re-scored, which is the rider this
		// new ride needs; only when nothing was superseded is a read needed.
		var rd *store.Rider
		if oldID, ok := s.agg.ActiveRideForRider(riderID); ok {
			superseded, err := s.finishRide(r.Context(), oldID, rider.EndSuperseded)
			if err != nil && !errors.Is(err, errRideNotActive) {
				slog.Error("failed to supersede the rider's previous ride", "ride_id", oldID, "error", err)
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				return
			}
			rd = superseded.rider
		}
		if rd == nil {
			loaded, err := s.store.GetRider(r.Context(), riderID)
			if err != nil {
				if errors.Is(err, store.ErrRiderNotFound) {
					slog.Warn("start ride: rider not found", "rider_id", riderID)
					httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown rider"})
					return
				}
				slog.Error("failed to load rider", "rider_id", riderID, "error", err)
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				return
			}
			rd = loaded
		}

		routeID := req.RouteID
		if routeID == "" {
			routeID = trip.RouteID
		}
		ride := &store.Ride{
			ID:                uuid.NewString(),
			RiderID:           riderID,
			TripID:            req.TripID,
			StartDate:         startDate,
			RouteID:           routeID,
			VehicleID:         req.VehicleID,
			BoardingStopID:    req.BoardingStopID,
			DestinationStopID: req.DestinationStopID,
		}
		if err := s.store.StartRide(r.Context(), ride); err != nil {
			// Another instance started a ride for this rider between the
			// supersede above and this insert; riderLock only covers this one.
			// The client's own retry will supersede whichever ride won.
			if errors.Is(err, store.ErrActiveRideExists) {
				slog.Warn("concurrent start for one rider", "rider_id", riderID, "trip_id", req.TripID)
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "rider already has an active ride"})
				return
			}
			slog.Error("failed to start ride", "rider_id", riderID, "trip_id", req.TripID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		key := rider.TripKey{TripID: ride.TripID, StartDate: ride.StartDate}
		s.agg.Add(rider.NewSession(ride.ID, riderID, key, trip, rider.ParseTier(rd.Tier), ride.StartedAt))

		httpx.WriteJSON(w, http.StatusCreated, startRideResponse{
			RideID:                ride.ID,
			State:                 ride.State,
			ReportIntervalSeconds: riderReportIntervalSeconds,
			MaxBatchSize:          riderMaxBatchSize,
			Destination:           destinationOf(trip, ride.DestinationStopID),
		})
	}
}

// resolvePositionRide also permits an ended session while it still has a
// pending batch. The retry/finalisation path must be able to persist that batch
// before the session is removed.
func (s *RiderService) resolvePositionRide(w http.ResponseWriter, rideID, riderID string) (rider.RideSnapshot, bool) {
	snap, ok := s.agg.Snapshot(rideID)
	if !ok && uuid.Validate(rideID) != nil {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "ride not found"})
		return rider.RideSnapshot{}, false
	}
	if !ok {
		httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "ride ended"})
		return rider.RideSnapshot{}, false
	}
	if snap.RiderID != riderID {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "ride not found"})
		return rider.RideSnapshot{}, false
	}
	if snap.Ended {
		if _, pending := s.getPendingPositionBatch(rideID); !pending {
			httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "ride ended"})
			return rider.RideSnapshot{}, false
		}
	}
	return snap, true
}

// handleEndRide closes a ride at the client's request.
func (s *RiderService) handleEndRide() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		riderID, ok := auth.RiderIDFromContext(r.Context())
		if !ok {
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}
		if !s.rideLimiter.Allow(riderID) {
			httpx.SetRetryAfter(w, s.rideLimiter.RetryAfter())
			httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many ride changes, slow down"})
			return
		}

		var req endRideRequest
		if !decodeRiderJSON(w, r, &req) {
			return
		}
		reason, ok := rider.ParseClientEndReason(req.Reason)
		if !ok {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown end reason"})
			return
		}

		snap, ok := s.resolvePositionRide(w, r.PathValue("id"), riderID)
		if !ok {
			return
		}
		rideID := snap.ID

		finished, err := s.finishRide(r.Context(), rideID, reason)
		if err != nil {
			if errors.Is(err, errRideNotActive) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "ride ended"})
				return
			}
			slog.Error("failed to end ride", "ride_id", rideID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		summary := finished.summary
		duration := max(summary.Duration, 0)
		httpx.WriteJSON(w, http.StatusOK, endRideResponse{
			Status: "ride ended",
			Summary: rideSummaryJSON{
				Points:          summary.Counts.Total,
				Matched:         summary.Counts.Matched,
				Corroborated:    summary.Counts.Corroborated,
				DurationSeconds: int(duration.Seconds()),
			},
		})
	}
}

// handlePositions verifies a batch of positions against the ride's trip. The
// batch is judged whatever the rider's reputation says: a blocked rider gets
// honest verdicts back and simply has nothing recorded or published, so a
// client cannot tell it is being shadowed and stop reporting.
func (s *RiderService) handlePositions() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		riderID, ok := auth.RiderIDFromContext(r.Context())
		if !ok {
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}
		// Reporting is the hot path of the whole API: the limit is checked
		// before the body is read, and before the ride is even looked up.
		if !s.batchLimiter.Allow(riderID) {
			httpx.SetRetryAfter(w, s.batchLimiter.RetryAfter())
			httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many position reports, slow down"})
			return
		}

		rideID := r.PathValue("id")

		// Initial existence and ownership check.
		if _, ok := s.resolvePositionRide(w, rideID, riderID); !ok {
			return
		}

		// Decode and validate before acquiring the position lock.
		var req positionsRequest
		if !decodeRiderJSON(w, r, &req) {
			return
		}

		if len(req.Positions) == 0 {
			httpx.WriteJSON(w, http.StatusBadRequest,
				map[string]string{"error": "positions must contain at least one position"})
			return
		}

		if len(req.Positions) > riderMaxBatchSize {
			httpx.WriteJSON(w, http.StatusBadRequest,
				map[string]string{"error": "too many positions in one report"})
			return
		}

		points := make([]rider.Point, 0, len(req.Positions))
		for _, p := range req.Positions {
			if msg, ok := p.validate(); !ok {
				httpx.WriteJSON(w, http.StatusBadRequest,
					map[string]string{"error": msg})
				return
			}
			points = append(points, p.point())
		}

		// Serialize processing for this ride.
		lock := s.positionLock(rideID)
		lock.Lock()
		defer func() {
			lock.Unlock()
			s.releasePositionLock(rideID)
		}()

		// The ride may have ended while the request body was being read.
		snap, ok := s.resolvePositionRide(w, rideID, riderID)
		if !ok {
			return
		}

		fingerprint := positionBatchFingerprint(req.Positions)
		if pending, hasPending := s.getPendingPositionBatch(rideID); hasPending {
			// The previous batch must be durable before this request can either
			// be acknowledged as its retry or advance the session with newer data.
			if err := s.flushPendingPositionBatch(r.Context(), rideID); err != nil {
				if errors.Is(err, store.ErrRideNotFound) {
					s.agg.Remove(rideID)
					httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "ride ended"})
				} else {
					slog.Error("failed to recover pending ride points", "ride_id", rideID, "error", err)
					httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				}
				return
			}

			current, exists := s.agg.Snapshot(rideID)
			if fingerprint == pending.fingerprint {
				// This is the same request the server already applied. Return its
				// original result without applying the points to the session again.
				if exists && current.Ended {
					endCtx := context.WithoutCancel(r.Context())

					if _, err := s.finishRideLocked(
						endCtx, rideID, current.Summary.EndReason,
					); err != nil && !errors.Is(err, errRideNotActive) {
						slog.Error("failed to finish recovered rider session",
							"ride_id", rideID,
							"error", err,
						)
						// Position records are already durable.
						// ReapRides will retry finalization.
					}
				}
				httpx.WriteJSON(w, http.StatusOK, pending.response)
				return
			}

			// The original batch is now stored, but an ended ride cannot accept
			// a newer batch. File the ended session before returning the conflict.
			if !exists || current.Ended {
				if exists {
					endCtx := context.WithoutCancel(r.Context())
					if _, err := s.finishRideLocked(endCtx, rideID, current.Summary.EndReason); err != nil && !errors.Is(err, errRideNotActive) {
						slog.Error("failed to finish recovered rider session", "ride_id", rideID, "error", err)
						httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
						return
					}
				}
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "ride ended"})
				return
			}
			snap = current
		}

		now := s.now()
		// A trip the agency's own feed can speak for is judged against it; with
		// no feed the engine has only the schedule and the shape to go on.
		var lookup func(rider.TripKey) (rider.TrustedVehicle, bool)
		if s.trusted != nil {
			lookup = func(k rider.TripKey) (rider.TrustedVehicle, bool) { return s.trusted.Lookup(k, now) }
		}
		res, err := s.agg.ApplyBatch(rideID, points, lookup, now)
		if err != nil {
			// The ride ended, or was superseded onto another trip, while the
			// batch was in flight.
			if errors.Is(err, rider.ErrUnknownRide) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "ride ended"})
				return
			}
			slog.Error("failed to apply rider positions", "ride_id", rideID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		response := positionsResponse{
			State:          res.Summary.State.String(),
			Published:      res.Published,
			Corroboration:  res.Corroboration.String(),
			Accepted:       res.Accepted,
			Ignored:        res.Ignored,
			OffRouteStreak: res.OffRouteStreak,
			Ended:          res.Summary.Ended(),
			EndReason:      string(res.Summary.EndReason),
		}

		// Nothing a blocked rider reports is stored: their points are neither
		// evidence nor a position, so keeping them would only cost storage. A
		// batch that produced no points has nothing to say either.
		if snap.Tier != rider.TierBlocked && len(res.Points) > 0 {
			records := ridePointRecords(res.Points)
			progress := progressOf(res.Summary)
			if err := s.store.RecordRidePoints(r.Context(), rideID, riderID, records, progress); err != nil {
				if errors.Is(err, store.ErrRideNotFound) {
					s.agg.Remove(rideID)
					httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "ride ended"})
					return
				}

				// Keep the exact applied result. A same-batch retry flushes these
				// records and returns this response; a newer batch must flush them
				// before it can touch the aggregator.
				s.retainPendingPositionBatch(r.Context(), rideID, pendingPositionBatch{
					riderID:     riderID,
					fingerprint: fingerprint,
					records:     records,
					progress:    progress,
					response:    response,
				})
				slog.Error("failed to record rider points; batch retained", "ride_id", rideID, "error", err)
				if res.Summary.Ended() {
					// The engine has already ended this ride. Make one recovery attempt
					// before returning so a transient point-write failure does not
					// leave the ended ride unfiled. A persistent failure leaves the
					// batch pending and the ended session available for a later retry.
					endCtx := context.WithoutCancel(r.Context())
					if flushErr := s.flushPendingPositionBatch(endCtx, rideID); flushErr != nil {
						if errors.Is(flushErr, store.ErrRideNotFound) {
							s.agg.Remove(rideID)
						}
						slog.Error("failed to recover pending ride points", "ride_id", rideID, "error", flushErr)
					} else {
						// The retained records are stored, which is what the rider
						// asked for; filing the ride is the server's own work and
						// the reaper retries it. Answering 500 here would send the
						// retry into "ride ended" with no end_reason (#1108).
						if _, finishErr := s.finishRideLocked(endCtx, rideID, res.Summary.EndReason); finishErr != nil && !errors.Is(finishErr, errRideNotActive) {
							slog.Error("failed to finish a ride after retaining its points batch", "ride_id", rideID, "error", finishErr)
						}
						httpx.WriteJSON(w, http.StatusOK, response)
						return
					}
				}
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				return
			}
		}

		// The engine ended the ride itself: it was rejected, or contradicted.
		// Finalisation is serialized with position writes by the same ride lock.
		if res.Summary.Ended() {
			endCtx := context.WithoutCancel(r.Context())
			if _, err := s.finishRideLocked(endCtx, rideID, res.Summary.EndReason); err != nil && !errors.Is(err, errRideNotActive) {
				slog.Error("failed to finish a ride the engine ended", "ride_id", rideID, "error", err)
			}
		}

		httpx.WriteJSON(w, http.StatusOK, response)
	}
}

// handleTripStatus reports what is known about one trip: whether the agency's
// own feed covers it, and what its riders add up to.
func (s *RiderService) handleTripStatus() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		index := s.index()
		if index == nil {
			httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "schedule data unavailable"})
			return
		}

		now := s.now()
		startDate := r.URL.Query().Get("start_date")
		if startDate != "" && !model.ValidServiceDate(startDate) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "start_date must be a valid date in YYYYMMDD format"})
			return
		}

		tripID := r.PathValue("trip_id")
		trip, ok := index.Trip(tripID)
		if !ok {
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "unknown trip"})
			return
		}
		// With no start_date, the run in progress is the one asked about: the
		// date a ride started now without one gets, which for an
		// after-midnight run is not always the one the 03:00 cutoff derives.
		if startDate == "" {
			startDate = index.RunServiceDate(trip, now)
		}

		key := rider.TripKey{TripID: tripID, StartDate: startDate}
		covered := s.coveredFunc(now)
		riderReported, riders := s.agg.TripStatus(key, now, covered)
		httpx.WriteJSON(w, http.StatusOK, tripStatusResponse{
			TripID:        tripID,
			StartDate:     startDate,
			Trusted:       covered != nil && covered(key),
			RiderReported: riderReported,
			Riders:        riders,
		})
	}
}

// Estimates is the rider-derived vehicle position of every trip the riders can
// vouch for and the agency's own feed does not already cover.
func (s *RiderService) Estimates(now time.Time) []rider.TripEstimate {
	return s.agg.Estimates(now, s.coveredFunc(now))
}

// RiderStatus is the rider subsystem's account of itself for the admin status
// endpoint: the schedule it is matching against, the trusted feeds it is
// checked against, its riders and the rides it is holding. The ride counts are
// judged at the service's own clock, since a session only counts while its
// points are fresh.
func (s *RiderService) RiderStatus(ctx context.Context) (RiderStatusResponse, error) {
	now := s.now()
	status := RiderStatusResponse{Enabled: true}

	// The index is nil until the first refresh has landed; the rest of the
	// status is still worth reporting while that is true.
	if index := s.index(); index != nil {
		stats := index.Stats()
		status.GTFS = &RiderGTFSStatus{
			Source:   rider.ShownGTFSSource(stats.Source),
			LoadedAt: adminRiderTime(stats.LoadedAt),
			Trips:    stats.Trips,
			Shapes:   stats.Shapes,
			Timezone: index.Timezone().String(),
		}
	}

	if s.trusted != nil && s.trusted.Configured() {
		status.TrustedFeeds = riderFeedStatuses(s.trusted.Health())
	}

	byTier, err := s.store.CountRidersByTier(ctx)
	if err != nil {
		return RiderStatusResponse{}, err
	}
	counts := RiderTierCounts{
		Trusted: byTier[string(rider.TierTrusted)],
		Blocked: byTier[string(rider.TierBlocked)],
	}
	// Every tier counts towards the total, including any the store knows about
	// and this build does not.
	for _, n := range byTier {
		counts.Total += n
	}
	status.Riders = &counts

	status.Rides = &RiderRideCounts{
		Active:      s.agg.ActiveCount(),
		Publishable: s.agg.PublishableCount(now, s.coveredFunc(now)),
	}
	return status, nil
}

// coveredFunc reports, for a trip, whether the trusted feed already speaks for
// it at now. It returns nil when there is no trusted feed to ask, which is what
// the aggregator expects for "nothing is covered".
func (s *RiderService) coveredFunc(now time.Time) func(rider.TripKey) bool {
	if s.trusted == nil {
		return nil
	}
	return func(k rider.TripKey) bool { return s.trusted.Covers(k, now) }
}

// validate reports whether one uploaded position is usable, and why not. The
// engine judges everything else; this only rejects what could not have come
// from a working device.
func (p positionUpload) validate() (string, bool) {
	if p.Timestamp <= 0 {
		return "each position needs a timestamp", false
	}
	// Coordinates off the globe cannot be judged at all. A zeroed fix is left
	// to the engine, which ignores null island along with every other point it
	// cannot use.
	if p.Latitude < -90 || p.Latitude > 90 || p.Longitude < -180 || p.Longitude > 180 {
		return "latitude and longitude must be valid coordinates", false
	}
	return "", true
}

// point is the upload as the engine takes it, with -1 standing in for each
// optional the device did not report.
func (p positionUpload) point() rider.Point {
	return rider.Point{
		Pos:       rider.LatLon{Lat: p.Latitude, Lon: p.Longitude},
		Accuracy:  orMissing(p.Accuracy),
		Speed:     orMissing(p.Speed),
		Bearing:   orMissing(p.Bearing),
		Timestamp: time.Unix(p.Timestamp, 0),
	}
}

// orMissing is the engine's sentinel for an optional reading the device did not
// supply.
func orMissing(v *float64) float64 {
	if v == nil {
		return -1
	}
	return *v
}

// reported turns the engine's -1 sentinel back into an absent value, so a
// reading the device never made is stored as NULL rather than as a number.
// Only the sentinel itself is absent: a genuinely negative reading is the
// device's, and stays.
func reported(v float64) *float64 {
	if v == -1 {
		return nil
	}
	return &v
}

// scheduleDeviationSeconds is how far off schedule a point was, or nil for a
// verdict that never reached the schedule check. An off-route or implausible
// point is judged and returned before the schedule is consulted, so its zero
// deviation is "not measured", not "exactly on time", and storing it as a
// number would make every rejected point look punctual.
func scheduleDeviationSeconds(v rider.Verdict) *int {
	if v.Outcome != rider.Matched && v.Outcome != rider.OffSchedule {
		return nil
	}
	seconds := int(v.ScheduleDeviation.Seconds())
	return &seconds
}

// ridePointRecords is a batch of verified points as persistence takes them.
func ridePointRecords(points []rider.AppliedPoint) []store.RidePointRecord {
	out := make([]store.RidePointRecord, 0, len(points))
	for _, p := range points {
		out = append(out, store.RidePointRecord{
			Latitude:                 p.Pos.Lat,
			Longitude:                p.Pos.Lon,
			Accuracy:                 reported(p.Accuracy),
			Speed:                    reported(p.Speed),
			Bearing:                  reported(p.Bearing),
			Timestamp:                p.Timestamp.Unix(),
			Outcome:                  p.Verdict.Outcome.String(),
			Corroboration:            p.Verdict.Corroboration.String(),
			AlongShape:               p.Verdict.AlongShape,
			DistanceToShape:          p.Verdict.DistanceToShape,
			ScheduleDeviationSeconds: scheduleDeviationSeconds(p.Verdict),
		})
	}
	return out
}

type finishedRide struct {
	rider   *store.Rider
	summary rider.RideSummary
}

// finishRide persists what a ride amounted to and retires its session. It
// works from a snapshot rather than the session itself: a registered session is
// only ever read under the aggregator's lock, because points may still be being
// applied to it. The session is ended first and unregistered only once the
// store has accepted the outcome — a failed write leaves the ride ended but
// registered, so the reaper files it rather than losing the ride's points and
// its reputation effect. A session that ended itself (rejected, or reaped)
// keeps its own end reason; the first end wins.
func (s *RiderService) finishRide(ctx context.Context, rideID string, reason rider.EndReason) (finishedRide, error) {
	lock := s.positionLock(rideID)
	lock.Lock()
	defer func() {
		lock.Unlock()
		s.releasePositionLock(rideID)
	}()
	return s.finishRideLocked(ctx, rideID, reason)
}

// finishRideLocked requires the ride's position lock. Pending accepted points
// are committed before the session is ended and its outcome is recorded.
func (s *RiderService) finishRideLocked(ctx context.Context, rideID string, reason rider.EndReason) (finishedRide, error) {
	if err := s.flushPendingPositionBatch(ctx, rideID); err != nil {
		if errors.Is(err, store.ErrRideNotFound) {
			s.agg.Remove(rideID)
			return finishedRide{}, errRideNotActive
		}
		return finishedRide{}, err
	}

	// Ended under the aggregator's lock before anything is persisted, the way
	// the reaper ends rides: from this moment a batch for the ride is answered
	// "ride ended" rather than folded into a session whose outcome has
	// already been read, so what is written is the whole ride. The session
	// stays registered until the store has accepted the outcome — a failed
	// write leaves it ended and registered, and the reaper files it on its
	// next sweep — and a session that ended itself keeps its own reason.
	snap, ok := s.agg.End(rideID, reason, s.now())
	if !ok {
		return finishedRide{}, errRideNotActive
	}

	outcome := rideOutcomeOf(snap.Summary, snap.Summary.EndReason)

	updated, err := s.store.FinishRide(ctx, rideID, outcome)
	if err != nil {
		// The row has already ended: this session is stale, and retrying it
		// forever would only keep it registered.
		if errors.Is(err, store.ErrRideNotFound) {
			s.agg.Remove(rideID)
			return finishedRide{}, errRideNotActive
		}
		return finishedRide{}, err
	}

	s.agg.Remove(rideID)
	// A score change lands on the ride the rider has in flight, if the ride
	// that just ended was not it.
	s.agg.SetTier(updated.ID, rider.ParseTier(updated.Tier))
	return finishedRide{rider: updated, summary: snap.Summary}, nil
}

// rideOutcomeOf is what a finished ride amounts to for the store: the progress
// it reached, the reputation it earned and why it ended. The end reason
// overrides the summary's own, so that a caller-supplied reason is the one
// scored.
func rideOutcomeOf(summary rider.RideSummary, reason rider.EndReason) store.RideOutcome {
	summary.EndReason = reason
	return store.RideOutcome{
		EndReason:    string(reason),
		Progress:     progressOf(summary),
		ScoreDelta:   rider.ScoreDelta(summary),
		Rejected:     summary.State == rider.Rejected,
		Corroborated: summary.Corroborated,
	}
}

// progressOf is the ride progress a summary amounts to. The counts are
// absolute, so writing them heals a record whose earlier write failed.
func progressOf(summary rider.RideSummary) store.RideProgress {
	return store.RideProgress{
		State:              summary.State.String(),
		Corroborated:       summary.Corroborated,
		PointsTotal:        summary.Counts.Total,
		PointsMatched:      summary.Counts.Matched,
		PointsCorroborated: summary.Counts.Corroborated,
		PointsContradicted: summary.Counts.Contradicted,
	}
}

// destinationOf positions the rider's destination stop on the trip, or returns
// nil when they named a stop the trip does not call at.
func destinationOf(trip *rider.TripInfo, stopID string) *rideDestination {
	if stopID == "" {
		return nil
	}
	for _, st := range trip.StopTimes {
		if st.StopID == stopID {
			return &rideDestination{StopID: st.StopID, Latitude: st.Pos.Lat, Longitude: st.Pos.Lon}
		}
	}
	return nil
}

// boardedRunStart is when the run a rider boarded at stopID at boardedAt left
// its first stop: the boarding time, less the schedule's time from the first
// departure to that stop. A rider boards partway along a run, so the window
// that holds its start can have ended before they board. It counts from the
// stop's own time rather than its place on the shape, as Verify counts from a
// point's: a stop the feed gives no coordinates shares its predecessor's
// place. A stop the trip does not call at, or none, says nothing of how far
// along the run they are, and leaves the boarding time.
func boardedRunStart(trip *rider.TripInfo, stopID string, boardedAt time.Time) time.Time {
	for _, st := range trip.StopTimes {
		if stopID != "" && st.StopID == stopID {
			return boardedAt.Add(-max(0, st.Arrival-trip.StopTimes[0].Departure))
		}
	}
	return boardedAt
}

// tooLong reports whether a client-supplied identifier has more characters
// than is worth storing.
func tooLong(v string) bool { return utf8.RuneCountInString(v) > riderMaxFieldLen }

// RegisterRiderRoutes mounts the rider API. Registration is the only route
// open to an unauthenticated caller.
func RegisterRiderRoutes(mux *http.ServeMux, s *RiderService, checker store.TokenChecker, revoker store.RiderTokenRevoker) {
	riderAuth := auth.RequireRider(s.jwtSecret, checker)
	mux.Handle("POST /api/v1/rider/register", s.handleRegister())
	mux.Handle("POST /api/v1/rider/logout", riderAuth(auth.HandleRiderLogout(revoker)))
	mux.Handle("POST /api/v1/rider/rides", riderAuth(s.handleStartRide()))
	mux.Handle("POST /api/v1/rider/rides/{id}/positions", riderAuth(s.handlePositions()))
	mux.Handle("POST /api/v1/rider/rides/{id}/end", riderAuth(s.handleEndRide()))
	mux.Handle("GET /api/v1/rider/trips/{trip_id}/status", riderAuth(s.handleTripStatus()))
}
