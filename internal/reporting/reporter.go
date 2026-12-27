package reporting

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

const (
	// reportSettleAfter is how long after a day's last scheduled arrival its
	// report is kept rather than worked out again: time for a run that is
	// late to finish and for its phone to send what it has.
	reportSettleAfter = time.Hour
	// reportCacheSize bounds the reports kept in memory, a month of days.
	reportCacheSize = 31
	// reportSaveTimeout bounds checking and keeping a day's totals.
	reportSaveTimeout = 30 * time.Second
	// ReportShutdownTimeout gives in-flight report saves time to finish after
	// their readers have been cancelled.
	ReportShutdownTimeout = reportSaveTimeout + 5*time.Second

	// ReportReadsAtOnce is how many days' reports are worked out at the same
	// time, however many requests ask for them. Each holds a database
	// connection while it reads its trips and trails. pgxpool allows at most
	// max(4, NumCPU) connections by default, so 4 on the 1 vCPU host
	// docs/deployment.md recommends, and two at once leaves at least two free
	// for location reports and every other query. If DB_POOL_MAX_CONNS is set
	// below 4, these reads can hold every connection in the pool.
	ReportReadsAtOnce = 2
)

var (
	// ErrNoSchedule is the error of a report asked for while no schedule is
	// loaded.
	ErrNoSchedule = errors.New("schedule data unavailable")
	// ErrReporterStopped is returned when a report is requested after shutdown
	// has started.
	ErrReporterStopped = errors.New("service reporter is shutting down")
	// ErrBadReportDate is the error of a report asked for with a date that is
	// not one.
	ErrBadReportDate = errors.New("date must be YYYY-MM-DD")
	// ErrBadReportDays is the error of a driver report asked for over a
	// number of days that is not one day or one of AnalyticsPeriods.
	ErrBadReportDays = errors.New("days must be 1, 7 or 28")
)

// ServiceReportStore is what a service report reads: the trips started around
// the day and the trails of those that ran its scheduled trips. It also keeps
// the totals of days old enough not to change, the service days the
// Analytics page has added up.
type ServiceReportStore interface {
	ListTripsStartedBetween(ctx context.Context, from, to time.Time) ([]model.TripSummary, error)
	// ListTrails returns the trails of many trips in one read.
	ListTrails(ctx context.Context, tripIDs []int64) (map[int64][]model.LocationPoint, error)
	ListServiceDays(ctx context.Context, first, last time.Time) ([]StoredServiceDay, error)
	SaveServiceDay(ctx context.Context, day StoredServiceDay) error
	// ListUserNames returns the name of each of userIDs that has an
	// account, by id. The kept days name their drivers by id alone.
	ListUserNames(ctx context.Context, userIDs []int64) (map[int64]string, error)
}

// ServiceReporter works out service reports on request and keeps those of
// days whose service is over, which no longer change.
type ServiceReporter struct {
	store    ServiceReportStore
	index    func() *rider.Index
	settings ReportSettings
	now      func() time.Time
	// slots lets ReportReadsAtOnce days be worked out at a time across every
	// request: the Analytics page, the Overview and the API.
	slots *semaphore.Weighted
	// saving counts the days' totals being saved, so a test can wait for them.
	saving sync.WaitGroup
	// readers tracks each complete read goroutine, including its detached save.
	// activeReaders includes reads removed from reading after their last waiter
	// leaves but which have not finished yet. activeReaders and stopping are
	// protected by mu; Add to readers is made under mu before each goroutine
	// starts.
	readers       sync.WaitGroup
	activeReaders map[*dayRead]struct{}
	stopping      bool
	stopOnce      sync.Once
	stopped       chan struct{}
	// retention is LOCATION_RETENTION_PERIOD while the location pruner runs,
	// zero when it does not. The warmer works out no day the pruner deletes.
	retention time.Duration

	mu sync.Mutex
	// schedule is the load of the schedule the kept reports were worked out
	// against. The cache is keyed by service date alone, so a request with
	// another load empties it: a kept day was judged against the old
	// schedule's trips and times, which the refresh may have changed, and
	// would otherwise be served as the new schedule's report. It names the
	// load rather than holding the index, so a replaced schedule is not kept
	// in memory until the next request comes.
	schedule ScheduleLoad
	cache    map[string]*ServiceReport // by service date
	order    []string                  // oldest first
	// reading is the days being worked out now, by service date. A request
	// for one of them waits for that read rather than starting another.
	reading map[string]*dayRead
}

