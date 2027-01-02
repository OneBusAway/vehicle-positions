// Package alerting works out the alerts: the vehicles on active trips that
// have gone quiet, are off route, are not moving or are bunched behind the
// vehicle ahead, and the blocks whose next trip has not started. The watcher
// judges them from the reports the server accepts, the recorder keeps each in
// alert_history, and the webhook posts each to ALERT_WEBHOOK_URL.
package alerting

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/config"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// The default thresholds. A vehicle leaves the feed STALENESS_THRESHOLD (5m
// by default) after its last report, so a quiet vehicle is flagged before it
// drops off the map. Going round a blocked street takes a minute or two, so a
// vehicle off its route for five is not doing that. A trip that leaves five
// minutes after it was due is late by the Reports page's default on-time
// window (REPORT_ON_TIME_LATE). A vehicle that closes up on the one ahead
// while that one stands at a stop is passing it, not bunched, and three
// minutes outlasts a stop.
const (
	defaultAlertQuietAfter      = 3 * time.Minute
	defaultAlertStoppedAfter    = 10 * time.Minute
	defaultAlertOffRouteAfter   = 5 * time.Minute
	defaultAlertNotStartedAfter = 5 * time.Minute
	defaultAlertBunchedAfter    = 3 * time.Minute
)

// notStartedLookback is how far back List reads the trips started, to find
// the trip each block was run on last. A day covers any block's day, split
// shifts and trips past midnight included.
const notStartedLookback = 24 * time.Hour

// StoppedRadius is how far, in metres, a vehicle has to get from where it last
// reported to count as having moved. A phone standing still reports positions
// that wander by tens of metres, so a smaller radius would rarely see a vehicle
// as stopped.
const StoppedRadius = 50.0

// positionSpacing and positionHistorySize bound what is kept per vehicle: a
// sample about every positionSpacing and at most positionHistorySize of them,
// however often the vehicle reports. Spacing the samples out lets the history
// reach back minutes rather than over the last few reports, so a stopped
// vehicle whose GPS creeps away from where it stopped is still seen as
// stopped since the oldest sample it is near.
const (
	positionSpacing     = 30 * time.Second
	positionHistorySize = 16
)

// The kinds of alert, as the API names them.
const (
	AlertQuiet      = "quiet"
	AlertNotMoving  = "not_moving"
	AlertOffRoute   = "off_route"
	AlertNotStarted = "not_started"
	AlertBunched    = "bunched"
)

// AlertSettings are the thresholds, read by AlertSettingsFromEnv.
type AlertSettings struct {
	// QuietAfter is how long a vehicle on an active trip may go without a
	// report before it has gone quiet.
	QuietAfter time.Duration
	// StoppedAfter is how long a vehicle on an active trip that is still
	// reporting may stay within StoppedRadius before it is not moving.
	StoppedAfter time.Duration
	// OffRouteDistance is how far, in metres, a report has to put a vehicle
	// from its trip's shape, beyond the fix's own accuracy, to count as off
	// route.
	OffRouteDistance float64
	// OffRouteAfter is how long a vehicle on an active trip may keep
	// reporting from off its route before it is off route.
	OffRouteAfter time.Duration
	// NotStartedAfter is how long after it was due to leave the next trip of
	// a block may go unstarted before the vehicle working the block is late
	// to start it.
	NotStartedAfter time.Duration
	// BunchedAfter is how long a vehicle may run bunched behind the vehicle
	// ahead of it, counted over their reports, before it is bunched.
	BunchedAfter time.Duration
}

