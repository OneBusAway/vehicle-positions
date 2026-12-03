package app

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
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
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
	// reportSaveTimeout bounds the write that keeps a day's totals.
	reportSaveTimeout = 30 * time.Second

	// reportReadsAtOnce is how many days' reports are worked out at the same
	// time, however many requests ask for them. Each holds a database
	// connection while it reads its trips and trails. pgxpool allows at most
	// max(4, NumCPU) connections by default, so 4 on the 1 vCPU host
	// docs/deployment.md recommends, and two at once leaves at least two free
	// for location reports and every other query.
	reportReadsAtOnce = 2
)

var (
	errNoSchedule    = errors.New("schedule data unavailable")
	errBadReportDate = errors.New("date must be YYYY-MM-DD")
)

// serviceReportStore is what a service report reads: the trips started around
// the day and the trails of those that ran its scheduled trips. It also keeps
// the totals of days old enough not to change, the service days the
// Analytics page has added up.
type serviceReportStore interface {
	ListTripsStartedBetween(ctx context.Context, from, to time.Time) ([]model.TripSummary, error)
	// ListTrails returns the trails of many trips in one read.
	ListTrails(ctx context.Context, tripIDs []int64) (map[int64][]model.LocationPoint, error)
	ListServiceDays(ctx context.Context, first, last time.Time) ([]reporting.StoredServiceDay, error)
	SaveServiceDay(ctx context.Context, day reporting.StoredServiceDay) error
}

// serviceReporter works out service reports on request and keeps those of
// days whose service is over, which no longer change.
type serviceReporter struct {
	store    serviceReportStore
	index    func() *rider.Index
	settings reporting.ReportSettings
	now      func() time.Time
	// slots lets reportReadsAtOnce days be worked out at a time across every
	// request: the Analytics page, the Overview and the API.
	slots *semaphore.Weighted
	// saving counts the days' totals being saved, so a test can wait for them.
	saving sync.WaitGroup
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
	schedule scheduleLoad
	cache    map[string]*reporting.ServiceReport // by service date
	order    []string                            // oldest first
	// reading is the days being worked out now, by service date. A request
	// for one of them waits for that read rather than starting another.
	reading map[string]*dayRead
}

// dayRead is one day's report being worked out, shared by the requests that
// wait for it.
type dayRead struct {
	load scheduleLoad
	done chan struct{}
	// rep and err are set before done is closed.
	rep *reporting.ServiceReport
	err error
	// saved is closed once the day's totals are kept, or the day is not one
	// to keep; saveErr, set before it is closed, is why keeping them failed.
	saved   chan struct{}
	saveErr error
	// waiting is how many requests wait for it, under serviceReporter.mu.
	// The last to stop waiting before it is done cancels it.
	waiting int
	cancel  context.CancelFunc
}

// scheduleLoad names one load of the schedule: the feed it was loaded from
// and when. A refresh stamps its index with the time it loaded the feed, so
// every refresh is a new schedule even when the feed has not changed.
type scheduleLoad struct {
	source   string
	loadedAt time.Time
}

func loadOf(ix *rider.Index) scheduleLoad {
	stats := ix.Stats()
	return scheduleLoad{source: stats.Source, loadedAt: stats.LoadedAt}
}

func (l scheduleLoad) same(other scheduleLoad) bool {
	return l.source == other.source && l.loadedAt.Equal(other.loadedAt)
}

func newServiceReporter(store serviceReportStore, index func() *rider.Index, settings reporting.ReportSettings) *serviceReporter {
	return &serviceReporter{
		store:    store,
		index:    index,
		settings: settings,
		now:      time.Now,
		slots:    semaphore.NewWeighted(reportReadsAtOnce),
		cache:    make(map[string]*reporting.ServiceReport),
		reading:  make(map[string]*dayRead),
	}
}

// Now is the time by the reporter's clock: time.Now unless SetClock replaced
// it. The pages that say which service day it is read it, so a test that
// moves the reporter's clock moves theirs too.
func (r *serviceReporter) Now() time.Time { return r.now() }

// SetClock makes the reporter read the time from now instead of the system
// clock: which day is yesterday, which days are settled and how far back the
// kept days go. The server never calls it. It lets a test move time on
// without reaching into the reporter, and is called before the reporter is
// used.
func (r *serviceReporter) SetClock(now func() time.Time) { r.now = now }

// SetOnTimeWindow makes the reporter count a run on time from early before
// its scheduled time to late after it. The server never calls it, as the
// window comes from the environment. It lets a test try another window
// without reaching into the reporter, and is called before the reporter is
// used.
func (r *serviceReporter) SetOnTimeWindow(early, late time.Duration) {
	r.settings.OnTimeEarly, r.settings.OnTimeLate = early, late
}

// Settings is what the reports are worked out under: the on-time window, and
// how far from its trip's shape a fix still counts. The pages that judge a
// trip themselves read it, so they judge it as its report does.
func (r *serviceReporter) Settings() reporting.ReportSettings { return r.settings }