// dayRead is one day's report being worked out, shared by the requests that
// wait for it.
type dayRead struct {
	load ScheduleLoad
	done chan struct{}
	// rep and err are set before done is closed.
	rep *ServiceReport
	err error
	// saved is closed once the day's totals are kept, or the day is not one
	// to keep; saveErr, set before it is closed, is why keeping them failed.
	saved   chan struct{}
	saveErr error
	// waiting is how many requests wait for it, under ServiceReporter.mu.
	// The last to stop waiting before it is done cancels it.
	waiting int
	cancel  context.CancelFunc
}

// ScheduleLoad identifies the schedule source and its most recent successful
// check. Reports are reconsidered on each refresh so late location history
// uploads are picked up even when the timetable has not changed.
type ScheduleLoad struct {
	source    string
	checkedAt time.Time
}

// LoadOf names ix's load of the schedule.
func LoadOf(ix *rider.Index) ScheduleLoad {
	stats := ix.Stats()
	return ScheduleLoad{source: stats.Source, checkedAt: stats.CheckedAt}
}

// Same reports whether l and other name one load of the schedule.
func (l ScheduleLoad) Same(other ScheduleLoad) bool {
	return l.source == other.source && l.checkedAt.Equal(other.checkedAt)
}

// NewServiceReporter is a reporter that reads store, works its reports out
// against the schedule index returns and judges them by settings.
func NewServiceReporter(store ServiceReportStore, index func() *rider.Index, settings ReportSettings) *ServiceReporter {
	return &ServiceReporter{
		store:         store,
		index:         index,
		settings:      settings,
		now:           time.Now,
		slots:         semaphore.NewWeighted(ReportReadsAtOnce),
		cache:         make(map[string]*ServiceReport),
		reading:       make(map[string]*dayRead),
		activeReaders: make(map[*dayRead]struct{}),
		stopped:       make(chan struct{}),
	}
}

// Now is the time by the reporter's clock: time.Now unless SetClock replaced
// it. The pages that say which service day it is read it, so a test that
// moves the reporter's clock moves theirs too.
func (r *ServiceReporter) Now() time.Time { return r.now() }

// SetClock makes the reporter read the time from now instead of the system
// clock: which day is yesterday, which days are settled and how far back the
// kept days go. The server never calls it. It lets a test move time on
// without reaching into the reporter, and is called before the reporter is
// used.
func (r *ServiceReporter) SetClock(now func() time.Time) { r.now = now }

// SetOnTimeWindow makes the reporter count a run on time from early before
// its scheduled time to late after it. The server never calls it, as the
// window comes from the environment. It lets a test try another window
// without reaching into the reporter, and is called before the reporter is
// used.
func (r *ServiceReporter) SetOnTimeWindow(early, late time.Duration) {
	r.settings.OnTimeEarly, r.settings.OnTimeLate = early, late
}

// Settings is what the reports are worked out under: the on-time window, and
// how far from its trip's shape a fix still counts. The pages that judge a
// trip themselves read it, so they judge it as its report does.
func (r *ServiceReporter) Settings() ReportSettings { return r.settings }

// Index is the schedule the reports are worked out against now, nil while
// none is loaded.
func (r *ServiceReporter) Index() *rider.Index { return r.index() }

// SetRetention tells the reporter how long location points are kept, which
// is LOCATION_RETENTION_PERIOD while the location pruner runs. The warmer
// then works out no day the pruner has deleted the trails of. It is called
// before the warmer starts.
func (r *ServiceReporter) SetRetention(retention time.Duration) { r.retention = retention }

// Trails is the trail of each of tripIDs, by trip id, read from the store
// the reports read their trails from. The Trips list judges its running
// trips on them.
func (r *ServiceReporter) Trails(ctx context.Context, tripIDs []int64) (map[int64][]model.LocationPoint, error) {
	return r.store.ListTrails(ctx, tripIDs)
}

// WaitForSaves waits for the days' totals being saved now. A day's totals
// are saved in the background after its report is handed out, so a request
// never waits for the write. It is intended for tests; production shutdown
// must use Stop, which joins the complete reader lifecycle.
func (r *ServiceReporter) WaitForSaves() { r.saving.Wait() }

