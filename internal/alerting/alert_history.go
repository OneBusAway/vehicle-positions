package alerting

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// AlertHistoryStore is where the alert recorder keeps each alert's row in
// alert_history.
type AlertHistoryStore interface {
	// RaiseAlert opens a's row and returns its id. An alert that already has
	// an open row keeps it, and the time it was raised.
	RaiseAlert(ctx context.Context, a AlertEntry) (int64, error)
	// ClearAlert records that the alert of row id cleared at at.
	ClearAlert(ctx context.Context, id int64, at time.Time) error
	// ClearAlertsLeftOpen records every open alert but the rows in keep as
	// cleared at at, and returns how many it cleared.
	ClearAlertsLeftOpen(ctx context.Context, keep []int64, at time.Time) (int64, error)
}

// ClearedAlertLister reads the cleared alerts the Alerts page lists.
type ClearedAlertLister interface {
	// ListClearedAlerts lists the cleared alerts of kind, or of every kind
	// for "", on exactly the route routeID, or on every route for "", matching
	// q (when non-empty) case-insensitively by substring on vehicle ID or
	// label, trip ID, GTFS trip ID, and route ID, newest cleared first.
	ListClearedAlerts(ctx context.Context, kind, routeID, q string, limit, offset int) ([]ClearedAlert, error)
}

// ClearedAlert is one alert that has cleared, as alert_history has it.
type ClearedAlert struct {
	ID           int64
	Kind         string
	VehicleID    string
	VehicleLabel string
	// TripID is the trip running, or for a not-started alert the vehicle's
	// last. GtfsTripID and RouteID are the trip not started for that kind,
	// the trip running for the others.
	TripID     int64
	GtfsTripID string
	RouteID    string
	RaisedAt   time.Time
	ClearedAt  time.Time
}

// AlertRecorder records each alert in alert_history when it is raised and
// when it clears, whether or not the webhook is on. Like the webhook, it works
// the alerts out every interval and compares them with the ones it has open,
// and a check that fails changes nothing. An alert is raised at its since.
//
// After a restart the watcher has seen nothing yet: it finds a quiet vehicle
// again ALERT_QUIET_AFTER after the start, one not moving once it has had
// ALERT_STOPPED_AFTER of new reports, one bunched once it has been found so
// over ALERT_BUNCHED_AFTER of new reports, and one off route only once it has
// come back near its route and left it. So the alerts the last run left open are
// kept open until settle after the start. One that is listed again by then
// keeps its row, and the others are cleared at the start: each went while the
// server was down, or the watcher cannot see it again, and the start is the
// most the server can say of when.
type AlertRecorder struct {
	store    AlertHistoryStore
	source   AlertSource
	interval time.Duration
	started  time.Time
	settle   time.Duration

	// open is each alert raised and not cleared. failedRaises is each alert
	// whose raise failed and has not gone through since: it may have opened
	// its row all the same. settled is set once the rows the last run left
	// open are dealt with. Only the checking goroutine uses them.
	open         map[alertKey]openAlert
	failedRaises map[alertKey]failedRaise
	settled      bool

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	once   sync.Once
}

// openAlert is the row of an alert raised and not cleared.
type openAlert struct {
	id int64
	// clearFailed is set when a clear of the row failed. It may have
	// committed all the same, so the alert listed again is raised again: that
	// gives back the row if it is still open, and opens a new one if not.
	clearFailed bool
	// goneAt is the check that first found the alert gone, which the row is
	// cleared at, however many checks later a clear goes through.
	goneAt time.Time
}

// failedRaise is an alert whose raise failed, and once it is no longer
// listed, the check that first found it gone.
type failedRaise struct {
	alert  AlertEntry
	goneAt time.Time
}

// StartAlertJobs starts what follows the alerts the watcher works out: the
// recorder, always, and the webhook, which posts them to cfg's URL, when cfg
// is set. Both work the alerts out every timing.Interval, so an alert is
// recorded as raised and cleared when the webhook posts it. stop stops both.
func StartAlertJobs(store AlertHistoryStore, alerts *AlertWatcher, index func() *rider.Index, cfg *AlertWebhookConfig, timing AlertWebhookTiming) (stop func()) {
	recorder := NewAlertRecorder(store, alerts, alerts.watchingSince, alertHistorySettle(alerts.settings), timing.Interval)
	if cfg == nil {
		return recorder.Stop
	}
	var webhookStore AlertWebhookStore
	if ws, ok := store.(AlertWebhookStore); ok {
		webhookStore = ws
	}
	webhook := newAlertWebhookWithStoreAt(*cfg, alerts, alerts.settings, index, timing, webhookStore, alerts.watchingSince)
	alerts.webhook = webhook
	return func() {
		drainCtx, drainCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = webhook.Drain(drainCtx)
		drainCancel()
		webhook.Stop()
		recorder.Stop()
	}
}

