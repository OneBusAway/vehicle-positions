package reporting_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// TestServiceReporter_KeepsDaysOlderThanYesterday: a settled day older than
// yesterday is saved once, as the totals of its report. Yesterday and today
// are worked out each time they are not cached, never kept.
func TestServiceReporter_KeepsDaysOlderThanYesterday(t *testing.T) {
	// The fixture clock is on 4 September: today; the 3rd is yesterday.
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	_, err = r.Report(context.Background(), "2026-09-03")
	require.NoError(t, err)
	_, err = r.Report(context.Background(), "2026-09-04")
	require.NoError(t, err)
	r.WaitForSaves()

	assert.Equal(t, []string{"2026-09-02"}, reportertest.KeptDates(store))
	kept := store.Days["2026-09-02"]
	assert.Equal(t, reporting.NewDayTotals(rep, reportertest.Settings), kept.Totals)
	assert.Equal(t, reportertest.Settings.OnTimeEarly, kept.OnTimeEarly)
	assert.Equal(t, reportertest.Settings.OnTimeLate, kept.OnTimeLate)

	_, err = r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	r.WaitForSaves()
	assert.Equal(t, 1, store.Saves, "saved once, then served from memory")
}

// TestServiceReporter_ADayAskedForAgainLeavesItsKeptRow: a kept day does not
// change. A request for that one day works it out again once a schedule
// reload has emptied the memory, and must not save what it finds over the row.
func TestServiceReporter_ADayAskedForAgainLeavesItsKeptRow(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	_, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	r.WaitForSaves()
	require.Equal(t, []string{"2026-09-02"}, reportertest.KeptDates(store))
	require.Equal(t, 1, store.Saves)

	refreshed := reportingtest.RefreshedReportFixtureIndex(t)
	r.SetIndex(func() *rider.Index { return refreshed })
	_, err = r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	r.WaitForSaves()
	assert.Equal(t, 1, store.Saves, "worked out again after the reload, and not saved again")
}

// TestServiceReporter_ADayThatCannotBeReadIsNotSavedOver: when the store
// cannot say whether the day is kept, it is not saved, since saving might
// replace a kept row; the read reports the error, as a failed save does.
func TestServiceReporter_ADayThatCannotBeReadIsNotSavedOver(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	store.Mu.Lock()
	store.DaysErr = errors.New("database is away")
	store.Mu.Unlock()

	rep, read, err := r.ReportRead(context.Background(), "2026-09-02")
	require.NoError(t, err, "the day is still served")
	require.NotNil(t, rep)
	require.NotNil(t, read)
	<-read.Saved()
	assert.Error(t, read.SaveErr())
	assert.Zero(t, store.Saves)
}

// The requests waiting for a day get it as soon as it is worked out, while
// its totals are still being saved; and the save goes on after they leave.
func TestServiceReporter_SavesAfterTheWaitersHaveTheDay(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	gate := make(chan struct{})
	store.SaveGate = gate

	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() {
		_, err := r.Report(ctx, "2026-09-02")
		got <- err
	}()
	select {
	case err := <-got:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		close(gate)
		require.FailNow(t, "the request waited for the save")
	}
	// The request is over; the save it set off is not.
	cancel()
	close(gate)
	r.WaitForSaves()
	assert.Equal(t, []string{"2026-09-02"}, reportertest.KeptDates(store))
	assert.Equal(t, []error{nil}, store.SaveCtxErr, "saved on a context the request does not end")
}

func TestServiceReporter_StopWaitsForBackgroundSave(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	gate := make(chan struct{})
	var releaseOnce sync.Once
	releaseSave := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(releaseSave)
	started := make(chan struct{}, 1)
	store.SaveGate = gate
	store.SaveStarted = started

	_, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		releaseSave()
		require.FailNow(t, "the service-day save did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	err = r.Stop(ctx)
	cancel()
	require.ErrorIs(t, err, context.DeadlineExceeded, "Stop must wait while the detached save is still running")

	releaseSave()
	require.NoError(t, r.Stop(context.Background()), "a later Stop can wait for the same shutdown")
	assert.Equal(t, []string{"2026-09-02"}, reportertest.KeptDates(store))
	_, err = r.Report(context.Background(), "2026-09-02")
	assert.ErrorIs(t, err, reporting.ErrReporterStopped)
}

func TestServiceReporter_StopCancelsReadersAndRejectsNewReports(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	store := reportertest.NewHeldStore(ix)
	r := reportertest.NewHeldReporter(store, ix)
	got := make(chan error, 1)
	go func() {
		_, err := r.Report(context.Background(), "2026-09-02")
		got <- err
	}()

	require.Eventually(t, func() bool {
		return slices.Equal([]string{"2026-09-02"}, store.HeldDays())
	}, 5*time.Second, time.Millisecond, "the report reader should be held in the store")

	require.NoError(t, r.Stop(context.Background()))
	assert.ErrorIs(t, <-got, context.Canceled, "Stop cancels the in-flight calculation")
	_, err := r.Report(context.Background(), "2026-09-02")
	assert.ErrorIs(t, err, reporting.ErrReporterStopped)
	assert.Empty(t, store.HeldDays())
}

func TestServiceReporter_StopWaitsForReaderAfterItsLastWaiterLeaves(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	store := &blockedTripsStore{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	releaseRead := func() { releaseOnce.Do(func() { close(store.release) }) }
	t.Cleanup(releaseRead)
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })

	requestCtx, cancelRequest := context.WithCancel(context.Background())
	requestDone := make(chan error, 1)
	go func() {
		_, err := r.Report(requestCtx, "2026-09-02")
		requestDone <- err
	}()
	select {
	case <-store.started:
	case <-time.After(5 * time.Second):
		releaseRead()
		cancelRequest()
		require.FailNow(t, "the report reader did not reach the store")
	}

	cancelRequest()
	require.ErrorIs(t, <-requestDone, context.Canceled)
	assert.Zero(t, r.Waiting("2026-09-02"), "the cancelled waiter has left the reading map")

	stopCtx, cancelStop := context.WithTimeout(context.Background(), 25*time.Millisecond)
	err := r.Stop(stopCtx)
	cancelStop()
	require.ErrorIs(t, err, context.DeadlineExceeded, "Stop must include readers no longer present in reading")

	releaseRead()
	require.NoError(t, r.Stop(context.Background()))
}