// AlertSettingsFromEnv reads the thresholds from ALERT_QUIET_AFTER,
// ALERT_STOPPED_AFTER, ALERT_OFF_ROUTE_DISTANCE, ALERT_OFF_ROUTE_AFTER,
// ALERT_NOT_STARTED_AFTER and ALERT_BUNCHED_AFTER. The
// off-route distance defaults to maxShapeDistance, RIDER_MAX_SHAPE_DISTANCE,
// which is where the driver apps already tell the driver they are off route.
func AlertSettingsFromEnv(maxShapeDistance float64) AlertSettings {
	return AlertSettings{
		QuietAfter:       config.EnvPositiveDurationOrDefault("ALERT_QUIET_AFTER", defaultAlertQuietAfter),
		StoppedAfter:     config.EnvPositiveDurationOrDefault("ALERT_STOPPED_AFTER", defaultAlertStoppedAfter),
		OffRouteDistance: config.EnvPositiveFloatOrDefault("ALERT_OFF_ROUTE_DISTANCE", maxShapeDistance),
		OffRouteAfter:    config.EnvPositiveDurationOrDefault("ALERT_OFF_ROUTE_AFTER", defaultAlertOffRouteAfter),
		NotStartedAfter:  config.EnvPositiveDurationOrDefault("ALERT_NOT_STARTED_AFTER", defaultAlertNotStartedAfter),
		BunchedAfter:     config.EnvPositiveDurationOrDefault("ALERT_BUNCHED_AFTER", defaultAlertBunchedAfter),
	}
}

// DefaultAlertSettings are the thresholds AlertSettingsFromEnv gives when no
// ALERT_ variable is set, with the off-route distance at maxShapeDistance.
// The server never calls it: the tests of the alerts and of the pages that
// show them start from it, so an ALERT_ variable exported in the shell that
// runs them changes nothing they check.
func DefaultAlertSettings(maxShapeDistance float64) AlertSettings {
	return AlertSettings{
		QuietAfter:       defaultAlertQuietAfter,
		StoppedAfter:     defaultAlertStoppedAfter,
		OffRouteDistance: maxShapeDistance,
		OffRouteAfter:    defaultAlertOffRouteAfter,
		NotStartedAfter:  defaultAlertNotStartedAfter,
		BunchedAfter:     defaultAlertBunchedAfter,
	}
}

// AlertEntry is one alert: a vehicle on an active trip that has gone quiet, is
// off route, is not moving or is bunched behind the vehicle ahead of it, or a
// vehicle working a block that has not started the block's next trip, since
// when, and the trip.
type AlertEntry struct {
	Kind string `json:"kind"`
	// Since is the vehicle's last report for a quiet alert, its first report
	// off route for an off-route one, when it came within StoppedRadius of
	// where it is now for a not-moving one, when the next trip was due to
	// leave for a not-started one, and when it was first found bunched for a
	// bunched one.
	Since           time.Time `json:"since"`
	DurationSeconds int64     `json:"duration_seconds"`
	// Trip is the trip running, or for a not-started alert the trip the
	// vehicle ran last.
	Trip model.TripSummary `json:"trip"`
	// NextTrip is the trip a not-started alert is about, nil for the others.
	NextTrip *AlertNextTrip `json:"next_trip,omitempty"`
	// Ahead is the vehicle a bunched alert's vehicle is running behind, nil
	// for the others.
	Ahead *AlertAhead `json:"ahead,omitempty"`
}

// AlertNextTrip is the scheduled trip a vehicle working a block has not
// started.
type AlertNextTrip struct {
	GtfsTripID string `json:"gtfs_trip_id"`
	RouteID    string `json:"route_id"`
	BlockID    string `json:"block_id"`
}

// AlertAhead is the vehicle ahead of a bunched vehicle, as of the latest
// reports, with how far behind it the bunched vehicle is running and the
// scheduled gap at the stop it is at or heading to, both in whole seconds.
type AlertAhead struct {
	VehicleID     string `json:"vehicle_id"`
	VehicleLabel  string `json:"vehicle_label"`
	SpacingS      int    `json:"spacing_s"`
	ScheduledGapS int    `json:"scheduled_gap_s"`
}

// positionSample is one accepted report: when the server accepted it and
// where it put the vehicle.
type positionSample struct {
	at  time.Time
	pos rider.LatLon
}