// alertHistorySettle is how long after a start the watcher, judging by
// settings, has seen every alert open at the start again: the longest of the
// thresholds, and a minute more for the reports that show it, which come
// about every 10 seconds, and the check that finds it.
func alertHistorySettle(settings AlertSettings) time.Duration {
	return max(settings.QuietAfter, settings.StoppedAfter, settings.OffRouteAfter, settings.BunchedAfter) + time.Minute
}

// NewAlertRecorder starts the recorder: alerts are read from source every
// interval and kept in store. started is when the watcher started. The server
// starts it through StartAlertJobs. The tests that run the recorder against
// the real store start it here, with an interval that never comes, and call
// check themselves.
func NewAlertRecorder(store AlertHistoryStore, source AlertSource, started time.Time, settle, interval time.Duration) *AlertRecorder {
	// A background job outlives any request, so it owns its context.
	ctx, cancel := context.WithCancel(context.Background())
	r := &AlertRecorder{
		store:        store,
		source:       source,
		interval:     interval,
		started:      started,
		settle:       settle,
		open:         make(map[alertKey]openAlert),
		failedRaises: make(map[alertKey]failedRaise),
		ctx:          ctx,
		cancel:       cancel,
	}
	r.wg.Go(r.checkEvery)
	return r
}

// Stop cancels a check in flight and waits for the goroutine to exit. The
// alerts open stay open in alert_history, for the next start to find. Safe to
// call more than once.
func (r *AlertRecorder) Stop() {
	r.once.Do(r.cancel)
	r.wg.Wait()
}

func (r *AlertRecorder) checkEvery() {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			r.Check(time.Now())
		case <-r.ctx.Done():
			return
		}
	}
}

// logFailure logs a read or a write of a check that failed, unless the
// recorder is stopping: Stop cancels a check in flight, and what that cuts
// short is not an error.
func (r *AlertRecorder) logFailure(msg string, args ...any) {
	if r.ctx.Err() == nil {
		slog.Error(msg, args...)
	}
}

// Check works the alerts out at now, records as cleared each alert open that
// is not listed, at the check that first found it gone, and raises each
// listed that is not open, or that is open but whose clear failed. A write
// that fails is tried again at the next check, a raise even when its alert
// has gone by then.
func (r *AlertRecorder) Check(now time.Time) {
	ctx, cancel := context.WithTimeout(r.ctx, r.interval)
	defer cancel()
	alerts, err := r.source.List(ctx, now)
	if err != nil {
		r.logFailure("alert history: list alerts", "error", err)
		return
	}

	current := make(map[alertKey]struct{}, len(alerts))
	for _, a := range alerts {
		current[keyOf(a)] = struct{}{}
	}
	// An alert whose raise failed and that has gone since is raised now, for
	// the clears below to record when it went. The raise gives back the row
	// the failed one opened, or opens one if it opened none.
	for key, f := range r.failedRaises {
		if _, ok := current[key]; ok {
			continue
		}
		if f.goneAt.IsZero() {
			f.goneAt = now
			r.failedRaises[key] = f
		}
		id, err := r.store.RaiseAlert(ctx, f.alert)
		if err != nil {
			r.logFailure("alert history: raise alert", "kind", f.alert.Kind, "trip_id", f.alert.Trip.ID, "error", err)
			continue
		}
		delete(r.failedRaises, key)
		r.open[key] = openAlert{id: id, goneAt: f.goneAt}
	}
	for key, open := range r.open {
		if _, ok := current[key]; ok {
			continue
		}
		if open.goneAt.IsZero() {
			open.goneAt = now
		}
		if err := r.store.ClearAlert(ctx, open.id, open.goneAt); err != nil {
			r.logFailure("alert history: clear alert", "kind", key.kind, "trip_id", key.tripID, "error", err)
			open.clearFailed = true
			r.open[key] = open
			continue
		}
		delete(r.open, key)
	}
	for _, a := range alerts {
		key := keyOf(a)
		if open, ok := r.open[key]; ok && !open.clearFailed {
			continue
		}
		id, err := r.store.RaiseAlert(ctx, a)
		if err != nil {
			r.logFailure("alert history: raise alert", "kind", a.Kind, "trip_id", a.Trip.ID, "error", err)
			r.failedRaises[key] = failedRaise{alert: a}
			continue
		}
		delete(r.failedRaises, key)
		r.open[key] = openAlert{id: id}
	}

	// A raise that failed may have opened its row all the same, so the rows
	// left open wait until every failed raise has gone through.
	if r.settled || len(r.failedRaises) > 0 || now.Before(r.started.Add(r.settle)) {
		return
	}
	// Not nil: an empty keep has to clear every row left open.
	keep := make([]int64, 0, len(r.open))
	for _, open := range r.open {
		keep = append(keep, open.id)
	}
	cleared, err := r.store.ClearAlertsLeftOpen(ctx, keep, r.started)
	if err != nil {
		r.logFailure("alert history: clear the alerts left open", "error", err)
		return
	}
	r.settled = true
	if cleared > 0 {
		slog.Info("alert history: cleared the alerts open before the start that did not come back", "cleared", cleared)
	}
}