type blockedTripsStore struct {
	reporting.ServiceReportStore
	started chan struct{}
	release chan struct{}
}

func (s *blockedTripsStore) ListTripsStartedBetween(ctx context.Context, _, _ time.Time) ([]model.TripSummary, error) {
	close(s.started)
	<-s.release
	return nil, ctx.Err()
}

func TestServiceReporter_WarmKeepsTheDaysThePageOpensOn(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	before := time.Date(2026, 8, 20, 0, 0, 0, 0, time.UTC)
	require.NoError(t, store.SaveServiceDay(context.Background(), reporting.StoredServiceDay{
		Date: before, OnTimeEarly: reportertest.Settings.OnTimeEarly, OnTimeLate: reportertest.Settings.OnTimeLate,
		Totals: reporting.DayTotals{Version: reportertest.TotalsVersion, Routes: make([]reporting.RouteDayTotals, 0), Arrivals: make([]reporting.ArrivalMinute, 0)},
	}))

	require.NoError(t, r.Warm(context.Background()))
	r.WaitForSaves()
	assert.Equal(t, reportertest.WarmedDays(), reportertest.KeptDates(store), "the longest period and the one before, to the day before yesterday")
	assert.Equal(t, 54, store.Reads, "every one of them but the day already kept")

	require.NoError(t, r.Warm(context.Background()))
	assert.Equal(t, 54, store.Reads, "warmed again, nothing is missing")
}

// Warming takes one of the reporter's two slots at a time, newest day first,
// so a page always has the other.
func TestServiceReporter_WarmTakesOneSlot(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	store := reportertest.NewHeldStore(ix)
	r := reportertest.NewHeldReporter(store, ix)
	done := make(chan error, 1)
	go func() { done <- r.Warm(context.Background()) }()

	for _, day := range []string{"2026-09-29", "2026-09-28", "2026-09-27"} {
		require.Eventually(t, func() bool { return slices.Equal([]string{day}, store.HeldDays()) }, 5*time.Second, time.Millisecond)
		assert.Never(t, func() bool { return len(store.HeldDays()) > 1 }, 50*time.Millisecond, time.Millisecond)
		store.Release(day)
	}
	for _, d := range warmedHeldDays() {
		store.Release(d)
	}
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "warm did not finish")
	}
	assert.Equal(t, 1, store.MostHeld)
}

// warmedHeldDays are the days the held reporter, whose service date is 1
// October, warms: 6 August to 29 September.
func warmedHeldDays() []string {
	days := make([]string, 0, 55)
	for d := time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC); !d.After(time.Date(2026, 9, 29, 0, 0, 0, 0, time.UTC)); d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format(reporting.ReportDateLayout))
	}
	return days
}

func TestReportWarmer_StopCancelsTheDayUnderWay(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	store := reportertest.NewHeldStore(ix)
	w := reporting.StartReportWarmer(reportertest.NewHeldReporter(store, ix), time.Hour)
	require.Eventually(t, func() bool { return len(store.HeldDays()) == 1 }, 5*time.Second, time.Millisecond)

	stopped := make(chan struct{})
	go func() {
		w.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Stop waited for the day under way")
	}
	assert.Eventually(t, func() bool { return len(store.HeldDays()) == 0 }, 5*time.Second, time.Millisecond, "its read was cancelled")
	assert.Len(t, store.ReadDays(), 1, "and no day was started after")
	w.Stop()
}