// routeState is what a vehicle's reports have said about where it is against
// its trip's shape.
type routeState struct {
	// tripStart is when the trip whose route the vehicle has joined started:
	// a report near the shape sets it, and zero means none has yet. Until then
	// the vehicle is still on its way to the route, from a depot or a layover
	// spot beside it, and a report away from the shape is not off route. The
	// start tells one run of a GTFS trip from the next, so a vehicle on a
	// headway route, which starts the same trip_id over and over, joins each
	// run's route anew.
	tripStart time.Time
	// offSince and offLast are the first and the latest report off the shape
	// since the last one near it, both zero when there is none.
	offSince, offLast time.Time
	// newest is when the latest report that could tell where the vehicle is
	// came. One older than it lost a race with a later report, or came late
	// from the run before, and changes nothing.
	newest time.Time
}

// shapeSide is where a report puts its vehicle against the off-route distance.
type shapeSide int

const (
	// sideUnknown is a report that cannot tell: its trip has no shape to judge
	// against, or the fix is too coarse to say which side it is on.
	sideUnknown shapeSide = iota
	sideNear
	sideOff
)

// AlertWatcher keeps what the alerts need that the tracker does not: when each
// vehicle last reported, where it has been lately, and how long it has been off
// its route. The tracker keeps only a vehicle's latest position, and forgets
// the vehicle STALENESS_THRESHOLD after its last report, so it can tell neither
// whether a vehicle has moved nor how long one has been quiet.
type AlertWatcher struct {
	trips    model.TripLister
	settings AlertSettings
	// watchingSince is when the watcher started. It has seen no report from
	// before then, so it counts a quiet vehicle from then at the earliest.
	watchingSince time.Time

	mu sync.Mutex
	// history holds each vehicle's samples, oldest first. A vehicle with no
	// active trip loses its history the next time alerts are worked out.
	history map[string][]positionSample
	// routes holds each vehicle's routeState for its latest trip. A vehicle
	// with no active trip loses it with its history.
	routes map[string]routeState
	// schedule is where the trips' shapes and blocks come from, nil until
	// WatchRoutes.
	schedule func() *rider.Index
	// started lists the trips started lately, nil until WatchBlocks.
	started TripsStartedBetweenLister
	// vehicles is where the vehicles' places on their trips come from, the
	// tracker's, nil until WatchBunching.
	vehicles func() []*tracking.VehicleState
	// bunched holds each vehicle found bunched at every look since its spell
	// began, as of the latest look. A vehicle not found bunched at a look
	// loses it.
	bunched map[string]bunchedSpell
	// stops lays out the scheduled gap at the stops the bunched alert judges
	// vehicles at.
	stops stopSchedules
	// webhook posts the alerts to ALERT_WEBHOOK_URL, for the Alerts page to
	// show how its posts went. It is nil when the setting is unset, and set
	// once by StartAlertJobs before any request comes.
	webhook *alertWebhook
}

// WakeWebhook signals the alert webhook worker to check for pending or
// retried outbox posts immediately without waiting for its next interval.
func (w *AlertWatcher) WakeWebhook() {
	if w.webhook != nil {
		w.webhook.Wake()
	}
}

// WebhookInSettleWindow reports whether the webhook is still in its post-start
// settle window and may not yet know which open alerts are still active.
func (w *AlertWatcher) WebhookInSettleWindow(now time.Time) bool {
	if w == nil || w.webhook == nil {
		return false
	}
	return w.webhook.inSettleWindow(now)
}

// KnowsAlertHistoryOpen reports whether the webhook currently tracks alertHistoryID
// as an open alert.
func (w *AlertWatcher) KnowsAlertHistoryOpen(id int64) bool {
	if w == nil || w.webhook == nil {
		return false
	}
	return w.webhook.knowsAlertHistoryOpen(id)
}

// WebhookAllowsKind reports whether kind is selected for webhook delivery.
func (w *AlertWatcher) WebhookAllowsKind(kind string) bool {
	if w == nil || w.webhook == nil {
		return false
	}
	return w.webhook.allowsKind(kind)
}

