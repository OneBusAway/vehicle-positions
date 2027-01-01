package alerting

import (
	"context"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// Most of the alerts' tests are in package alerting_test, so they can use
// alertingtest, which imports this package. These are the parts of the
// package they read that nothing else does.

const (
	// AlertRaised and AlertCleared are the two events the webhook posts.
	AlertRaised  = alertRaised
	AlertCleared = alertCleared
	// NotStartedLookback is how far back the not-started alert reads the
	// trips started.
	NotStartedLookback = notStartedLookback
	// PositionHistorySize is how many samples the watcher keeps of a vehicle.
	PositionHistorySize = positionHistorySize
)

// AlertHistorySettle is alertHistorySettle.
func AlertHistorySettle(settings AlertSettings) time.Duration { return alertHistorySettle(settings) }

// Alerts is alerts: the alerts at now for active, with no trips read.
func (w *AlertWatcher) Alerts(active []model.TripSummary, now time.Time) []AlertEntry {
	return w.alerts(active, now)
}

// NotStarted is notStarted.
func (w *AlertWatcher) NotStarted(active, recent []model.TripSummary, now time.Time) []AlertEntry {
	return w.notStarted(active, recent, now)
}

// SetSettings replaces the thresholds the watcher judges by.
func (w *AlertWatcher) SetSettings(settings AlertSettings) { w.settings = settings }

// History is each vehicle's samples, oldest first.
func (w *AlertWatcher) History() map[string][]positionSample { return w.history }

// At is when the server accepted the sample's report.
func (s positionSample) At() time.Time { return s.at }

// Routes is each vehicle's route state.
func (w *AlertWatcher) Routes() map[string]routeState { return w.routes }

// TripStart is the start of the trip whose route the vehicle joined.
func (s routeState) TripStart() time.Time { return s.tripStart }

// OffSince is when the vehicle's time off its route began, zero when it is
// not off it.
func (s routeState) OffSince() time.Time { return s.offSince }

// SetRouteState has vehicleID joined to the route of the trip that started at
// tripStart, and off it from offSince to offLast.
func (w *AlertWatcher) SetRouteState(vehicleID string, tripStart, offSince, offLast time.Time) {
	w.routes[vehicleID] = routeState{tripStart: tripStart, offSince: offSince, offLast: offLast}
}

// BunchedSpells is each vehicle found bunched at every look since its spell
// began.
func (w *AlertWatcher) BunchedSpells() map[string]bunchedSpell { return w.bunched }

// Cancel cancels the recorder's context, as Stop does before it waits.
func (r *AlertRecorder) Cancel() { r.cancel() }

// AlertWebhook is the webhook.
type AlertWebhook = alertWebhook

// NewAlertWebhook is newAlertWebhook.
func NewAlertWebhook(cfg AlertWebhookConfig, source AlertSource, settings AlertSettings, index func() *rider.Index, timing AlertWebhookTiming) *AlertWebhook {
	return newAlertWebhook(cfg, source, settings, index, timing)
}

// NewAlertWebhookWithStore is newAlertWebhookWithStore.
func NewAlertWebhookWithStore(cfg AlertWebhookConfig, source AlertSource, settings AlertSettings, index func() *rider.Index, timing AlertWebhookTiming, store AlertWebhookStore) *AlertWebhook {
	return newAlertWebhookWithStore(cfg, source, settings, index, timing, store)
}

// WordingWebhook is a webhook that only words events: nothing checks and
// nothing is sent.
func WordingWebhook(cfg AlertWebhookConfig, settings AlertSettings, index func() *rider.Index) *AlertWebhook {
	return &alertWebhook{cfg: cfg, settings: settings, schedule: index}
}

// Check is check, one look at the alerts at now.
func (h *alertWebhook) Check(now time.Time) { h.check(now) }

// Event is event.
func (h *alertWebhook) Event(event string, a AlertEntry) alertWebhookEvent { return h.event(event, a) }

// Enqueue is enqueue.
func (h *alertWebhook) Enqueue(ev alertWebhookEvent) { h.enqueue(ev) }

// Status is status.
func (h *alertWebhook) Status() AlertWebhookStatus { return h.status() }

// Stats is stats.
func (h *alertWebhook) Stats(ctx context.Context) AlertWebhookStats { return h.stats(ctx) }

func (h *alertWebhook) SetHeldCountsForTest(held, fallback int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.heldCount = held
	h.heldFallbackCount = fallback
}

// Payload is what the event posts.
func (ev alertWebhookEvent) Payload() alertWebhookPayload { return ev.payload }

// PostingTo is cfg posting to url, which only AlertWebhookConfigFromEnv
// otherwise sets.
func (c AlertWebhookConfig) PostingTo(url string) AlertWebhookConfig {
	c.url = url
	return c
}
