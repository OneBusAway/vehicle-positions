// Package tracking keeps the live state of the vehicles that report: the
// Tracker, which holds each vehicle's latest accepted report, and the
// TripLocator, which places it on its GTFS trip and stop.
package tracking

import (
	"cmp"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// VehicleState holds the latest known position of a vehicle.
type VehicleState struct {
	VehicleID string
	// VehicleLabel is the vehicle's label as of this report, so an admin
	// rename reaches the feed with the vehicle's next accepted report.
	VehicleLabel string
	TripID       string
	RouteID      string
	StartDate    string
	Latitude     float64
	Longitude    float64
	Bearing      *float64
	Speed        *float64
	Accuracy     *float64
	Timestamp    int64
	UpdatedAt    time.Time // server time when this report was received
	// ServerTripID is the database trips.id of the run this report belongs to,
	// or 0 for startup seeds and direct Update calls.
	ServerTripID int64
	// OccupancyStatus is the occupancy_status this report carried, "" when it
	// carried none.
	OccupancyStatus string
	// StopID and StopSequence are the stop of its trip that the vehicle's
	// latest report put it at (StoppedAt) or heading to. StopID is "" when that
	// report named no stop (TripLocator.locate says when), and for a vehicle
	// seeded at startup until it next reports.
	StopID       string
	StopSequence int
	StoppedAt    bool
	// StartTime and FrequencyBased describe the vehicle's run of TripID in the
	// loaded schedule (rider.TripInfo.Run): its start_time, "" for a trip run
	// by timetable and for a vehicle seeded at startup until it next reports,
	// and whether it is run by headway, which the feed calls UNSCHEDULED.
	StartTime      string
	FrequencyBased bool
	// StartTimeDate is the service date StartTime counts from: StartDate, or
	// when the report gave none, the date the schedule runs the trip on
	// nearest its start. "" when StartTime is.
	StartTimeDate string
	// ScheduleDeviation is how far from its trip's timetable the vehicle's
	// latest report put it, positive late (scheduleDeviation), worked out as
	// the report was accepted so that nothing reads the trail to answer it.
	// nil when that report did not say: no trip, a trip in frequencies.txt or
	// whose shape was drawn through its stops, off route, not yet left its
	// first stop or past its last, a stop with no time and no timed stop
	// after it, no run of the trip to judge against, further from it than
	// MaxScheduleDeviation, and a vehicle seeded at startup until it next
	// reports. Only driver reports reach the tracker, so a rider-derived
	// vehicle never has one.
	ScheduleDeviation *time.Duration
	// ScheduledDate is the service date ScheduleDeviation was measured
	// against. It is empty when there was no measurement.
	ScheduledDate string
	// ScheduledArrival is when the timetable has the vehicle's trip reach
	// StopID on the run ScheduleDeviation was measured against: the stop's
	// arrival_time, or for a stop whose times stop_times.txt left blank, the
	// time the GTFS parser filled in between the timed stops either side. nil
	// whenever ScheduleDeviation is.
	ScheduledArrival *time.Time
	// AlongShape is how far along its trip's shape the vehicle was last
	// placed, in metres: the projection hint for its next report on that trip.
	// It is nil until the vehicle has been placed on its current trip.
	AlongShape *float64
	// PredictedArrivals is when the vehicle is expected at each stop of its
	// trip from StopID on, in stop order, worked out as the report was
	// accepted (internal/arrivals). nil unless arrival predictions are on
	// and ScheduleDeviation is known. As ActiveVehicles hands them out, none
	// ahead of the vehicle is before the present (arrivalsAfterQuiet).
	PredictedArrivals []PredictedArrival
}

// ServiceDate is the GTFS service date of the reported run, when known.
func (v *VehicleState) ServiceDate() string {
	return cmp.Or(v.StartDate, v.ScheduledDate, v.StartTimeDate)
}

type tripStartHint struct {
	serverTripID int64
	at           time.Time
}

// Tracker maintains an in-memory map of current vehicle positions.
type Tracker struct {
	mu       sync.RWMutex
	vehicles map[string]*VehicleState
	seen     map[string]struct{}
	// removedAt is when Remove last dropped each vehicle, so UpdateAuthorized
	// can tell a report that raced a removal from one that came after it.
	removedAt map[string]time.Time
	// removedTrips is when RemoveTrip last ended each server trip, so
	// UpdateAuthorized can reject delayed reports for an ended trip without
	// fencing off a new trip on the same vehicle.
	removedTrips map[int64]time.Time
	// reportedTrips records when each server trip first had a report accepted,
	// so a delayed MarkTripStarted cannot reset its next projection to 0.
	reportedTrips map[int64]time.Time
	// tripStarted is when each vehicle started a trip, for those that have
	// since their last report: that report is the trip's first, and is placed
	// from the start of the shape. A start older than maxAge gives no hint, so
	// a first report that comes after a long silence gets none, like any other
	// vehicle with no recent place; cleanup drops it.
	tripStarted map[string]tripStartHint
	// locator places each accepted report on its GTFS trip; nil places none,
	// which leaves every vehicle's stop fields unset.
	locator *TripLocator
	// now is the tracker's clock: time.Now unless SetClock replaced it.
	now      func() time.Time
	maxAge   time.Duration
	done     chan struct{}
	stopOnce sync.Once
}

// NewTracker creates a Tracker with the given staleness threshold.
func NewTracker(maxAge time.Duration) *Tracker {
	if maxAge <= 0 {
		panic("maxAge must be positive")
	}

	t := &Tracker{
		vehicles:      make(map[string]*VehicleState),
		seen:          make(map[string]struct{}),
		removedAt:     make(map[string]time.Time),
		removedTrips:  make(map[int64]time.Time),
		reportedTrips: make(map[int64]time.Time),
		tripStarted:   make(map[string]tripStartHint),
		now:           time.Now,
		maxAge:        maxAge,
		done:          make(chan struct{}),
	}

	go func() {
		ticker := time.NewTicker(maxAge)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				t.cleanup()
			case <-t.done:
				return
			}
		}
	}()

	return t
}