// Stop prevents new report reads, cancels unfinished calculations, and waits
// for every reader goroutine to finish. A reader includes the persistence
// operation that follows report computation, so the store can be closed after
// Stop returns. If ctx expires, Stop returns its error; a later call can wait
// for the same shutdown to finish.
func (r *ServiceReporter) Stop(ctx context.Context) error {
	r.stopOnce.Do(func() {
		r.mu.Lock()
		r.stopping = true
		cancels := make([]context.CancelFunc, 0, len(r.activeReaders))
		for read := range r.activeReaders {
			cancels = append(cancels, read.cancel)
		}
		r.mu.Unlock()

		// Cancel outside the mutex: readers need it to remove themselves from
		// activeReaders as they exit. No new reader can be added after stopping
		// is set under the same mutex.
		for _, cancel := range cancels {
			cancel()
		}
		go func() {
			r.readers.Wait()
			close(r.stopped)
		}()
	})

	select {
	case <-r.stopped:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Waiting is how many requests wait now for the report of date, YYYY-MM-DD,
// which is being worked out; zero when it is not. The server never calls it.
// It lets a test hold one request until another has joined its read.
func (r *ServiceReporter) Waiting(date string) int {
	day, err := time.Parse(ReportDateLayout, date)
	if err != nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if read, ok := r.reading[day.Format(model.GtfsDateLayout)]; ok {
		return read.waiting
	}
	return 0
}

// Report returns the report for date, YYYY-MM-DD, or for yesterday in the
// agency's timezone when date is empty.
func (r *ServiceReporter) Report(ctx context.Context, date string) (*ServiceReport, error) {
	rep, _, err := r.reportRead(ctx, date)
	return rep, err
}

// reportRead is Report, and the read that worked the report out: nil when
// the report came from memory.
func (r *ServiceReporter) reportRead(ctx context.Context, date string) (*ServiceReport, *dayRead, error) {
	ix := r.index()
	if ix == nil {
		return nil, nil, ErrNoSchedule
	}
	day, err := r.ReportDay(ix, date)
	if err != nil {
		return nil, nil, err
	}
	serviceDate := day.Format(model.GtfsDateLayout)
	cached, read, err := r.join(ix, serviceDate, day)
	if err != nil {
		return nil, nil, err
	}
	if cached != nil {
		return cached, nil, nil
	}
	defer r.leave(serviceDate, read)
	select {
	case <-read.done:
		return read.rep, read, read.err
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

// join returns the report kept for date, or else the read of it under way
// against ix's load of the schedule, which it starts when there is none. The
// caller waits for the read and then leaves it.
func (r *ServiceReporter) join(ix *rider.Index, date string, day time.Time) (*ServiceReport, *dayRead, error) {
	load := LoadOf(ix)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return nil, nil, ErrReporterStopped
	}
	if rep, ok := r.cachedLocked(load, date); ok {
		return rep, nil, nil
	}
	read, ok := r.reading[date]
	if !ok || !read.load.Same(load) {
		// The read runs on a context of its own rather than the request's
		// that started it, so that request ending does not fail the others
		// waiting for the same day.
		ctx, cancel := context.WithCancel(context.Background())
		read = &dayRead{load: load, done: make(chan struct{}), saved: make(chan struct{}), cancel: cancel}
		r.reading[date] = read
		// Add while holding mu. Stop takes the same lock before setting
		// stopping and waiting, so no Add can race with Wait.
		r.readers.Add(1)
		r.activeReaders[read] = struct{}{}
		go r.read(ctx, read, ix, date, day)
	}
	read.waiting++
	return nil, read, nil
}

// leave is a request done waiting for read. When no request waits for it any
// more it is cancelled: a day nobody waits for stops waiting for a slot, or
// gives its slot and connection back, and the next request for it starts
// again.
func (r *ServiceReporter) leave(date string, read *dayRead) {
	r.mu.Lock()
	defer r.mu.Unlock()
	read.waiting--
	if read.waiting > 0 {
		return
	}
	read.cancel()
	if r.reading[date] == read {
		delete(r.reading, date)
	}
}

// computeRecovered is compute with a panic turned into an error. read runs on
// a goroutine of its own, where a panic would end the process, and the live
// feed with it; on a request's own goroutine net/http would have recovered it.
// The requests waiting get the error, and the next one for the day reads again.
func (r *ServiceReporter) computeRecovered(ctx context.Context, ix *rider.Index, day time.Time) (rep *ServiceReport, err error) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("service report: panic working out a day",
				"date", day.Format(model.GtfsDateLayout), "panic", p, "stack", string(debug.Stack()))
			rep, err = nil, fmt.Errorf("service report: panic working out %s: %v", day.Format(model.GtfsDateLayout), p)
		}
	}()
	return r.compute(ctx, ix, day)
}

