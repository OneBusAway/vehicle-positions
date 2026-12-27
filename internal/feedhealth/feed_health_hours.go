package feedhealth

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// The hours the Feed health page and GET /api/v1/admin/health list: the last
// day, or with ?days=7 the last week.
const (
	healthDayHours  = 24
	healthWeekHours = 7 * healthDayHours
)

// healthHourSaveTimeout bounds the save of the hours left at shutdown, so a
// database that has gone away cannot hold the server's exit.
const healthHourSaveTimeout = 5 * time.Second

// HealthHour is one hour's counts, keyed by the hour's start: a row of
// feed_health_hours.
type HealthHour struct {
	Hour    time.Time      `json:"hour"`
	Reports ReportOutcomes `json:"reports"`
	Feed    FeedOutcomes   `json:"feed"`
	// Vehicles is how many vehicles had a live report accepted in the hour,
	// each counted once.
	Vehicles int `json:"vehicles"`
}

// HealthHourStore keeps the closed hours.
type HealthHourStore interface {
	ListFeedHealthHours(ctx context.Context, first, last time.Time) ([]HealthHour, error)
	SaveFeedHealthHour(ctx context.Context, hour HealthHour) error
}

func unixHour(t time.Time) int64 { return t.Unix() / 3600 }

func hourStart(hour int64) time.Time { return time.Unix(hour*3600, 0).UTC() }

// hourTally is one hour's counts in memory.
type hourTally struct {
	hour   int64
	counts HealthCounts
	// vehicles counts each vehicle once, from the first live report this
	// server accepted from it in the hour. vehiclesBefore is the count saved
	// by the server before a restart in the hour: the two may name the same
	// vehicles, so the hour has the larger, not the sum.
	vehicles       int
	vehiclesBefore int
}

func (t hourTally) row() HealthHour {
	p := NewHealthPeriod(t.counts)
	return HealthHour{Hour: hourStart(t.hour), Reports: p.Reports, Feed: p.Feed, Vehicles: max(t.vehicles, t.vehiclesBefore)}
}

// CountsOf is the inverse of NewHealthPeriod. The feed's rate-limited fetches
// were added to its invalid ones, so they come back as invalid, which reads
// the same.
func CountsOf(row HealthHour) HealthCounts {
	var c HealthCounts
	r, f := &c[HealthReports], &c[HealthFeed]
	r[outcomeOK], r[outcomeInvalid], r[outcomeDenied] = row.Reports.Accepted, row.Reports.Invalid, row.Reports.Unauthorized
	r[outcomeRateLimited], r[outcomeServerError] = row.Reports.RateLimited, row.Reports.ServerError
	r[outcomeIgnored] = row.Reports.Ignored
	f[outcomeOK], f[outcomeDenied], f[outcomeInvalid], f[outcomeServerError] = row.Feed.Served, row.Feed.Refused, row.Feed.Invalid, row.Feed.ServerError
	return c
}

// tally is hour's tally, closing the hour in progress first when hour is
// later. A time earlier than the hour in progress, from a clock stepped back,
// counts in the hour in progress, so an hour is never opened twice. The
// caller holds h.mu.
func (h *FeedHealth) tally(hour int64) *hourTally {
	if hour > h.hour.hour {
		// Bounded however long the store is away: the oldest hour waiting
		// gives way, as the minute ring's oldest minute does.
		if over := len(h.closed) - healthWeekHours + 1; over > 0 {
			slog.Warn("feed health hours dropped before they were saved", "hours", over, "oldest", hourStart(h.closed[0].hour))
			h.closed = h.closed[over:]
		}
		h.closed = append(h.closed, h.hour)
		h.hour = hourTally{hour: hour}
	}
	return &h.hour
}

// restoreHours attaches the store and carries on the hour in progress
// from its checkpoint. It returns the hour so the writer can retry a
// failed read even after the clock has moved into a later hour.
func (h *FeedHealth) restoreHours(ctx context.Context, store HealthHourStore) (int64, error) {
	h.mu.Lock()
	h.store = store
	current := h.tally(unixHour(h.now())).hour
	h.mu.Unlock()
	return current, h.restoreHour(ctx, store, current)
}