func (t *Tracker) Stop() {
	t.stopOnce.Do(func() {
		close(t.done)
	})
}

// SetClock makes the tracker read the time from now instead of the system
// clock, for staleness, trip starts and removals. It lets a test move time on
// without reaching into the tracker.
func (t *Tracker) SetClock(now func() time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.now = now
}

// SetTripLocator makes UpdateAuthorized place each vehicle on its GTFS trip
// with l, which is where the feed's stop fields come from.
func (t *Tracker) SetTripLocator(l *TripLocator) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.locator = l
}

// Update stores or replaces the latest position for a vehicle. It names no
// stop: it is how the tracker is seeded at startup, and a seeded vehicle is
// placed on its trip by its next report.
func (t *Tracker) Update(loc *model.LocationReport) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.update(loc, tripPlace{})
}

// UpdateAuthorized is Update for a report whose authorization began at
// authorizedAt, placing the vehicle on its trip when a locator is set. A
// vehicle-wide Remove or a trip-scoped RemoveTrip (for loc.ServerTripID) at or
// after authorizedAt wins and the report is not applied, because the vehicle
// was deactivated or that trip ended while the report was being authorized and
// saved. A removal before authorizedAt does not block reports for a reactivated
// vehicle or a later trip. An outdated report — from an earlier server trip, or
// with an older timestamp on the same trip — is ignored while still returning
// true; false is returned only when an applicable Remove or RemoveTrip fence
// blocked the report.
func (t *Tracker) UpdateAuthorized(loc *model.LocationReport, authorizedAt time.Time) bool {
	id := loc.VehicleID
	for {
		t.mu.RLock()
		locator, previous, started := t.locator, t.vehicles[id], t.tripStarted[id]
		hint := t.hint(loc)
		t.mu.RUnlock()

		// Projection walks the shape. Keep it outside the lock so feed
		// requests and reports from other vehicles can make progress.
		var place tripPlace
		if locator != nil {
			place = locator.locate(loc, hint)
		}

		t.mu.Lock()
		if removed, ok := t.removedAt[id]; ok && !removed.Before(authorizedAt) {
			t.mu.Unlock()
			return false
		}
		if loc.ServerTripID > 0 {
			if removed, ok := t.removedTrips[loc.ServerTripID]; ok && !removed.Before(authorizedAt) {
				t.mu.Unlock()
				return false
			}
		}
		// An older report that finishes after a newer one lost the race.
		// An expired future-dated position cannot block a corrected report.
		// A delayed report from an earlier server trip cannot replace a newer
		// trip, and a newer trip's report is never blocked by an older trip's
		// fast phone clock. When the cached state is a startup seed
		// (ServerTripID == 0), same-trip ordering still applies unless this
		// report belongs to a confirmed newly started trip.
		if loc.ServerTripID > 0 {
			if ts, ok := t.tripStarted[id]; ok && ts.serverTripID > loc.ServerTripID {
				t.mu.Unlock()
				return true
			}
		}
		current := t.vehicles[id]
		if current != nil && current.UpdatedAt.After(t.now().Add(-t.maxAge)) {
			if loc.ServerTripID > 0 && current.ServerTripID > 0 && loc.ServerTripID < current.ServerTripID {
				t.mu.Unlock()
				return true
			}
			sameTrip := current.ServerTripID == loc.ServerTripID
			if !sameTrip && current.ServerTripID == 0 {
				ts, hasStart := t.tripStarted[id]
				confirmedNewTrip := hasStart && ts.serverTripID == loc.ServerTripID && ts.at.After(t.now().Add(-t.maxAge))
				sameTrip = !confirmedNewTrip
			}
			if sameTrip && loc.Timestamp < current.Timestamp {
				t.mu.Unlock()
				return true
			}
		}
		// A report or trip start accepted during projection can change
		// which pass of the shape is closest to the vehicle's last place.
		if locator != t.locator || (locator != nil && (previous != current || started != t.tripStarted[id])) {
			t.mu.Unlock()
			continue
		}
		t.update(loc, place)
		t.mu.Unlock()
		return true
	}
}