// read works out the report for day once a slot is free, keeps it if the day
// is settled, and then lets the requests waiting for it have it.
func (r *ServiceReporter) read(ctx context.Context, read *dayRead, ix *rider.Index, date string, day time.Time) {
	defer func() {
		read.cancel()
		r.mu.Lock()
		delete(r.activeReaders, read)
		r.mu.Unlock()
		r.readers.Done()
	}()

	var rep *ServiceReport
	err := r.slots.Acquire(ctx, 1)
	if err == nil {
		rep, err = r.computeRecovered(ctx, ix, day)
		r.slots.Release(1)
		// Some report work is in memory after the last store call. Honor a
		// cancellation that arrived during that work before caching or saving.
		if err == nil {
			err = ctx.Err()
		}
	}

	r.mu.Lock()
	store := err == nil && !r.stopping && r.storable(ix, date, rep)
	if store {
		// Counted before the waiters are let go, so whoever waits for the
		// saves after them finds this one.
		r.saving.Add(1)
	}
	if r.reading[date] == read {
		delete(r.reading, date)
	}
	if err == nil && !r.stopping && r.settled(ix, date, rep) {
		r.keepLocked(read.load, date, rep)
	}
	r.mu.Unlock()

	read.rep, read.err = rep, err
	close(read.done)

	// Saved once the requests waiting have their day, so a slow write holds
	// none of them up.
	if store {
		defer r.saving.Done()
		read.saveErr = r.keepDay(context.Background(), day, rep)
	}
	close(read.saved)
}

// keepDay saves rep's totals for day unless the day is kept already. A kept
// day does not change, and a request for that one day works it out again
// after a schedule reload or a restart: saved then, it would take in the
// points uploaded late and the new timetable. A row kept under another
// on-time window or totals version is not one StoredDays returns, so it is
// replaced.
func (r *ServiceReporter) keepDay(parent context.Context, day time.Time, rep *ServiceReport) error {
	ctx, cancel := context.WithTimeout(parent, reportSaveTimeout)
	defer cancel()
	kept, err := r.StoredDays(ctx, day, day)
	if err != nil {
		slog.Error("analytics: read whether a service day is kept", "date", rep.Date, "error", err)
		return err
	}
	if _, ok := kept[day.Format(ReportDateLayout)]; ok {
		return nil
	}
	return r.saveDay(ctx, day, rep)
}

// saveDay keeps rep's totals for day on the context that also checked whether
// the day was already kept. It is independent of the report read's context,
// which the last request to leave cancels, but shares one deadline across the
// lookup and write. A day that fails to save is still served from memory, and
// the warmer saves it at its next pass.
func (r *ServiceReporter) saveDay(ctx context.Context, day time.Time, rep *ServiceReport) error {
	err := r.store.SaveServiceDay(ctx, StoredServiceDay{
		Date: day, OnTimeEarly: r.settings.OnTimeEarly, OnTimeLate: r.settings.OnTimeLate,
		Totals: NewDayTotals(rep, r.settings),
	})
	if err != nil {
		slog.Error("analytics: keep a service day's totals", "date", rep.Date, "error", err)
	}
	return err
}

// ReportDay parses date, or picks yesterday in the agency's timezone when it
// is empty. The day is midnight UTC on that date, a calendar date and not an
// instant.
func (r *ServiceReporter) ReportDay(ix *rider.Index, date string) (time.Time, error) {
	if date == "" {
		y, m, d := r.now().In(ix.Timezone()).AddDate(0, 0, -1).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC), nil
	}
	day, err := time.Parse(ReportDateLayout, date)
	if err != nil {
		return time.Time{}, ErrBadReportDate
	}
	// The days either side are read too, and all of them must stay inside
	// the four-digit years a GTFS date can hold.
	if day.Year() < 1 || day.Year() > 9998 {
		return time.Time{}, ErrBadReportDate
	}
	return day, nil
}

// settled reports whether the report for date can be kept: the day is before
// today's service date and its last scheduled arrival was over
// reportSettleAfter ago. Today is always worked out again, and so is a day
// whose service ran past midnight until it is over.
func (r *ServiceReporter) settled(ix *rider.Index, date string, rep *ServiceReport) bool {
	now := r.now()
	return date < ix.ServiceDate(now) && !now.Before(rep.serviceEnds.Add(reportSettleAfter))
}

// storable reports whether the report for date has its totals kept in the
// database: it is settled and older than yesterday. A settled day is kept in
// memory too, from when it is first worked out until the next schedule reload,
// so points a phone uploads late count only once the day is worked out again
// after a reload. The row is written the first time the day is worked out
// once it is older than yesterday, and does not change after that: points
// that come in later are on the trip's page but not in the kept totals, and a
// schedule reload leaves the day judged against the timetable it ran to.
func (r *ServiceReporter) storable(ix *rider.Index, date string, rep *ServiceReport) bool {
	today, err := time.Parse(model.GtfsDateLayout, ix.ServiceDate(r.now()))
	if err != nil {
		return false
	}
	return date < today.AddDate(0, 0, -1).Format(model.GtfsDateLayout) && r.settled(ix, date, rep)
}

