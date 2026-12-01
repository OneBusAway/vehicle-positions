package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/OneBusAway/vehicle-positions/rider"
)

const (
	// defaultReportOnTimeEarly and defaultReportOnTimeLate are the on-time
	// window: a stop passed from one minute early to five minutes late is on
	// time. They are the cut-offs the Android driver app shows its driver.
	defaultReportOnTimeEarly = time.Minute
	defaultReportOnTimeLate  = 5 * time.Minute

	// reportDateLayout is the date format of the API's date parameter and the
	// page's date picker.
	reportDateLayout = "2006-01-02"
	// gtfsDateLayout is the GTFS calendar date format the schedule index
	// takes.
	gtfsDateLayout = "20060102"

	// reportSettleAfter is how long after a day's last scheduled arrival its
	// report is kept rather than worked out again: time for a run that is
	// late to finish and for its phone to send what it has.
	reportSettleAfter = time.Hour
	// reportCacheSize bounds the reports kept in memory, a month of days.
	reportCacheSize = 31
	// reportSaveTimeout bounds the write that keeps a day's totals.
	reportSaveTimeout = 30 * time.Second
	// maxRunGap is the furthest from a scheduled run of its GTFS trip that a
	// driver may start a trip for it to count as that run. Half a day keeps a
	// trip run every day on the nearest day's run, wherever its driver
	// started it, and a day the trip does not run off the day after.
	maxRunGap = 12 * time.Hour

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

// reportSettings are the thresholds a service report judges runs by.
type reportSettings struct {
	onTimeEarly time.Duration
	onTimeLate  time.Duration
	// maxShapeDistance is the off-route distance (RIDER_MAX_SHAPE_DISTANCE)
	// tripLocator places reports with.
	maxShapeDistance float64
}

// envNonNegativeDurationOrDefault reads a duration that may be zero but not
// negative: a zero on-time margin is a strict agency's choice, while a
// negative one would call a vehicle on time only when it is off schedule.
func envNonNegativeDurationOrDefault(key string, fallback time.Duration) time.Duration {
	d := envDurationOrDefault(key, fallback)
	if d < 0 {
		slog.Warn("duration must not be negative, using default", "key", key, "value", d, "default", fallback)
		return fallback
	}
	return d
}

// serviceReportStore is what a service report reads: the trips started around
// the day and the trails of those that ran its scheduled trips. It also keeps
// the totals of days old enough not to change.
type serviceReportStore interface {
	TripsStartedBetweenLister
	TrailLister
	serviceDayStore
}

// serviceReport is one service day's report: for each route with service
// that day, the trips scheduled, how many ran, and how close to schedule.
type serviceReport struct {
	Date         string        `json:"date"`
	Timezone     string        `json:"timezone"`
	OnTimeEarlyS int           `json:"on_time_early_s"`
	OnTimeLateS  int           `json:"on_time_late_s"`
	Routes       []routeReport `json:"routes"`

	// serviceEnds is the day's last scheduled arrival.
	serviceEnds time.Time
	// location is the agency timezone the page shows times in.
	location *time.Location
}

// routeReport is one route's row of a service report. The stop counts are
// over the timepoints of the trips that ran.
type routeReport struct {
	RouteID        string       `json:"route_id"`
	ShortName      string       `json:"short_name"`
	LongName       string       `json:"long_name"`
	TripsScheduled int          `json:"trips_scheduled"`
	TripsRun       int          `json:"trips_run"`
	StopsOnTime    int          `json:"stops_on_time"`
	StopsEarly     int          `json:"stops_early"`
	StopsLate      int          `json:"stops_late"`
	StopsUnknown   int          `json:"stops_unknown"`
	OnTimePercent  *float64     `json:"on_time_percent"`
	UnknownPercent *float64     `json:"unknown_percent"`
	Trips          []tripReport `json:"trips"`
	// Gaps is the gaps between vehicles on the route's frequent service, a
	// direction at a time; empty for a route with no trip in frequencies.txt
	// and no timetable every frequentSpacing or more often.
	Gaps []directionGaps `json:"gaps"`
}

// tripReport is one scheduled trip of a route, run or not. A trip run more
// than once, say by a second vehicle after a breakdown, is judged at each stop
// on the first run known to have passed it. A trip in frequencies.txt is not
// judged at all: it has Frequencies, its scheduled departure is its first
// run's and its scheduled arrival its last run's.
type tripReport struct {
	GtfsTripID          string    `json:"gtfs_trip_id"`
	Headsign            string    `json:"headsign"`
	ScheduledDeparture  time.Time `json:"scheduled_departure"`
	ScheduledArrival    time.Time `json:"scheduled_arrival"`
	Runs                []tripRun `json:"runs"`
	DepartureDeviationS *int      `json:"departure_deviation_s"`
	ArrivalDeviationS   *int      `json:"arrival_deviation_s"`
	StopsOnTime         int       `json:"stops_on_time"`
	StopsEarly          int       `json:"stops_early"`
	StopsLate           int       `json:"stops_late"`
	StopsUnknown        int       `json:"stops_unknown"`
	OnTimePercent       *float64  `json:"on_time_percent"`
	UnknownPercent      *float64  `json:"unknown_percent"`
	// Frequencies is nil for a trip run by timetable.
	Frequencies *tripFrequencies `json:"frequencies"`

	// slots are the runs a trip in frequencies.txt is scheduled to run.
	slots []runSlot
}

// tripFrequencies is a trip that frequencies.txt runs, by headway or at exact
// times: the windows it runs in, and how many of the runs they schedule a
// driver ran.
type tripFrequencies struct {
	Windows       []frequencyWindow `json:"windows"`
	RunsScheduled int               `json:"runs_scheduled"`
	RunsRun       int               `json:"runs_run"`
}

// frequencyWindow is one frequencies.txt row of a trip on the day: a run
// every HeadwayS seconds from Start up to but not including End. ExactTimes
// is set when the runs leave at those times, exact_times=1.
type frequencyWindow struct {
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	HeadwayS   int       `json:"headway_s"`
	ExactTimes bool      `json:"exact_times"`
}

// runSlot is one run a trip's windows schedule: when it is due to leave the
// first stop, and whether a driver ran it.
type runSlot struct {
	at  time.Time
	run bool
}

// tripRun is a driver's trip that ran a scheduled trip.
type tripRun struct {
	ID           int64  `json:"id"`
	VehicleID    string `json:"vehicle_id"`
	VehicleLabel string `json:"vehicle_label"`
	DriverName   string `json:"driver_name"`
}

// serviceReporter works out service reports on request and keeps those of
// days whose service is over, which no longer change.
type serviceReporter struct {
	store    serviceReportStore
	index    func() *rider.Index
	settings reportSettings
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
	cache    map[string]*serviceReport // by service date
	order    []string                  // oldest first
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
	rep *serviceReport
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

func newServiceReporter(store serviceReportStore, index func() *rider.Index, settings reportSettings) *serviceReporter {
	return &serviceReporter{
		store:    store,
		index:    index,
		settings: settings,
		now:      time.Now,
		slots:    semaphore.NewWeighted(reportReadsAtOnce),
		cache:    make(map[string]*serviceReport),
		reading:  make(map[string]*dayRead),
	}
}

// report returns the report for date, YYYY-MM-DD, or for yesterday in the
// agency's timezone when date is empty.
func (r *serviceReporter) report(ctx context.Context, date string) (*serviceReport, error) {
	rep, _, err := r.reportRead(ctx, date)
	return rep, err
}

// reportRead is report, and the read that worked the report out: nil when
// the report came from memory.
func (r *serviceReporter) reportRead(ctx context.Context, date string) (*serviceReport, *dayRead, error) {
	ix := r.index()
	if ix == nil {
		return nil, nil, errNoSchedule
	}
	day, err := r.reportDay(ix, date)
	if err != nil {
		return nil, nil, err
	}
	serviceDate := day.Format(gtfsDateLayout)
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
func (r *serviceReporter) join(ix *rider.Index, date string, day time.Time) (*serviceReport, *dayRead) {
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
func (r *serviceReporter) computeRecovered(ctx context.Context, ix *rider.Index, day time.Time) (rep *serviceReport, err error) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("service report: panic working out a day",
				"date", day.Format(gtfsDateLayout), "panic", p, "stack", string(debug.Stack()))
			rep, err = nil, fmt.Errorf("service report: panic working out %s: %v", day.Format(gtfsDateLayout), p)
		}
	}()
	return r.compute(ctx, ix, day)
}

// read works out the report for day once a slot is free, keeps it if the day
// is settled, and then lets the requests waiting for it have it.
func (r *serviceReporter) read(ctx context.Context, read *dayRead, ix *rider.Index, date string, day time.Time) {
	var rep *serviceReport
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
func (r *serviceReporter) keepDay(day time.Time, rep *serviceReport) error {
	ctx, cancel := context.WithTimeout(context.Background(), reportSaveTimeout)
	defer cancel()
	kept, err := r.storedDays(ctx, day, day)
	if err != nil {
		slog.Error("analytics: read whether a service day is kept", "date", rep.Date, "error", err)
		return err
	}
	if _, ok := kept[day.Format(reportDateLayout)]; ok {
		return nil
	}
	return r.saveDay(day, rep)
}

// saveDay keeps rep's totals for day. It saves on a context of its own rather
// than the read's, which the last request to leave cancels: the day is worked
// out by then, and keeping it is what spares the next request the work. A day
// that fails to save is still served from memory, and the warmer saves it at
// its next pass.
func (r *serviceReporter) saveDay(day time.Time, rep *serviceReport) error {
	ctx, cancel := context.WithTimeout(context.Background(), reportSaveTimeout)
	defer cancel()
	err := r.store.SaveServiceDay(ctx, storedServiceDay{
		Date: day, OnTimeEarly: r.settings.onTimeEarly, OnTimeLate: r.settings.onTimeLate,
		Totals: newDayTotals(rep, r.settings),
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
	day, err := time.Parse(reportDateLayout, date)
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
func (r *serviceReporter) settled(ix *rider.Index, date string, rep *serviceReport) bool {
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
func (r *serviceReporter) storable(ix *rider.Index, date string, rep *serviceReport) bool {
	today, err := time.Parse(gtfsDateLayout, ix.ServiceDate(r.now()))
	if err != nil {
		return false
	}
	return date < today.AddDate(0, 0, -1).Format(gtfsDateLayout) && r.settled(ix, date, rep)
}

// storedDays returns the totals kept for the days from first to last, by date
// YYYY-MM-DD. A day judged by another on-time window than the reporter's, or
// added up in another shape than dayTotalsVersion, is left out, to be worked
// out again and replaced.
func (r *serviceReporter) storedDays(ctx context.Context, first, last time.Time) (map[string]dayTotals, error) {
	days, err := r.store.ListServiceDays(ctx, first, last)
	if err != nil {
		return nil, err
	}
	out := make(map[string]dayTotals, len(days))
	for _, d := range days {
		if d.OnTimeEarly == r.settings.onTimeEarly && d.OnTimeLate == r.settings.onTimeLate && d.Totals.Version == dayTotalsVersion {
			out[d.Totals.Date] = d.Totals
		}
	}
	return out, nil
}

// cachedLocked returns the report kept for date. Asking with a load of the
// schedule other than the one the kept reports were worked out against
// empties the cache first. The caller holds r.mu.
func (r *serviceReporter) cachedLocked(load scheduleLoad, date string) (*serviceReport, bool) {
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
func (r *serviceReporter) keepLocked(load scheduleLoad, date string, rep *serviceReport) {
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
func (r *serviceReporter) compute(ctx context.Context, ix *rider.Index, day time.Time) (*serviceReport, error) {
	date := day.Format(gtfsDateLayout)
	from, err := rider.ServiceDayStart(day.AddDate(0, 0, -1).Format(gtfsDateLayout), ix.Timezone())
	if err != nil {
		return nil, err
	}
	to, err := rider.ServiceDayStart(day.AddDate(0, 0, 2).Format(gtfsDateLayout), ix.Timezone())
	if err != nil {
		return nil, err
	}
	started, err := r.store.ListTripsStartedBetween(ctx, from, to)
	if err != nil {
		return nil, err
	}

	runs := make(map[string][]TripSummary)
	runIDs := make([]int64, 0, len(started))
	for _, t := range started {
		trip, ok := ix.Trip(t.GtfsTripID)
		if !ok {
			continue
		}
		if runDate, ok := runServiceDate(ix, trip, t.StartTime); ok && runDate == date {
			runs[trip.ID] = append(runs[trip.ID], t)
			runIDs = append(runIDs, t.ID)
		}
	}

	// A day with no runs has no trails to read.
	var runTrails map[int64][]LocationPoint
	if len(runIDs) > 0 {
		runTrails, err = r.store.ListTrails(ctx, runIDs)
		if err != nil {
			return nil, err
		}
	}
	trails := make(map[string][][]LocationPoint, len(runs))
	for tripID, tripRuns := range runs {
		for _, t := range tripRuns {
			trails[tripID] = append(trails[tripID], runTrails[t.ID])
		}
	}
	return buildServiceReport(ix, day, runs, trails, r.settings)
}

// buildServiceReport is a day's report from the driver trips that ran its
// scheduled trips and the trail of each, both keyed by GTFS trip id, a trip's
// trails in the order of its runs.
func buildServiceReport(ix *rider.Index, day time.Time, runs map[string][]TripSummary, trails map[string][][]LocationPoint, s reportSettings) (*serviceReport, error) {
	date := day.Format(gtfsDateLayout)
	dayStart, err := rider.ServiceDayStart(date, ix.Timezone())
	if err != nil {
		return nil, err
	}
	rep := &serviceReport{
		Date:         day.Format(reportDateLayout),
		Timezone:     ix.Timezone().String(),
		OnTimeEarlyS: int(s.onTimeEarly / time.Second),
		OnTimeLateS:  int(s.onTimeLate / time.Second),
		Routes:       make([]routeReport, 0),
		serviceEnds:  dayStart,
		location:     ix.Timezone(),
	}

	for _, route := range ix.Routes() {
		scheduled := ix.TripsOnRoute(route.ID, date)
		if len(scheduled) == 0 {
			continue
		}
		row := routeReport{
			RouteID:   route.ID,
			ShortName: route.ShortName,
			LongName:  route.LongName,
			Trips:     make([]tripReport, 0, len(scheduled)),
		}
		var counts stopCounts
		for _, trip := range scheduled {
			if trip.InFrequencies() {
				tr := newFrequencyTripReport(trip, dayStart, runs[trip.ID])
				if ends := tr.ScheduledArrival; ends.After(rep.serviceEnds) {
					rep.serviceEnds = ends
				}
				row.TripsScheduled += tr.Frequencies.RunsScheduled
				row.TripsRun += tr.Frequencies.RunsRun
				row.Trips = append(row.Trips, tr)
				continue
			}
			tr := newTripReport(trip, dayStart, runs[trip.ID])
			if ends := tr.ScheduledArrival; ends.After(rep.serviceEnds) {
				rep.serviceEnds = ends
			}
			row.TripsScheduled++
			if len(tr.Runs) > 0 {
				row.TripsRun++
				eval := evaluateRuns(trip, dayStart, trails[trip.ID], s)
				tr.setEvaluation(eval)
				counts.merge(eval.counts)
			}
			row.Trips = append(row.Trips, tr)
		}
		row.StopsOnTime, row.StopsEarly, row.StopsLate, row.StopsUnknown = counts.onTime, counts.early, counts.late, counts.unknown
		row.OnTimePercent, row.UnknownPercent = counts.onTimePercent(), counts.unknownPercent()
		row.Gaps = routeGaps(rep, scheduled, dayStart, runs, trails, s)
		rep.Routes = append(rep.Routes, row)
	}
	return rep, nil
}

func newTripReport(trip *rider.TripInfo, dayStart time.Time, runs []TripSummary) tripReport {
	first, last := trip.StopTimes[0], trip.StopTimes[len(trip.StopTimes)-1]
	tr := tripReport{
		GtfsTripID:         trip.ID,
		Headsign:           trip.Headsign,
		ScheduledDeparture: dayStart.Add(first.Departure),
		ScheduledArrival:   dayStart.Add(last.Arrival),
		Runs:               make([]tripRun, 0, len(runs)),
	}
	for _, t := range runs {
		tr.Runs = append(tr.Runs, tripRun{ID: t.ID, VehicleID: t.VehicleID, VehicleLabel: t.VehicleLabel, DriverName: t.DriverName})
	}
	return tr
}

// newFrequencyTripReport is a trip that frequencies.txt runs, with the driver
// trips that ran it on the service day starting at dayStart. Its stop times
// are only the pattern each run follows, so no stop is judged against them,
// as the trip page and the feed's schedule deviation judge none. It counts
// the runs its windows schedule and those a driver ran.
func newFrequencyTripReport(trip *rider.TripInfo, dayStart time.Time, runs []TripSummary) tripReport {
	tr := newTripReport(trip, dayStart, runs)
	rows := trip.Frequencies()
	f := &tripFrequencies{Windows: make([]frequencyWindow, 0, len(rows))}
	for _, row := range rows {
		f.Windows = append(f.Windows, frequencyWindow{
			Start: dayStart.Add(row.StartTime), End: dayStart.Add(row.EndTime),
			HeadwayS: int(row.Headway / time.Second), ExactTimes: row.ExactTimes,
		})
	}
	starts := make([]time.Time, 0, len(runs))
	for _, t := range runs {
		starts = append(starts, t.StartTime)
	}
	slots := scheduledRuns(rows, dayStart)
	filled := fillRuns(slots, starts)
	tr.slots = make([]runSlot, 0, len(slots))
	for i, at := range slots {
		tr.slots = append(tr.slots, runSlot{at: at, run: filled[i]})
		if filled[i] {
			f.RunsRun++
		}
	}
	f.RunsScheduled = len(slots)
	tr.Frequencies = f
	if len(slots) > 0 {
		pattern := trip.StopTimes[len(trip.StopTimes)-1].Arrival - trip.StopTimes[0].Departure
		tr.ScheduledDeparture = slots[0]
		tr.ScheduledArrival = slots[len(slots)-1].Add(pattern)
	}
	return tr
}

// scheduledRuns are when the runs rows schedule on the service day starting
// at dayStart leave the first stop, in time order: one every headway from a
// row's start_time up to but not including its end_time. A row with no
// headway is one run at its start_time, as rider.TripInfo.Run reads it.
func scheduledRuns(rows []rider.Frequency, dayStart time.Time) []time.Time {
	out := make([]time.Time, 0)
	for _, row := range rows {
		if row.Headway <= 0 {
			out = append(out, dayStart.Add(row.StartTime))
			continue
		}
		for at := row.StartTime; at < row.EndTime; at += row.Headway {
			out = append(out, dayStart.Add(at))
		}
	}
	slices.SortFunc(out, time.Time.Compare)
	return out
}

// fillRuns says which of slots, the runs a trip's windows schedule in time
// order, a driver ran. Each run of starts, earliest first, fills the free slot
// nearest its start, the earlier of two as near. So a run that left late or
// early still counts in the hour it was due, two runs close together count
// twice, and a run beyond those the windows schedule fills none: a trip is
// never run more than scheduled, as a timetabled trip run twice counts once.
func fillRuns(slots, starts []time.Time) []bool {
	filled := make([]bool, len(slots))
	for _, start := range slices.SortedFunc(slices.Values(starts), time.Time.Compare) {
		best := -1
		for i, at := range slots {
			if !filled[i] && (best < 0 || at.Sub(start).Abs() < slots[best].Sub(start).Abs()) {
				best = i
			}
		}
		if best >= 0 {
			filled[best] = true
		}
	}
	return filled
}

// scheduledBy is how many of tr's runs were due to leave the first stop by
// t: each run of a trip in frequencies.txt, or a timetabled trip once.
func (tr tripReport) scheduledBy(t time.Time) int {
	if tr.Frequencies == nil {
		if tr.ScheduledDeparture.After(t) {
			return 0
		}
		return 1
	}
	n := 0
	for _, slot := range tr.slots {
		if !slot.at.After(t) {
			n++
		}
	}
	return n
}

// runBy is how many of the runs scheduledBy counts a driver has run: the
// trips run "of those due to have left by now", as the Overview's Trips today
// tile says. A trip a driver starts before it is due counts once it is due,
// so the tile never reads more trips run than scheduled.
func (tr tripReport) runBy(t time.Time) int {
	if tr.Frequencies == nil {
		if len(tr.Runs) == 0 || tr.ScheduledDeparture.After(t) {
			return 0
		}
		return 1
	}
	n := 0
	for _, slot := range tr.slots {
		if slot.run && !slot.at.After(t) {
			n++
		}
	}
	return n
}

func (tr *tripReport) setEvaluation(eval runEvaluation) {
	tr.DepartureDeviationS = durationSeconds(eval.departure)
	tr.ArrivalDeviationS = durationSeconds(eval.arrival)
	tr.StopsOnTime, tr.StopsEarly, tr.StopsLate, tr.StopsUnknown = eval.counts.onTime, eval.counts.early, eval.counts.late, eval.counts.unknown
	tr.OnTimePercent, tr.UnknownPercent = eval.counts.onTimePercent(), eval.counts.unknownPercent()
}

func durationSeconds(d *time.Duration) *int {
	if d == nil {
		return nil
	}
	s := int(*d / time.Second)
	return &s
}

// runServiceDate is the service date, YYYYMMDD, of the run of trip that a
// driver who started it at start was driving: of the days around start's
// calendar day that the trip runs on, the one whose run, from first departure
// to last arrival, is nearest start. A run after midnight on a service day
// that began the evening before is one; so is a driver starting the first
// run of the day a little before midnight. ok is false when no run of the
// trip is within maxRunGap of start: a trip driven on a holiday it does not
// run on is not the next day's run.
//
// A trip in frequencies.txt runs all day from a pattern of one run, so its
// run is dated by the window that holds its start (rider.Index.RunServiceDate)
// rather than by the pattern: a run at 20:00 of a pattern from 06:00 to 06:10
// is that day's, not the next morning's. ok is false when the trip does not
// run on that date.
func runServiceDate(ix *rider.Index, trip *rider.TripInfo, start time.Time) (string, bool) {
	if trip.InFrequencies() {
		date := ix.RunServiceDate(trip, start)
		if !ix.ActiveOn(trip, date) {
			return "", false
		}
		return date, true
	}
	y, m, d := start.In(ix.Timezone()).Date()
	calendarDay := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)

	best, bestGap := "", time.Duration(0)
	for _, offset := range []int{-1, 0, 1} {
		date := calendarDay.AddDate(0, 0, offset).Format(gtfsDateLayout)
		if !ix.ActiveOn(trip, date) {
			continue
		}
		dayStart, err := rider.ServiceDayStart(date, ix.Timezone())
		if err != nil {
			continue
		}
		if gap := scheduledRunGap(trip, dayStart, start); gap <= maxRunGap && (best == "" || gap < bestGap) {
			best, bestGap = date, gap
		}
	}
	return best, best != ""
}

// scheduledRunGap is how far t is from trip's run on the service day starting
// at dayStart: zero during it, otherwise the time to its first departure or
// since its last arrival.
func scheduledRunGap(trip *rider.TripInfo, dayStart, t time.Time) time.Duration {
	first := dayStart.Add(trip.StopTimes[0].Departure)
	last := dayStart.Add(trip.StopTimes[len(trip.StopTimes)-1].Arrival)
	switch {
	case t.Before(first):
		return first.Sub(t)
	case t.After(last):
		return t.Sub(last)
	}
	return 0
}