// MarkTripStarted records that vehicleID has just started a trip, so its next
// report, the trip's first, is placed from the start of the trip's shape.
// Ending a trip removes the vehicle, so that report would otherwise find no
// place to start from however short the layover, and on a loop or an
// out-and-back the nearest pass at the terminal is the one that ends there.
func (t *Tracker) MarkTripStarted(vehicleID string, serverTripID int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if serverTripID > 0 {
		if _, ended := t.removedTrips[serverTripID]; ended {
			return
		}
		if _, reported := t.reportedTrips[serverTripID]; reported {
			return
		}
		if ts, ok := t.tripStarted[vehicleID]; ok && ts.serverTripID > serverTripID {
			return
		}
		if v, ok := t.vehicles[vehicleID]; ok && v.ServerTripID > serverTripID {
			return
		}
	}
	t.tripStarted[vehicleID] = tripStartHint{
		serverTripID: serverTripID,
		at:           t.now(),
	}
}

// hint is where to project loc from, with t.mu held: the vehicle's last place
// on this same trip instance, or 0, the start of the shape, when the vehicle
// has just started a trip, or has moved on to a new trip or to the same trip
// on another service date. It is nil, no hint, when the vehicle has no recent
// place: a vehicle seeded at startup or back from going stale may be anywhere
// along its trip, and assuming the start would put one on the return leg of
// an out-and-back on the outbound pass beside it.
func (t *Tracker) hint(loc *model.LocationReport) *float64 {
	// Checked here as well as by cleanup, which runs only once every maxAge.
	if ts, ok := t.tripStarted[loc.VehicleID]; ok && ts.at.After(t.now().Add(-t.maxAge)) &&
		(loc.ServerTripID == 0 || ts.serverTripID == 0 || ts.serverTripID == loc.ServerTripID) {
		start := 0.0
		return &start
	}
	prev, ok := t.vehicles[loc.VehicleID]
	if !ok || !prev.UpdatedAt.After(t.now().Add(-t.maxAge)) {
		return nil
	}
	if (prev.ServerTripID > 0 && loc.ServerTripID > 0 && prev.ServerTripID != loc.ServerTripID) ||
		prev.TripID != loc.TripID || prev.StartDate != loc.StartDate {
		start := 0.0
		return &start
	}
	return prev.AlongShape
}