// StoredDays returns the totals kept for the days from first to last, by date
// YYYY-MM-DD. A day judged by another on-time window than the reporter's, or
// added up in another shape than dayTotalsVersion, is left out, to be worked
// out again and replaced.
func (r *ServiceReporter) StoredDays(ctx context.Context, first, last time.Time) (map[string]DayTotals, error) {
	days, err := r.store.ListServiceDays(ctx, first, last)
	if err != nil {
		return nil, err
	}
	out := make(map[string]DayTotals, len(days))
	for _, d := range days {
		if d.OnTimeEarly == r.settings.OnTimeEarly && d.OnTimeLate == r.settings.OnTimeLate && d.Totals.Version == dayTotalsVersion {
			out[d.Totals.Date] = d.Totals
		}
	}
	return out, nil
}

// cachedLocked returns the report kept for date. Asking with a load of the
// schedule other than the one the kept reports were worked out against
// empties the cache first. The caller holds r.mu.
func (r *ServiceReporter) cachedLocked(load ScheduleLoad, date string) (*ServiceReport, bool) {
	if !r.schedule.Same(load) {
		r.schedule = load
		clear(r.cache)
		r.order = nil
	}
	rep, ok := r.cache[date]
	return rep, ok
}

// keepLocked caches rep, dropping the oldest report kept once there are
// reportCacheSize. A report worked out against load while a request with
// another load took the cache over is not kept. The caller holds r.mu.
func (r *ServiceReporter) keepLocked(load ScheduleLoad, date string, rep *ServiceReport) {
	if !r.schedule.Same(load) {
		return
	}
	if _, ok := r.cache[date]; ok {
		return
	}
	if len(r.order) == reportCacheSize {
		delete(r.cache, r.order[0])
		r.order = r.order[1:]
	}
	r.cache[date] = rep
	r.order = append(r.order, date)
}

// compute works out the report for day. A driver's trip counts towards the
// day when the day's run of its GTFS trip is the run nearest to when it
// started. Read starts from the previous service day through the latest
// allowed start for this day, including trips scheduled after midnight.
func (r *ServiceReporter) compute(ctx context.Context, ix *rider.Index, day time.Time) (*ServiceReport, error) {
	date := day.Format(model.GtfsDateLayout)
	from, err := rider.ServiceDayStart(day.AddDate(0, 0, -1).Format(model.GtfsDateLayout), ix.Timezone())
	if err != nil {
		return nil, err
	}
	to, err := rider.ServiceDayStart(day.AddDate(0, 0, 2).Format(model.GtfsDateLayout), ix.Timezone())
	if err != nil {
		return nil, err
	}
	dayStart, err := rider.ServiceDayStart(date, ix.Timezone())
	if err != nil {
		return nil, err
	}
	// The store's upper bound is exclusive. Include the last allowed start
	// even for a trip scheduled two or more days after its service date.
	if latest := dayStart.Add(ix.LatestServiceTime() + tracking.MaxRunGap + time.Nanosecond); latest.After(to) {
		to = latest
	}
	started, err := r.store.ListTripsStartedBetween(ctx, from, to)
	if err != nil {
		return nil, err
	}

	runs := make(map[string][]model.TripSummary)
	runIDs := make([]int64, 0, len(started))
	for _, t := range started {
		trip, ok := ix.Trip(t.GtfsTripID)
		if !ok {
			continue
		}
		if runDate, ok := tracking.RunServiceDate(ix, trip, t.StartTime); ok && runDate == date {
			runs[trip.ID] = append(runs[trip.ID], t)
			runIDs = append(runIDs, t.ID)
		}
	}

	// A day with no runs has no trails to read.
	var runTrails map[int64][]model.LocationPoint
	if len(runIDs) > 0 {
		runTrails, err = r.store.ListTrails(ctx, runIDs)
		if err != nil {
			return nil, err
		}
	}
	trails := make(map[string][][]model.LocationPoint, len(runs))
	for tripID, tripRuns := range runs {
		for _, t := range tripRuns {
			trails[tripID] = append(trails[tripID], runTrails[t.ID])
		}
	}
	return buildServiceReport(ix, day, runs, trails, r.settings)
}
