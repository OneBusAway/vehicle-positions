package admin

import (
	"context"
	"errors"
	"net/url"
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
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// analyticsFigures are the parts of the Analytics page worked out from its
// days, the ones the kept totals must give the same as the live reports.
func analyticsFigures(data map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{})
	for _, k := range []string{"Headline", "Lede", "Routes", "Metrics", "Trend", "Tiles", "Hours", "Histogram", "HistogramLeftOut", "Compare"} {
		out[k] = data[k]
	}
	return out
}

// TestReportsPage_KeptDaysGiveTheLiveNumbers: every view of the page gives
// the same figures from the kept totals as it does working the days out.
func TestReportsPage_KeptDaysGiveTheLiveNumbers(t *testing.T) {
	for _, query := range []string{
		"date=2026-09-02", "date=2026-09-02&days=28", "date=2026-09-02&range=day",
		"date=2026-09-02&metric=late", "date=2026-09-02&metric=no_report&compare=off", "date=2026-09-01&days=28&metric=trips_run",
	} {
		t.Run(query, func(t *testing.T) {
			r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
			live, status := reportsView(t, r, query)
			require.Equal(t, 200, status)
			require.NotZero(t, store.Saves)
			reads := store.Reads

			restarted := reporting.NewServiceReporter(store, r.Index, reportertest.Settings)
			restarted.SetClock(r.Now)
			kept, _ := reportsView(t, restarted, query)
			assert.Equal(t, reads, store.Reads, "the days came from the store")
			assert.Equal(t, analyticsFigures(live), analyticsFigures(kept))
		})
	}
}

// TestReportsPage_TodayAndYesterdayStayLive: a period ending today reads its
// past days from the store and works out yesterday and today again.
func TestReportsPage_TodayAndYesterdayStayLive(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	reportsView(t, r, "date=2026-09-04&compare=off")
	assert.Equal(t, []string{"2026-08-29", "2026-08-30", "2026-08-31", "2026-09-01", "2026-09-02"}, reportertest.KeptDates(store))

	restarted := reporting.NewServiceReporter(store, r.Index, reportertest.Settings)
	restarted.SetClock(r.Now)
	reads := store.Reads
	reportsView(t, restarted, "date=2026-09-04&compare=off")
	assert.Equal(t, reads+2, store.Reads, "yesterday and today, worked out again")
}

// TestReportsPage_AReloadedScheduleKeepsTheKeptDays: a kept day stays judged
// against the timetable it ran to; a schedule reload empties the reporter's
// memory but does not work the day out again.
func TestReportsPage_AReloadedScheduleKeepsTheKeptDays(t *testing.T) {
	// The reporter reads the schedule through ix, so setting it is a reload.
	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	store := &reportertest.Store{Trips: trips, Trails: trails}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	before, _ := reportsView(t, r, "date=2026-09-02&compare=off")
	reads, saves := store.Reads, store.Saves

	ix = reportingtest.RefreshedReportFixtureIndex(t)
	after, _ := reportsView(t, r, "date=2026-09-02&compare=off")
	assert.Equal(t, reads, store.Reads)
	assert.Equal(t, saves, store.Saves)
	assert.Equal(t, analyticsFigures(before), analyticsFigures(after))
}

// TestReportsPage_ALateReportLeavesAKeptDay: points that come in after a day
// was kept do not change it.
func TestReportsPage_ALateReportLeavesAKeptDay(t *testing.T) {
	r, store, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	before, _ := reportsView(t, r, "date=2026-09-02&range=day")
	require.Contains(t, reportertest.KeptDates(store), "2026-09-02")

	// A run of a trip nobody ran that day, which its phone only now uploads.
	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	var notRun *rider.TripInfo
	for _, route := range rep.Routes {
		for _, trip := range route.Trips {
			if len(trip.Runs) == 0 && notRun == nil {
				notRun = ridertest.MustTrip(t, ix, trip.GtfsTripID)
			}
		}
	}
	require.NotNil(t, notRun)
	first, last := notRun.StopTimes[0].Departure, notRun.StopTimes[len(notRun.StopTimes)-1].Arrival
	store.Mu.Lock()
	store.Trips = append(store.Trips, model.TripSummary{
		ID: 900, VehicleID: "bus-late", RouteID: notRun.RouteID, GtfsTripID: notRun.ID,
		StartTime: reportingtest.ReportDayStart.Add(first - time.Minute), Status: "completed",
	})
	store.Trails[900] = reportingtest.DriveTrip(notRun, reportingtest.ReportDayStart, []reportingtest.ReportLeg{{At: first - time.Minute, Along: 0}, {At: first, Along: 0}, {At: last, Along: notRun.Shape.Length}}, nil)
	store.Mu.Unlock()

	restarted := reporting.NewServiceReporter(store, r.Index, reportertest.Settings)
	restarted.SetClock(r.Now)
	after, _ := reportsView(t, restarted, "date=2026-09-02&range=day")
	assert.Equal(t, analyticsFigures(before), analyticsFigures(after))

	// Worked out again, the day would count the late run.
	fresh := reporting.NewServiceReporter(&reportertest.Store{Trips: store.Trips, Trails: store.Trails}, r.Index, reportertest.Settings)
	fresh.SetClock(r.Now)
	relive, _ := reportsView(t, fresh, "date=2026-09-02&range=day")
	assert.NotEqual(t, analyticsFigures(before), analyticsFigures(relive))
}