// copyOf is a pointer to a copy of what p points to, and nil for nil. What
// comes into the tracker and what goes out of it shares no memory with what
// the tracker holds.
func copyOf[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// update is Update with t.mu already held, recording place as the vehicle's
// place on its trip.
func (t *Tracker) update(loc *model.LocationReport, place tripPlace) {
	t.seen[loc.VehicleID] = struct{}{}
	if loc.ServerTripID > 0 {
		t.reportedTrips[loc.ServerTripID] = t.now()
	}
	if ts, ok := t.tripStarted[loc.VehicleID]; ok && (ts.serverTripID == loc.ServerTripID || ts.serverTripID == 0 || loc.ServerTripID == 0) {
		delete(t.tripStarted, loc.VehicleID)
	}

	bearing, speed, accuracy := copyOf(loc.Bearing), copyOf(loc.Speed), copyOf(loc.Accuracy)

	var occupancy string
	if loc.OccupancyStatus != nil {
		occupancy = *loc.OccupancyStatus
	}

	var startTime, startTimeDate string
	var frequencyBased bool
	if t.locator != nil {
		startTime, startTimeDate, frequencyBased = t.locator.run(loc)
	}

	// A report seeded at startup was received before the restart, and the
	// vehicle stays in the feed a staleness threshold from then, not from now.
	received := t.now()
	if !loc.ReceivedAt.IsZero() && loc.ReceivedAt.Before(received) {
		received = loc.ReceivedAt
	}

	t.vehicles[loc.VehicleID] = &VehicleState{
		VehicleID:    loc.VehicleID,
		VehicleLabel: loc.VehicleLabel,
		TripID:       loc.TripID,
		RouteID:      loc.RouteID,
		StartDate:    loc.StartDate,
		Latitude:     loc.Latitude,
		Longitude:    loc.Longitude,
		Bearing:      bearing,
		Speed:        speed,
		Accuracy:     accuracy,
		Timestamp:    loc.Timestamp,
		UpdatedAt:    received,
		ServerTripID: loc.ServerTripID,
		StopID:       place.stopID,
		StopSequence: place.stopSequence,
		StoppedAt:    place.stoppedAt,
		// Looked up here rather than carried in place: a vehicle seeded at
		// startup is not placed, but the feed still has to name its trip
		// right.
		StartTime:         startTime,
		FrequencyBased:    frequencyBased,
		StartTimeDate:     startTimeDate,
		ScheduleDeviation: place.deviation,
		ScheduledDate:     place.scheduledDate,
		ScheduledArrival:  place.scheduledArrival,
		AlongShape:        place.alongShape,
		PredictedArrivals: place.arrivals,
		// Not carried over from the vehicle's previous report: a driver app
		// is to send it with every report while the driver has one set, so a
		// report without it means the driver has cleared it.
		OccupancyStatus: occupancy,
	}
}

// Remove drops a vehicle's latest position, so it leaves the feed now rather
// than when it goes stale. Used when an admin deactivates the vehicle.
func (t *Tracker) Remove(vehicleID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.vehicles, vehicleID)
	delete(t.tripStarted, vehicleID)
	t.removedAt[vehicleID] = t.now()
}

// RemoveTrip drops a vehicle's latest position only if it belongs to
// serverTripID, and records a per-trip removal fence so delayed reports for
// that ended trip cannot publish without blocking a subsequent trip on the same
// vehicle.
func (t *Tracker) RemoveTrip(vehicleID string, serverTripID int64) {
	if serverTripID <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.removedTrips[serverTripID] = t.now()
	if v, ok := t.vehicles[vehicleID]; ok && (v.ServerTripID == serverTripID || v.ServerTripID == 0) {
		delete(t.vehicles, vehicleID)
	}
	if ts, ok := t.tripStarted[vehicleID]; ok && ts.serverTripID == serverTripID {
		delete(t.tripStarted, vehicleID)
	}
}

// ActiveVehicles returns vehicles that have reported within the staleness threshold.
func (t *Tracker) ActiveVehicles() []*VehicleState {
	t.mu.RLock()
	defer t.mu.RUnlock()
	now := t.now()
	cutoff := now.Add(-t.maxAge)
	var active []*VehicleState
	for _, v := range t.vehicles {
		if v.UpdatedAt.After(cutoff) {
			copy := *v
			copy.Bearing = copyOf(v.Bearing)
			copy.Speed = copyOf(v.Speed)
			copy.Accuracy = copyOf(v.Accuracy)
			copy.ScheduleDeviation = copyOf(v.ScheduleDeviation)
			copy.ScheduledArrival = copyOf(v.ScheduledArrival)
			copy.AlongShape = copyOf(v.AlongShape)
			copy.PredictedArrivals = arrivalsAfterQuiet(v.PredictedArrivals, time.Unix(v.Timestamp, 0), now.Sub(v.UpdatedAt), v.StoppedAt)
			active = append(active, &copy)
		}
	}
	return active
}