// NewAlertWatcher makes a watcher that reads the active trips from trips.
func NewAlertWatcher(trips model.TripLister, settings AlertSettings) *AlertWatcher {
	return &AlertWatcher{
		trips:         trips,
		settings:      settings,
		watchingSince: time.Now(),
		history:       make(map[string][]positionSample),
		routes:        make(map[string]routeState),
	}
}

// SetWatchingSince makes the watcher count a quiet vehicle from since at the
// earliest, as though it had started then. The server never calls it: a
// watcher starts when it is made. It lets a test whose trips start at a time
// it chose give the watcher a start to match.
func (w *AlertWatcher) SetWatchingSince(since time.Time) { w.watchingSince = since }

// Settings are the thresholds the watcher judges by. The pages that word an
// alert, or say what the thresholds are, read them.
func (w *AlertWatcher) Settings() AlertSettings { return w.settings }

// WebhookStatus is how the posts to ALERT_WEBHOOK_URL have gone, for the
// Alerts page, read in one go under the webhook's lock so the page never
// shows a post half way through being settled. It is nil when the setting is
// unset.
func (w *AlertWatcher) WebhookStatus() *AlertWebhookStatus {
	if w == nil || w.webhook == nil {
		return nil
	}
	status := w.webhook.status()
	return &status
}

// WebhookStats returns a snapshot of alert webhook delivery counters and
// pending outbox rows for Prometheus metrics. It is nil when the webhook is unset.
func (w *AlertWatcher) WebhookStats(ctx context.Context) *AlertWebhookStats {
	if w == nil || w.webhook == nil {
		return nil
	}
	stats := w.webhook.stats(ctx)
	return &stats
}

// SendTestWebhook sends a single test post to ALERT_WEBHOOK_URL without
// recording history, outbox rows, counters, or last-post status.
func (w *AlertWatcher) SendTestWebhook() WebhookTestResult {
	if w == nil || w.webhook == nil {
		return WebhookTestResult{Status: 0, Plain: "The webhook URL is not set"}
	}
	return w.webhook.sendTest()
}

// WatchRoutes makes the watcher judge each report against its trip's shape in
// the schedule index returns, which the off-route alert needs. Until then no
// vehicle is off route.
func (w *AlertWatcher) WatchRoutes(index func() *rider.Index) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.schedule = index
}

// TripsStartedBetweenLister lists the trips started in a window. The
// not-started alert reads the trips started lately from it, to see which
// vehicle is working each block.
type TripsStartedBetweenLister interface {
	ListTripsStartedBetween(ctx context.Context, from, to time.Time) ([]model.TripSummary, error)
}

// WatchBlocks makes the watcher look for blocks whose next trip has not
// started, reading the trips started lately from started. Until then it does
// not.
func (w *AlertWatcher) WatchBlocks(started TripsStartedBetweenLister) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = started
}

// WatchBunching makes the watcher look for vehicles bunched behind the one
// ahead of them, from where vehicles, the tracker's, places each vehicle on
// its trip and the schedule WatchRoutes gives. Until then it does not.
func (w *AlertWatcher) WatchBunching(vehicles func() []*tracking.VehicleState) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.vehicles = vehicles
}

// bunchedSpell is a vehicle on its trip tripID found bunched at every look
// since since, the time of the first, as of its latest look.
type bunchedSpell struct {
	tripID int64
	since  time.Time
	latest vehicleSpacing
}

// Report adds a report the server accepted at at to what the alerts know of
// its vehicle.
func (w *AlertWatcher) Report(loc *model.LocationReport, at time.Time) {
	w.record(loc.VehicleID, rider.LatLon{Lat: loc.Latitude, Lon: loc.Longitude}, at)
	w.recordRoute(loc, at)
}

// record adds a report the server accepted at at to its vehicle's history. The
// newest sample is always the latest report, and it stays in the history once
// it is positionSpacing newer than the sample before it, so the history holds
// a sample about every positionSpacing. A report older than the newest sample,
// one that lost a race with a later report from the same vehicle, is dropped.
func (w *AlertWatcher) record(vehicleID string, pos rider.LatLon, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()

	sample := positionSample{at: at, pos: pos}
	samples := w.history[vehicleID]
	n := len(samples)
	switch {
	case n > 0 && at.Before(samples[n-1].at):
		return
	case n >= 2 && at.Sub(samples[n-2].at) < positionSpacing:
		samples[n-1] = sample
		return
	case n == positionHistorySize:
		samples = makeRoom(samples, sample)
	}
	w.history[vehicleID] = append(samples, sample)
}