// TestServiceReporter_ALateRunStaysOutOfAKeptDayAskedForAgain: a run uploaded
// after its day was kept is not in the kept totals, and a request for that
// one day after a restart, which counts it, does not put it there.
func TestServiceReporter_ALateRunStaysOutOfAKeptDayAskedForAgain(t *testing.T) {
	r, store, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	before, _ := reportsView(t, r, "date=2026-09-02&range=day")
	require.Contains(t, reportertest.KeptDates(store), "2026-09-02")
	kept := store.Days["2026-09-02"]

	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	var notRun *rider.TripInfo
	for _, route := range rep.Routes {
		for _, trip := range route.Trips {
			if len(trip.Runs) == 0 && notRun == nil {
				notRun = ridertest.MustTrip(t, ix, trip.GtfsTripID)
			}
		}
	}
	require.NotNil(t, notRun, "the fixture has a trip nobody ran")
	first, last := notRun.StopTimes[0].Departure, notRun.StopTimes[len(notRun.StopTimes)-1].Arrival
	store.Mu.Lock()
	store.Trips = append(store.Trips, model.TripSummary{
		ID: 900, VehicleID: "bus-late", RouteID: notRun.RouteID, GtfsTripID: notRun.ID,
		StartTime: reportingtest.ReportDayStart.Add(first - time.Minute), Status: "completed",
	})
	store.Trails[900] = reportingtest.DriveTrip(notRun, reportingtest.ReportDayStart, []reportingtest.ReportLeg{{At: first - time.Minute, Along: 0}, {At: first, Along: 0}, {At: last, Along: notRun.Shape.Length}}, nil)
	store.Mu.Unlock()

	restarted := reporting.NewServiceReporter(store, r.Index, reportertest.Settings)
	restarted.SetClock(r.Now)
	again, err := restarted.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	restarted.WaitForSaves()
	require.NotEqual(t, reporting.NewDayTotals(rep, reportertest.Settings), reporting.NewDayTotals(again, reportertest.Settings),
		"worked out again, the day counts the late run")

	assert.Equal(t, kept, store.Days["2026-09-02"], "the kept row is as it was")
	after, _ := reportsView(t, restarted, "date=2026-09-02&range=day")
	assert.Equal(t, analyticsFigures(before), analyticsFigures(after))
}

// TestReportsPage_AnotherOnTimeWindowWorksTheDaysOutAgain: a kept day judged
// by another window is worked out again under the new one and replaced.
func TestReportsPage_AnotherOnTimeWindowWorksTheDaysOutAgain(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	reportsView(t, r, "date=2026-09-02&range=day")
	reads, saves := store.Reads, store.Saves

	strict := reportertest.Settings
	strict.OnTimeLate = time.Minute
	again := reporting.NewServiceReporter(store, r.Index, strict)
	again.SetClock(r.Now)
	data, _ := reportsView(t, again, "date=2026-09-02&range=day")
	assert.Equal(t, reads+1, store.Reads)
	assert.Equal(t, saves+1, store.Saves)
	assert.Equal(t, time.Minute, store.Days["2026-09-02"].OnTimeLate)
	assert.Equal(t, "1 min", data["OnTimeLate"])
}

// TestReportsPage_FillsMissingDaysOnce: the days before the store kept any
// are worked out on the first look at them and kept; a second look, or two
// at once, works none out again and keeps each day once.
func TestReportsPage_FillsMissingDaysOnce(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q, _ := url.ParseQuery("date=2026-09-02")
			_, _, err := reportsPageView(context.Background(), r, &overviewReports{}, q)
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	r.WaitForSaves()
	assert.Len(t, reportertest.KeptDates(store), 14, "the 7 days and the 7 before them")
	assert.Equal(t, 14, store.Saves, "each kept once")
	reads := store.Reads

	reportsView(t, r, "date=2026-09-02")
	assert.Equal(t, reads, store.Reads)
	assert.Equal(t, 14, store.Saves)
}

func TestReportsPage_AKeptDaysReadThatFails(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	store.DaysErr = errors.New("database down")
	q, _ := url.ParseQuery("date=2026-09-02")
	_, _, err := reportsPageView(context.Background(), r, &overviewReports{}, q)
	assert.ErrorIs(t, err, store.DaysErr)
}

// The page opens on the days the warmer kept, and works out only yesterday
// and today.
func TestReportsPage_OpensOnTheDaysTheWarmerKept(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	// A warmer warms once as it starts, keeping each day before the next.
	w := reporting.StartReportWarmer(r, time.Hour)
	require.Eventually(t, func() bool { return slices.Equal(reportertest.WarmedDays(), reportertest.KeptDates(store)) }, 5*time.Second, time.Millisecond,
		"the longest period and the one before, to the day before yesterday")
	w.Stop()
	r.WaitForSaves()

	reads := store.Reads
	reportsView(t, r, "date=2026-09-03&days=28")
	assert.Equal(t, reads+1, store.Reads, "yesterday only")
}