// The warmer warms at start, and again only once the schedule is reloaded or
// the service date moves on.
func TestReportWarmer_WarmsAgainAfterAReload(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	var mu sync.Mutex
	index := r.Index()
	r.SetIndex(func() *rider.Index {
		mu.Lock()
		defer mu.Unlock()
		return index
	})
	w := reporting.StartReportWarmer(r, 5*time.Millisecond)
	t.Cleanup(w.Stop)
	require.Eventually(t, func() bool { return len(reportertest.KeptDates(store)) == 55 }, 5*time.Second, time.Millisecond)

	store.Mu.Lock()
	delete(store.Days, "2026-08-20")
	store.Mu.Unlock()
	assert.Never(t, func() bool { return len(reportertest.KeptDates(store)) == 55 }, 100*time.Millisecond, time.Millisecond,
		"the same schedule and day: nothing to warm")

	refreshed := reportingtest.RefreshedReportFixtureIndex(t)
	mu.Lock()
	index = refreshed
	mu.Unlock()
	require.Eventually(t, func() bool { return len(reportertest.KeptDates(store)) == 55 }, 5*time.Second, time.Millisecond,
		"a reloaded schedule is warmed again")
}

// daysFrom are the dates from first to last, YYYY-MM-DD.
func daysFrom(first, last string) []string {
	from, _ := time.Parse(reporting.ReportDateLayout, first)
	to, _ := time.Parse(reporting.ReportDateLayout, last)
	days := make([]string, 0)
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format(reporting.ReportDateLayout))
	}
	return days
}

// With LOCATION_RETENTION_PERIOD shorter than the 56 days, the warmer stops
// at the pruner's cutoff: it neither works out nor keeps a day whose reports
// the pruner has been deleting, and whose row it would delete again.
func TestServiceReporter_WarmStopsAtTheRetentionCutoff(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	// 12:00 PDT on 4 September less 20 days is 12:00 on 15 August, so 16
	// August is the first day the pruner has deleted none of.
	r.SetRetention(20 * 24 * time.Hour)

	require.NoError(t, r.Warm(context.Background()))
	r.WaitForSaves()
	assert.Equal(t, daysFrom("2026-08-16", "2026-09-02"), reportertest.KeptDates(store))
	assert.Equal(t, 18, store.Reads, "no day before the cutoff is asked for")
}

// A day whose totals fail to save leaves the pass incomplete, and the next
// pass keeps it. 15 July is among the last days a pass works out, so it is
// still in memory then, and kept without being worked out again.
func TestServiceReporter_WarmKeepsADayItFailedToSave(t *testing.T) {
	captureReportLogs(t)
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	store.SaveFails = map[string]error{"2026-07-15": errors.New("database down")}

	err := r.Warm(context.Background())
	require.ErrorContains(t, err, "2026-07-15: database down")
	assert.NotContains(t, reportertest.KeptDates(store), "2026-07-15")
	assert.Len(t, reportertest.KeptDates(store), 54, "the other days are kept")
	reads := store.Reads

	store.Mu.Lock()
	store.SaveFails = nil
	store.Mu.Unlock()
	require.NoError(t, r.Warm(context.Background()))
	assert.Equal(t, reportertest.WarmedDays(), reportertest.KeptDates(store))
	assert.Equal(t, reads, store.Reads, "kept from memory, not worked out again")
}

// A day that fails to work out does not stop the older days behind it.
func TestServiceReporter_WarmGoesOnPastADayThatFails(t *testing.T) {
	captureReportLogs(t)
	r, store, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	// The trips read for 21 August start from the day before's start.
	from, err := rider.ServiceDayStart("20260820", ix.Timezone())
	require.NoError(t, err)
	store.ReadFails = map[time.Time]error{from: errors.New("statement timeout")}

	err = r.Warm(context.Background())
	require.ErrorContains(t, err, "2026-08-21: statement timeout")
	r.WaitForSaves()
	kept := reportertest.KeptDates(store)
	assert.NotContains(t, kept, "2026-08-21")
	assert.Subset(t, kept, daysFrom("2026-07-10", "2026-08-20"), "every older day is warmed")
	assert.Len(t, kept, 54)
}

// An incomplete pass is tried again at the warmer's next check, though the
// schedule and the day are the same.
func TestReportWarmer_TriesAnIncompletePassAgain(t *testing.T) {
	captureReportLogs(t)
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	store.SaveFails = map[string]error{"2026-07-15": errors.New("database down")}
	w := reporting.StartReportWarmer(r, 5*time.Millisecond)
	t.Cleanup(w.Stop)
	require.Eventually(t, func() bool { return len(reportertest.KeptDates(store)) == 54 }, 5*time.Second, time.Millisecond)

	store.Mu.Lock()
	store.SaveFails = nil
	store.Mu.Unlock()
	require.Eventually(t, func() bool { return slices.Contains(reportertest.KeptDates(store), "2026-07-15") }, 5*time.Second, time.Millisecond)
}

// captureReportLogs keeps the reporter's log lines out of the test output.
func captureReportLogs(t *testing.T) {
	t.Helper()
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })
}

func TestStartReportWarmerNonPositiveIntervalDoesNotPanic(t *testing.T) {
	reports := reporting.NewServiceReporter(nil, func() *rider.Index { return nil }, reporting.ReportSettings{})
	for _, every := range []time.Duration{0, -time.Minute} {
		t.Run(every.String(), func(t *testing.T) {
			w := reporting.StartReportWarmer(reports, every)
			w.Stop()
		})
	}
}