// makeRoom drops one sample from a full history before next is added. It drops
// the oldest, unless next is within StoppedRadius of every sample: the vehicle
// has then not moved since the oldest, which is the start of its stop, so the
// second oldest goes instead and the stop keeps its true length.
func makeRoom(samples []positionSample, next positionSample) []positionSample {
	drop := 0
	if allWithin(samples, next.pos) {
		drop = 1
	}
	return append(samples[:drop], samples[drop+1:]...)
}

func allWithin(samples []positionSample, pos rider.LatLon) bool {
	for _, s := range samples {
		if rider.Distance(s.pos, pos) >= StoppedRadius {
			return false
		}
	}
	return true
}

// stillSince is when the vehicle came within StoppedRadius of its newest sample
// and stayed there: the oldest of the samples that, counting back from the
// newest, are all within StoppedRadius of it. samples must not be empty.
func stillSince(samples []positionSample) time.Time {
	newest := samples[len(samples)-1].pos
	i := len(samples) - 1
	for i > 0 && rider.Distance(samples[i-1].pos, newest) < StoppedRadius {
		i--
	}
	return samples[i].at
}

// recordRoute updates the vehicle's routeState with a report accepted at at. A
// report that cannot tell changes nothing, and nor does one older than the
// newest that could, as in record. A report near the shape starts the state
// over for its own trip, so a vehicle that ends one trip off its route and
// starts the next carries none of it over.
func (w *AlertWatcher) recordRoute(loc *model.LocationReport, at time.Time) {
	w.mu.Lock()
	schedule := w.schedule
	w.mu.Unlock()
	// Judged outside the lock: the projection is a pass over every segment of
	// the shape.
	side := judgeReport(schedule, loc, w.settings.OffRouteDistance)
	if side == sideUnknown {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	state := w.routes[loc.VehicleID]
	if at.Before(state.newest) {
		return
	}
	switch {
	case side == sideNear:
		state = routeState{tripStart: loc.TripStartedAt}
	case state.offSince.IsZero():
		state.offSince, state.offLast = at, at
	default:
		state.offLast = at
	}
	state.newest = at
	w.routes[loc.VehicleID] = state
}

// judgeReport is where loc puts its vehicle against limit, measured from the
// shape of the trip it names, found as tracking.TripLocator finds it. It cannot tell
// when no schedule is loaded, the report names no trip or one the schedule
// lacks, or the trip's shape was drawn through its stops, which cuts every
// corner between them.
func judgeReport(schedule func() *rider.Index, loc *model.LocationReport, limit float64) shapeSide {
	if schedule == nil {
		return sideUnknown
	}
	ix := schedule()
	if ix == nil {
		return sideUnknown
	}
	trip, ok := ix.Trip(loc.TripID)
	if !ok || trip.ShapeFromStops {
		return sideUnknown
	}
	// With no hint the nearest pass of a loop or an out-and-back counts: how
	// far a vehicle is from its route does not depend on which pass it is on.
	proj := trip.Shape.Project(rider.LatLon{Lat: loc.Latitude, Lon: loc.Longitude}, nil)
	accuracy := 0.0
	if loc.Accuracy != nil {
		accuracy = *loc.Accuracy
	}
	return judgeDistance(proj.DistanceToShape, accuracy, limit)
}

// judgeDistance is where a fix distance metres from the shape puts its vehicle
// against limit. A fix counts only when its accuracy circle lies wholly on one
// side: beyond limit plus its accuracy it is off, as the rider engine and the
// driver apps judge it, and within limit less its accuracy it is near. One in
// between says nothing, so a poor fix neither raises the alert nor clears it.
func judgeDistance(distance, accuracy, limit float64) shapeSide {
	accuracy = math.Max(accuracy, 0)
	switch {
	case distance > limit+accuracy:
		return sideOff
	case distance+accuracy <= limit:
		return sideNear
	}
	return sideUnknown
}

// alerts works out the alerts at now for active, which must be every active
// trip, longest-running first. It also drops what it keeps of every vehicle
// with no active trip, so a trip that has ended leaves nothing behind.
func (w *AlertWatcher) alerts(active []model.TripSummary, now time.Time) []AlertEntry {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lookForBunching(active, now)

	onTrip := make(map[string]struct{}, len(active))
	alerts := make([]AlertEntry, 0)
	for _, trip := range active {
		onTrip[trip.VehicleID] = struct{}{}
		if alert, ok := w.alertFor(trip, now); ok {
			alerts = append(alerts, alert)
		}
	}
	for vehicleID := range w.history {
		if _, ok := onTrip[vehicleID]; !ok {
			delete(w.history, vehicleID)
		}
	}
	for vehicleID := range w.routes {
		if _, ok := onTrip[vehicleID]; !ok {
			delete(w.routes, vehicleID)
		}
	}

	sortAlerts(alerts)
	return alerts
}

// lookForBunching takes a look at which vehicles on active are bunched at
// now, with w.mu held. A spell goes on while every look finds its vehicle
// bunched, behind whichever vehicle is ahead, and starts again when the
// vehicle moves on to another trip. A vehicle not found bunched, its trip
// ended or not judged at all, loses its spell. The tracker is read under
// w.mu, a copy of a few hundred vehicles, so two looks at once cannot leave
// the spells as the older of them found them.
func (w *AlertWatcher) lookForBunching(active []model.TripSummary, now time.Time) {
	var found map[string]vehicleSpacing
	if w.vehicles != nil && w.schedule != nil {
		found = w.stops.bunched(w.schedule(), active, w.vehicles(), now, w.settings.QuietAfter)
	}
	spells := make(map[string]bunchedSpell, len(found))
	for vehicleID, spacing := range found {
		spell, ok := w.bunched[vehicleID]
		if !ok || spell.tripID != spacing.tripID {
			spell = bunchedSpell{tripID: spacing.tripID, since: spacing.at}
		}
		spell.latest = spacing
		spells[vehicleID] = spell
	}
	w.bunched = spells
}

// sortAlerts puts alerts longest-running first.
func sortAlerts(alerts []AlertEntry) {
	sort.Slice(alerts, func(i, j int) bool {
		if !alerts[i].Since.Equal(alerts[j].Since) {
			return alerts[i].Since.Before(alerts[j].Since)
		}
		return alerts[i].Trip.VehicleID < alerts[j].Trip.VehicleID
	})
}

// alertFor is the alert for one active trip at now, if it has one. A vehicle
// that is quiet is not also checked for its route or for moving: with no
// report to go on, the last position says nothing about now. Off route comes
// before not moving, so a vehicle standing still away from its route keeps
// the one alert rather than changing kind when it has stood long enough.
// Bunched comes last: a vehicle that is quiet, off route or not moving has
// that to see to first.
func (w *AlertWatcher) alertFor(trip model.TripSummary, now time.Time) (AlertEntry, bool) {
	samples := w.history[trip.VehicleID]
	// Samples from before the trip started belong to the vehicle's last trip.
	first := sort.Search(len(samples), func(i int) bool { return !samples[i].at.Before(trip.StartTime) })
	onTrip := samples[first:]

	// With no report on this trip yet, the vehicle is quiet from the trip's
	// start, or from when the watcher started if that is later.
	heard := trip.StartTime
	if w.watchingSince.After(heard) {
		heard = w.watchingSince
	}
	if n := len(onTrip); n > 0 && onTrip[n-1].at.After(heard) {
		heard = onTrip[n-1].at
	}
	if now.Sub(heard) > w.settings.QuietAfter {
		return newAlert(AlertQuiet, heard, trip, now), true
	}

	// Only a vehicle that has joined this trip's route can be off it: a state
	// joined on its last trip, or not joined at all, says nothing about this
	// one. As for a stop, only reported time counts.
	state := w.routes[trip.VehicleID]
	if state.tripStart.Equal(trip.StartTime) && state.offLast.Sub(state.offSince) > w.settings.OffRouteAfter {
		return newAlert(AlertOffRoute, state.offSince, trip, now), true
	}

	if len(onTrip) == 0 {
		return AlertEntry{}, false
	}
	// The stop is worked out over the whole history and then counted from the
	// trip's start at the earliest. A vehicle that stays put from one trip into
	// the next keeps a sample from the last trip at the head of a full history
	// (makeRoom), and this trip's oldest samples are the ones that make way, so
	// this trip's samples alone would never reach back to its start.
	since := stillSince(samples)
	if since.Before(trip.StartTime) {
		since = trip.StartTime
	}
	// Only reported time counts towards a stop: the vehicle may have moved
	// off in the silence since its latest report.
	if onTrip[len(onTrip)-1].at.Sub(since) >= w.settings.StoppedAfter {
		return newAlert(AlertNotMoving, since, trip, now), true
	}
	return w.bunchedAlert(trip, now)
}

// bunchedAlert is trip's bunched alert at now, once its vehicle's spell has
// lasted BunchedAfter. As for a stop, only reported time counts: the spell
// lasts from its first look to its latest, each timed by the reports it
// was measured from.
func (w *AlertWatcher) bunchedAlert(trip model.TripSummary, now time.Time) (AlertEntry, bool) {
	spell, ok := w.bunched[trip.VehicleID]
	if !ok || spell.latest.at.Sub(spell.since) < w.settings.BunchedAfter {
		return AlertEntry{}, false
	}
	alert := newAlert(AlertBunched, spell.since, trip, now)
	alert.Ahead = &AlertAhead{
		VehicleID:     spell.latest.ahead.VehicleID,
		VehicleLabel:  spell.latest.ahead.VehicleLabel,
		SpacingS:      max(0, int(spell.latest.spacing/time.Second)),
		ScheduledGapS: int(spell.latest.scheduled / time.Second),
	}
	return alert, true
}

func newAlert(kind string, since time.Time, trip model.TripSummary, now time.Time) AlertEntry {
	return AlertEntry{
		Kind:            kind,
		Since:           since.UTC(),
		DurationSeconds: int64(now.Sub(since) / time.Second),
		Trip:            trip,
	}
}

// List works out the alerts at now.
func (w *AlertWatcher) List(ctx context.Context, now time.Time) ([]AlertEntry, error) {
	// Every active trip in one read: idx_trips_one_active_per_vehicle allows
	// at most one per vehicle, so the fleet bounds the list.
	active, err := w.trips.ListTrips(ctx, model.TripFilter{Status: "active", Limit: math.MaxInt32})
	if err != nil {
		return nil, fmt.Errorf("list active trips: %w", err)
	}
	alerts := w.alerts(active, now)

	w.mu.Lock()
	started := w.started
	w.mu.Unlock()
	if started == nil {
		return alerts, nil
	}
	recent, err := started.ListTripsStartedBetween(ctx, now.Add(-notStartedLookback), now)
	if err != nil {
		return nil, fmt.Errorf("list trips started: %w", err)
	}
	alerts = append(alerts, w.notStarted(active, recent, now)...)
	sortAlerts(alerts)
	return alerts, nil
}

// notStarted works out the not-started alerts at now. recent must be every
// trip started over the last notStartedLookback and active every trip
// running. A block is worked by the vehicle that ran its trip latest in the
// schedule, while that is the vehicle's own latest trip and it has nothing
// running. The block's next trip that day is late to start once
// NotStartedAfter has passed since it was due to leave, and stays so until it
// is due to arrive: by then it can no longer run, and with nothing to
// acknowledge an alert by, a block dropped on purpose would otherwise keep
// one all day.
//
// Only a vehicle that has run a trip on a block today can raise one, so in a
// pilot where few vehicles carry the app, the blocks nobody is working stay
// quiet.
func (w *AlertWatcher) notStarted(active, recent []model.TripSummary, now time.Time) []AlertEntry {
	w.mu.Lock()
	schedule := w.schedule
	w.mu.Unlock()
	if schedule == nil {
		return nil
	}
	ix := schedule()
	if ix == nil {
		return nil
	}

	busy := make(map[string]struct{}, len(active))
	for _, trip := range active {
		busy[trip.VehicleID] = struct{}{}
	}
	type blockDay struct{ block, serviceDate string }
	type blockRun struct {
		trip model.TripSummary
		info *rider.TripInfo
	}
	latestOfVehicle := make(map[string]model.TripSummary)
	latestOfBlock := make(map[blockDay]blockRun)
	for _, trip := range recent {
		if latest, ok := latestOfVehicle[trip.VehicleID]; !ok || trip.StartTime.After(latest.StartTime) {
			latestOfVehicle[trip.VehicleID] = trip
		}
		info, ok := ix.Trip(trip.GtfsTripID)
		// A headway trip's runs share one trip_id and leave at no set time.
		if !ok || info.BlockID == "" || info.FrequencyBased {
			continue
		}
		date, scheduled := tracking.RunServiceDate(ix, info, trip.StartTime)
		if !scheduled {
			continue
		}
		key := blockDay{info.BlockID, date}
		// Of two runs of one trip, after an end by mistake, a relief mid-trip
		// or a breakdown, the one started later has the block. Compared on
		// the start rather than relying on recent's order.
		run, ok := latestOfBlock[key]
		if !ok || reporting.Departs(info) > reporting.Departs(run.info) ||
			(reporting.Departs(info) == reporting.Departs(run.info) && trip.StartTime.After(run.trip.StartTime)) {
			latestOfBlock[key] = blockRun{trip, info}
		}
	}

	alerts := make([]AlertEntry, 0)
	var blocks map[string][]*rider.TripInfo
	for key, run := range latestOfBlock {
		vehicleID := run.trip.VehicleID
		if _, ok := busy[vehicleID]; ok || latestOfVehicle[vehicleID].ID != run.trip.ID {
			continue
		}
		if blocks == nil {
			blocks = tripsByBlock(ix)
		}
		next := nextOnBlock(ix, blocks[key.block], key.serviceDate, reporting.Departs(run.info))
		if next == nil {
			continue
		}
		dayStart, err := rider.ServiceDayStart(key.serviceDate, ix.Timezone())
		if err != nil {
			continue
		}
		due := dayStart.Add(reporting.Departs(next))
		if now.Sub(due) > w.settings.NotStartedAfter && now.Before(dayStart.Add(reporting.Arrives(next))) {
			alert := newAlert(AlertNotStarted, due, run.trip, now)
			alert.NextTrip = &AlertNextTrip{GtfsTripID: next.ID, RouteID: next.RouteID, BlockID: next.BlockID}
			alerts = append(alerts, alert)
		}
	}
	return alerts
}

// tripsByBlock is the schedule's trips by block_id.
func tripsByBlock(ix *rider.Index) map[string][]*rider.TripInfo {
	blocks := make(map[string][]*rider.TripInfo)
	for _, id := range ix.TripIDs() {
		if trip, ok := ix.Trip(id); ok {
			blocks[trip.BlockID] = append(blocks[trip.BlockID], trip)
		}
	}
	return blocks
}

// nextOnBlock is the trip of block that runs on serviceDate and leaves first
// after after, nil when there is none or it is a headway trip, which leaves at
// no set time.
func nextOnBlock(ix *rider.Index, block []*rider.TripInfo, serviceDate string, after time.Duration) *rider.TripInfo {
	var next *rider.TripInfo
	for _, trip := range block {
		if reporting.Departs(trip) > after && ix.ActiveOn(trip, serviceDate) && (next == nil || reporting.Departs(trip) < reporting.Departs(next)) {
			next = trip
		}
	}
	if next != nil && next.FrequencyBased {
		return nil
	}
	return next
}