func (h *FeedHealth) restoreHour(ctx context.Context, store HealthHourStore, current int64) error {
	if store == nil {
		return nil
	}

	rows, err := store.ListFeedHealthHours(ctx, hourStart(current), hourStart(current))
	if err != nil {
		return fmt.Errorf("read the feed health hour in progress: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// The hour may have closed while the row was read, and be waiting in
	// closed.
	carryOn := func(t *hourTally) {
		if t.hour == current {
			t.counts.Add(CountsOf(rows[0]))
			t.vehiclesBefore = rows[0].Vehicles
		}
	}
	carryOn(&h.hour)
	for i := range h.closed {
		carryOn(&h.closed[i])
	}
	return nil
}

// saveClosedHours saves the hours that have closed, closing the hour in
// progress first when the clock has left it. Each stays in closed, where
// hourly reads it, until the store has it. An hour the store refuses waits for
// the next call, with the ones after it.
func (h *FeedHealth) saveClosedHours(ctx context.Context) {
	h.saving.Lock()
	defer h.saving.Unlock()
	for {
		h.mu.Lock()
		h.tally(unixHour(h.now()))
		store, waiting := h.store, len(h.closed)
		if store == nil || waiting == 0 {
			h.mu.Unlock()
			return
		}
		t := h.closed[0]
		h.mu.Unlock()

		if err := store.SaveFeedHealthHour(ctx, t.row()); err != nil {
			slog.Error("feed health hour save failed", "error", err, "hour", hourStart(t.hour), "waiting", waiting)
			return
		}
		h.mu.Lock()
		// It gave way to a newer hour if one closed during the save with no
		// room left.
		if len(h.closed) > 0 && h.closed[0].hour == t.hour {
			h.closed = h.closed[1:]
		}
		h.mu.Unlock()
	}
}

// saveHourInProgress saves the live hour so it can be restored after a restart.
// On periodic saves, previous remembers the last successful checkpoint to
// avoid rewriting an unchanged or empty row. Shutdown flushes without it.
func (h *FeedHealth) saveHourInProgress(ctx context.Context, previous *HealthHour) {
	h.saving.Lock()
	defer h.saving.Unlock()
	h.mu.Lock()
	row, store := h.hour.row(), h.store
	h.mu.Unlock()
	if store == nil || (previous != nil && (row == *previous || row == (HealthHour{Hour: row.Hour}))) {
		return
	}
	if err := store.SaveFeedHealthHour(ctx, row); err != nil {
		slog.Error("feed health hour in progress not saved", "error", err, "hour", row.Hour)
		return
	}
	if previous != nil {
		*previous = row
	}
}

// hourly is the last days' hours, oldest first, ending with the hour in
// progress, with every hour listed. The hours still in memory, the one in
// progress and any closed and not saved yet, are read there; the rest from
// the store.
func (h *FeedHealth) hourly(ctx context.Context, days int) ([]HealthHour, error) {
	h.mu.Lock()
	current := h.tally(unixHour(h.now())).hour
	inMemory := make(map[int64]HealthHour, len(h.closed)+1)
	for _, t := range h.closed {
		inMemory[t.hour] = t.row()
	}
	inMemory[current] = h.hour.row()
	store := h.store
	h.mu.Unlock()

	first := current - int64(days*healthDayHours) + 1
	if store != nil {
		rows, err := store.ListFeedHealthHours(ctx, hourStart(first), hourStart(current))
		if err != nil {
			return nil, fmt.Errorf("list feed health hours: %w", err)
		}
		for _, row := range rows {
			if _, ok := inMemory[unixHour(row.Hour)]; !ok {
				inMemory[unixHour(row.Hour)] = row
			}
		}
	}
	hours := make([]HealthHour, 0, current-first+1)
	for hour := first; hour <= current; hour++ {
		row, ok := inMemory[hour]
		if !ok {
			row = HealthHour{Hour: hourStart(hour)}
		}
		hours = append(hours, row)
	}
	return hours, nil
}

// report is the snapshot with the last days' hours.
func (h *FeedHealth) Report(ctx context.Context, days int) FeedHealthResponse {
	resp := h.Snapshot()
	hours, err := h.hourly(ctx, days)
	if err != nil {
		slog.Error("feed health hours unreadable", "error", err)
		resp.HoursError = "the hourly counts could not be read from the database"
		return resp
	}
	resp.Hours = hours
	return resp
}

// ParseHealthDays reads ?days, 1 when it is not given; ok is false for any
// value but 1 and 7.
func ParseHealthDays(r *http.Request) (days int, ok bool) {
	switch r.URL.Query().Get("days") {
	case "", "1":
		return 1, true
	case "7":
		return 7, true
	}
	return 0, false
}

// HealthHourWriter saves closed hours and checkpoints the hour in progress
// every interval. It flushes any remaining counts when it stops.
type HealthHourWriter struct {
	health   *FeedHealth
	interval time.Duration
	// A failed startup read must be retried before replacing the checkpoint.
	restoreStore HealthHourStore
	restoreAt    int64

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	once   sync.Once
}

// StartHealthHours has h keep its hours in store: it carries on the hour in
// progress from store, then starts saving closed and in-progress counts.
func StartHealthHours(ctx context.Context, h *FeedHealth, store HealthHourStore, interval time.Duration) *HealthHourWriter {
	current, err := h.restoreHours(ctx, store)
	// A background job outlives any request, so it owns its context.
	jobCtx, cancel := context.WithCancel(context.Background())
	w := &HealthHourWriter{health: h, interval: interval, ctx: jobCtx, cancel: cancel}
	if err != nil {
		slog.Warn("feed health hour restore will retry before saving", "error", err)
		w.restoreStore, w.restoreAt = store, current
	}
	w.wg.Go(w.run)
	return w
}

func (w *HealthHourWriter) run() {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	var previous HealthHour
	for {
		select {
		case <-ticker.C:
			w.save(w.ctx, &previous)
		case <-w.ctx.Done():
			return
		}
	}
}

func (w *HealthHourWriter) save(ctx context.Context, previous *HealthHour) {
	if w.restoreStore != nil {
		if err := w.health.restoreHour(ctx, w.restoreStore, w.restoreAt); err != nil {
			slog.Warn("feed health hours not saved while restore is pending", "error", err)
			return
		}
		w.restoreStore = nil
	}
	w.health.saveClosedHours(ctx)
	w.health.saveHourInProgress(ctx, previous)
}

// Stop ends the checks, then saves the hours closed and the one in progress,
// so a restart keeps them. The server has stopped taking requests by then, so
// nothing more is counted in the hour. Safe to call more than once.
func (w *HealthHourWriter) Stop() {
	w.once.Do(func() {
		w.cancel()
		w.wg.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), healthHourSaveTimeout)
		defer cancel()
		w.save(ctx, nil)
	})
}