// Index is the schedule the reports are worked out against now, nil while
// none is loaded.
func (r *serviceReporter) Index() *rider.Index { return r.index() }

// SetRetention tells the reporter how long location points are kept, which
// is LOCATION_RETENTION_PERIOD while the location pruner runs. The warmer
// then works out no day the pruner has deleted the trails of. It is called
// before the warmer starts.
func (r *serviceReporter) SetRetention(retention time.Duration) { r.retention = retention }

// Trails is the trail of each of tripIDs, by trip id, read from the store
// the reports read their trails from. The Trips list judges its running
// trips on them.
func (r *serviceReporter) Trails(ctx context.Context, tripIDs []int64) (map[int64][]model.LocationPoint, error) {
	return r.store.ListTrails(ctx, tripIDs)
}

// WaitForSaves waits for the days' totals being saved now. A day's totals
// are saved in the background after its report is handed out, so a request
// never waits for the write. The server never calls it. It lets a test read
// the store as the request left it.
func (r *serviceReporter) WaitForSaves() { r.saving.Wait() }

// Waiting is how many requests wait now for the report of date, YYYY-MM-DD,
// which is being worked out; zero when it is not. The server never calls it.
// It lets a test hold one request until another has joined its read.
func (r *serviceReporter) Waiting(date string) int {
	day, err := time.Parse(reporting.ReportDateLayout, date)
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

// report returns the report for date, YYYY-MM-DD, or for yesterday in the
// agency's timezone when date is empty.
func (r *serviceReporter) report(ctx context.Context, date string) (*reporting.ServiceReport, error) {
	rep, _, err := r.reportRead(ctx, date)
	return rep, err
}

// reportRead is report, and the read that worked the report out: nil when
// the report came from memory.
func (r *serviceReporter) reportRead(ctx context.Context, date string) (*reporting.ServiceReport, *dayRead, error) {
	ix := r.index()
	if ix == nil {
		return nil, nil, errNoSchedule
	}
	day, err := r.reportDay(ix, date)
	if err != nil {
		return nil, nil, err
	}
	serviceDate := day.Format(model.GtfsDateLayout)
	cached, read := r.join(ix, serviceDate, day)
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
func (r *serviceReporter) join(ix *rider.Index, date string, day time.Time) (*reporting.ServiceReport, *dayRead) {
	load := loadOf(ix)
	r.mu.Lock()
	defer r.mu.Unlock()
	if rep, ok := r.cachedLocked(load, date); ok {
		return rep, nil
	}
	read, ok := r.reading[date]
	if !ok || !read.load.same(load) {
		// The read runs on a context of its own rather than the request's
		// that started it, so that request ending does not fail the others
		// waiting for the same day.
		ctx, cancel := context.WithCancel(context.Background())
		read = &dayRead{load: load, done: make(chan struct{}), saved: make(chan struct{}), cancel: cancel}
		r.reading[date] = read
		go r.read(ctx, read, ix, date, day)
	}
	read.waiting++
	return nil, read
}

// leave is a request done waiting for read. When no request waits for it any
// more it is cancelled: a day nobody waits for stops waiting for a slot, or
// gives its slot and connection back, and the next request for it starts
// again.
func (r *serviceReporter) leave(date string, read *dayRead) {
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
func (r *serviceReporter) computeRecovered(ctx context.Context, ix *rider.Index, day time.Time) (rep *reporting.ServiceReport, err error) {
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
func (r *serviceReporter) read(ctx context.Context, read *dayRead, ix *rider.Index, date string, day time.Time) {
	var rep *reporting.ServiceReport
	err := r.slots.Acquire(ctx, 1)
	if err == nil {
		rep, err = r.computeRecovered(ctx, ix, day)
		r.slots.Release(1)
	}

	store := err == nil && r.storable(ix, date, rep)
	if store {
		// Counted before the waiters are let go, so whoever waits for the
		// saves after them finds this one.
		r.saving.Add(1)
	}
	r.mu.Lock()
	if r.reading[date] == read {
		delete(r.reading, date)
	}
	if err == nil && r.settled(ix, date, rep) {
		r.keepLocked(read.load, date, rep)
	}
	r.mu.Unlock()

	read.rep, read.err = rep, err
	close(read.done)

	// Saved once the requests waiting have their day, so a slow write holds
	// none of them up.
	if store {
		defer r.saving.Done()
		read.saveErr = r.keepDay(day, rep)
	}
	close(read.saved)
}

// keepDay saves rep's totals for day unless the day is kept already. A kept
// day does not change, and a request for that one day works it out again
// after a schedule reload or a restart: saved then, it would take in the
// points uploaded late and the new timetable. A row kept under another
// on-time window or totals version is not one storedDays returns, so it is
// replaced.
func (r *serviceReporter) keepDay(day time.Time, rep *reporting.ServiceReport) error {
	ctx, cancel := context.WithTimeout(context.Background(), reportSaveTimeout)
	defer cancel()
	kept, err := r.storedDays(ctx, day, day)
	if err != nil {
		slog.Error("analytics: read whether a service day is kept", "date", rep.Date, "error", err)
		return err
	}
	if _, ok := kept[day.Format(reporting.ReportDateLayout)]; ok {
		return nil
	}
	return r.saveDay(day, rep)
}

// saveDay keeps rep's totals for day. It saves on a context of its own rather
// than the read's, which the last request to leave cancels: the day is worked
// out by then, and keeping it is what spares the next request the work. A day
// that fails to save is still served from memory, and the warmer saves it at
// its next pass.
func (r *serviceReporter) saveDay(day time.Time, rep *reporting.ServiceReport) error {
	ctx, cancel := context.WithTimeout(context.Background(), reportSaveTimeout)
	defer cancel()
	err := r.store.SaveServiceDay(ctx, reporting.StoredServiceDay{
		Date: day, OnTimeEarly: r.settings.OnTimeEarly, OnTimeLate: r.settings.OnTimeLate,
		Totals: reporting.NewDayTotals(rep, r.settings),
	})
	if err != nil {
		slog.Error("analytics: keep a service day's totals", "date", rep.Date, "error", err)
	}
	return err
}

// reportDay parses date, or picks yesterday in the agency's timezone when it
// is empty. The day is midnight UTC on that date, a calendar date and not an
// instant.
func (r *serviceReporter) reportDay(ix *rider.Index, date string) (time.Time, error) {
	if date == "" {
		y, m, d := r.now().In(ix.Timezone()).AddDate(0, 0, -1).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC), nil
	}
	day, err := time.Parse(reporting.ReportDateLayout, date)
	if err != nil {
		return time.Time{}, errBadReportDate
	}
	// The days either side are read too, and all of them must stay inside
	// the four-digit years a GTFS date can hold.
	if day.Year() < 1 || day.Year() > 9998 {
		return time.Time{}, errBadReportDate
	}
	return day, nil
}

// settled reports whether the report for date can be kept: the day is before
// today's service date and its last scheduled arrival was over
// reportSettleAfter ago. Today is always worked out again, and so is a day
// whose service ran past midnight until it is over.
func (r *serviceReporter) settled(ix *rider.Index, date string, rep *reporting.ServiceReport) bool {
	now := r.now()
	return date < ix.ServiceDate(now) && !now.Before(rep.ServiceEnds.Add(reportSettleAfter))
}

// storable reports whether the report for date has its totals kept in the
// database: it is settled and older than yesterday. A settled day is kept in
// memory too, from when it is first worked out until the next schedule reload,
// so points a phone uploads late count only once the day is worked out again
// after a reload. The row is written the first time the day is worked out
// once it is older than yesterday, and does not change after that: points
// that come in later are on the trip's page but not in the kept totals, and a
// schedule reload leaves the day judged against the timetable it ran to.
func (r *serviceReporter) storable(ix *rider.Index, date string, rep *reporting.ServiceReport) bool {
	today, err := time.Parse(model.GtfsDateLayout, ix.ServiceDate(r.now()))
	if err != nil {
		return false
	}
	return date < today.AddDate(0, 0, -1).Format(model.GtfsDateLayout) && r.settled(ix, date, rep)
}

// storedDays returns the totals kept for the days from first to last, by date
// YYYY-MM-DD. A day judged by another on-time window than the reporter's, or
// added up in another shape than reporting.DayTotalsVersion, is left out, to
// be worked out again and replaced.
func (r *serviceReporter) storedDays(ctx context.Context, first, last time.Time) (map[string]reporting.DayTotals, error) {
	days, err := r.store.ListServiceDays(ctx, first, last)
	if err != nil {
		return nil, err
	}
	out := make(map[string]reporting.DayTotals, len(days))
	for _, d := range days {
		if d.OnTimeEarly == r.settings.OnTimeEarly && d.OnTimeLate == r.settings.OnTimeLate && d.Totals.Version == reporting.DayTotalsVersion {
			out[d.Totals.Date] = d.Totals
		}
	}
	return out, nil
}

// cachedLocked returns the report kept for date. Asking with a load of the
// schedule other than the one the kept reports were worked out against
// empties the cache first. The caller holds r.mu.
func (r *serviceReporter) cachedLocked(load scheduleLoad, date string) (*reporting.ServiceReport, bool) {
	if !r.schedule.same(load) {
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
func (r *serviceReporter) keepLocked(load scheduleLoad, date string, rep *reporting.ServiceReport) {
	if !r.schedule.same(load) {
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
// started, so the trips to read are those started from the day before to the
// day after.
func (r *serviceReporter) compute(ctx context.Context, ix *rider.Index, day time.Time) (*reporting.ServiceReport, error) {
	date := day.Format(model.GtfsDateLayout)
	from, err := rider.ServiceDayStart(day.AddDate(0, 0, -1).Format(model.GtfsDateLayout), ix.Timezone())
	if err != nil {
		return nil, err
	}
	to, err := rider.ServiceDayStart(day.AddDate(0, 0, 2).Format(model.GtfsDateLayout), ix.Timezone())
	if err != nil {
		return nil, err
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
	return reporting.BuildServiceReport(ix, day, runs, trails, r.settings)
}