// VehicleOnTrip returns the freshest vehicle reporting tripID within the
// staleness threshold, if any. It is how the rider engine learns that the
// agency's own driver half already speaks for a trip.
func (t *Tracker) VehicleOnTrip(tripID string) (VehicleState, bool) {
	v, count := t.scanTrip(tripID, "", true)
	return v, count > 0
}

// OnlyVehicleOnTrip is VehicleOnTrip when exactly one vehicle reports tripID
// within the staleness threshold. On a route run from frequencies.txt several
// vehicles run one trip_id at once, and nothing says which of them a rider is
// on, so with two or more it reports false.
func (t *Tracker) OnlyVehicleOnTrip(tripID string) (VehicleState, bool) {
	v, count := t.scanTrip(tripID, "", true)
	if count != 1 {
		return VehicleState{}, false
	}
	return v, true
}

// ResolveTrip returns the freshest active vehicle running tripID on startDate
// and how many active vehicles match it. Exact service-date matches take
// precedence over undated vehicles; vehicles running another service date are
// ignored. When startDate is empty, only undated vehicles match.
func (t *Tracker) ResolveTrip(tripID, startDate string) (VehicleState, int) {
	return t.scanTrip(tripID, startDate, false)
}

func (t *Tracker) scanTrip(tripID, startDate string, anyDate bool) (VehicleState, int) {
	if tripID == "" {
		return VehicleState{}, 0
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	cutoff := t.now().Add(-t.maxAge)
	var exact, undated *VehicleState
	exactCount, undatedCount := 0, 0
	for _, v := range t.vehicles {
		if v.TripID != tripID || !v.UpdatedAt.After(cutoff) {
			continue
		}
		if anyDate {
			exactCount++
			if exact == nil || v.Timestamp > exact.Timestamp {
				exact = v
			}
			continue
		}
		switch v.ServiceDate() {
		case startDate:
			exactCount++
			if exact == nil || v.Timestamp > exact.Timestamp {
				exact = v
			}
		case "":
			if startDate != "" {
				undatedCount++
				if undated == nil || v.Timestamp > undated.Timestamp {
					undated = v
				}
			}
		}
	}
	if exactCount > 0 {
		// Update replaces the whole entry rather than mutating it, so the
		// copy's pointer fields stay valid.
		return *exact, exactCount
	}
	if undatedCount > 0 {
		return *undated, undatedCount
	}
	return VehicleState{}, 0
}

// TrackerStatus holds aggregate statistics about tracked vehicles.
type TrackerStatus struct {
	ActiveVehicles       int
	TotalVehiclesTracked int
	LastUpdate           *time.Time
}

// Status returns aggregate statistics with a single lock acquisition.
func (t *Tracker) Status() TrackerStatus {
	t.mu.RLock()
	defer t.mu.RUnlock()
	cutoff := t.now().Add(-t.maxAge)
	var s TrackerStatus
	s.TotalVehiclesTracked = len(t.seen)
	var latest time.Time
	for _, v := range t.vehicles {
		if v.UpdatedAt.After(cutoff) {
			s.ActiveVehicles++
		}
		if v.UpdatedAt.After(latest) {
			latest = v.UpdatedAt
		}
	}
	if !latest.IsZero() {
		s.LastUpdate = &latest
	}
	return s
}

// cleanup removes old entries from the tracker to prevent unbounded memory growth.
func (t *Tracker) cleanup() {
	t.mu.Lock()
	defer t.mu.Unlock()
	cutoff := t.now().Add(-t.maxAge)
	for id, v := range t.vehicles {
		if v.UpdatedAt.Before(cutoff) {
			delete(t.vehicles, id)
		}
	}
	// No report takes the staleness window to authorize and save, so an older
	// removal can no longer race one.
	for id, at := range t.removedAt {
		if at.Before(cutoff) {
			delete(t.removedAt, id)
		}
	}
	for id, at := range t.removedTrips {
		if at.Before(cutoff) {
			delete(t.removedTrips, id)
		}
	}
	for id, at := range t.reportedTrips {
		if at.Before(cutoff) {
			delete(t.reportedTrips, id)
		}
	}
	for id, ts := range t.tripStarted {
		if ts.at.Before(cutoff) {
			delete(t.tripStarted, id)
		}
	}
}
