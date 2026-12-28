package reporting_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"runtime"
	"strconv"
	"testing"
	"time"
	"weak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

func TestServiceReporter_FixtureDay(t *testing.T) {
	r, _, index := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	assert.Equal(t, "2026-09-02", rep.Date)
	assert.Equal(t, "America/Los_Angeles", rep.Timezone)
	assert.Equal(t, 60, rep.OnTimeEarlyS)
	assert.Equal(t, 300, rep.OnTimeLateS)

	pct := func(p float64) *float64 { return &p }
	// route_sort_order puts R2 first.
	require.Len(t, rep.Routes, 3)
	r2, r1, r3 := rep.Routes[0], rep.Routes[1], rep.Routes[2]
	assert.Equal(t, []string{"R2", "R1", "R3"}, []string{r2.RouteID, r1.RouteID, r3.RouteID})

	// R1: T1, RE, RL, RG and RM ran; RN did not, and neither did T4. T1's run
	// the next morning, and the trips of T2 and of a trip the schedule no
	// longer has, are not this day's.
	assert.Equal(t, 7, r1.TripsScheduled)
	assert.Equal(t, 5, r1.TripsRun)
	assert.Equal(t, [4]int{9, 3, 2, 1}, [4]int{r1.StopsOnTime, r1.StopsEarly, r1.StopsLate, r1.StopsUnknown})
	assert.Equal(t, pct(64.3), r1.OnTimePercent, "9 of the 14 known stops")
	assert.Equal(t, pct(6.7), r1.UnknownPercent, "1 of the 15 stops")
	assert.Equal(t, "1", r1.ShortName)
	assert.Equal(t, "Straight", r1.LongName)

	assert.Equal(t, [2]int{1, 1}, [2]int{r2.TripsScheduled, r2.TripsRun})
	assert.Equal(t, [4]int{4, 0, 0, 0}, [4]int{r2.StopsOnTime, r2.StopsEarly, r2.StopsLate, r2.StopsUnknown})
	assert.Equal(t, pct(100), r2.OnTimePercent)
	assert.Equal(t, pct(0), r2.UnknownPercent)
	assert.Equal(t, [2]int{1, 1}, [2]int{r3.TripsScheduled, r3.TripsRun})
	assert.Equal(t, 5, r3.StopsOnTime)

	ids := make([]string, 0, len(r1.Trips))
	for _, tr := range r1.Trips {
		ids = append(ids, tr.GtfsTripID)
	}
	assert.Equal(t, []string{"T1", "RE", "T4", "RL", "RN", "RG", "RM"}, ids, "first departure order")

	t1 := r1.Trips[0]
	require.Len(t, t1.Runs, 1, "T1 the next morning is the next day's run")
	assert.Equal(t, reporting.TripRun{
		ID: 1, VehicleID: "bus-T1", VehicleLabel: "Bus T1", UserID: 1, DriverName: "Driver T1",
		DepartureDeviationS: t1.DepartureDeviationS, ArrivalDeviationS: t1.ArrivalDeviationS,
		StopsOnTime: t1.StopsOnTime, StopsEarly: t1.StopsEarly, StopsLate: t1.StopsLate, StopsUnknown: t1.StopsUnknown,
	}, t1.Runs[0], "a trip run once: the run has the trip's figures")
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 0, 0)), t1.ScheduledDeparture, 0)
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 10, 0)), t1.ScheduledArrival, 0)
	assert.Equal(t, "North", t1.Headsign)
	require.NotNil(t, t1.DepartureDeviationS)
	require.NotNil(t, t1.ArrivalDeviationS)
	assert.Equal(t, 6, *t1.DepartureDeviationS)
	assert.Equal(t, -16, *t1.ArrivalDeviationS)
	assert.Equal(t, pct(100), t1.OnTimePercent)

	rl := r1.Trips[3]
	assert.Equal(t, [4]int{1, 0, 2, 0}, [4]int{rl.StopsOnTime, rl.StopsEarly, rl.StopsLate, rl.StopsUnknown})
	assert.Equal(t, pct(33.3), rl.OnTimePercent)

	rn := r1.Trips[4]
	assert.NotNil(t, rn.Runs, "a trip not run has no runs, not null ones")
	assert.Empty(t, rn.Runs)
	assert.Nil(t, rn.DepartureDeviationS)
	assert.Nil(t, rn.OnTimePercent)
	assert.Nil(t, rn.UnknownPercent)

	rm := r1.Trips[6]
	require.Len(t, rm.Runs, 1)
	assert.Equal(t, int64(5), rm.Runs[0].ID, "RM ran after midnight, on the calendar day after")
	assert.WithinDuration(t, time.Date(2026, 9, 3, 0, 10, 0, 0, index.Timezone()), rm.ScheduledDeparture, 0)
}

// TestServiceReporter_CalendarDates: on Labor Day calendar_dates takes the
// weekday service off and runs the Saturday one, so the only trip scheduled
// is T2, and no route without service that day is listed.
func TestServiceReporter_CalendarDates(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow.AddDate(0, 0, 10))

	rep, err := r.Report(context.Background(), "2026-09-07")
	require.NoError(t, err)
	require.Len(t, rep.Routes, 1)
	assert.Equal(t, "R1", rep.Routes[0].RouteID)
	assert.Equal(t, 1, rep.Routes[0].TripsScheduled)
	assert.Equal(t, 0, rep.Routes[0].TripsRun)
	assert.Equal(t, "T2", rep.Routes[0].Trips[0].GtfsTripID)
	assert.Nil(t, rep.Routes[0].OnTimePercent)
	assert.Nil(t, rep.Routes[0].UnknownPercent)
}

// TestServiceReporter_KeepsTheRunsOfOneTripApart: two driver trips of T1 on
// the day, one vehicle stopping 400 m along and another starting 600 m along
// just after. The report lists both runs and does not make up a time at ST2,
// which neither was seen passing.
func TestServiceReporter_KeepsTheRunsOfOneTripApart(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	t1 := ridertest.MustTrip(t, ix, "T1")
	run := func(id int64, legs []reportingtest.ReportLeg) (model.TripSummary, []model.LocationPoint) {
		return model.TripSummary{
			ID: id, VehicleID: "bus-" + strconv.FormatInt(id, 10), RouteID: t1.RouteID, GtfsTripID: "T1",
			StartTime: reportingtest.ReportDayStart.Add(legs[0].At), Status: "completed",
		}, reportingtest.DriveTrip(t1, reportingtest.ReportDayStart, legs, nil)
	}
	first, firstTrail := run(1, []reportingtest.ReportLeg{{At: reportingtest.HMS(7, 57, 0), Along: 0}, {At: reportingtest.HMS(8, 0, 0), Along: 0}, {At: reportingtest.HMS(8, 1, 20), Along: 400}})
	second, secondTrail := run(2, []reportingtest.ReportLeg{{At: reportingtest.HMS(8, 1, 30), Along: 600}, {At: reportingtest.HMS(8, 2, 50), Along: t1.Shape.Length}, {At: reportingtest.HMS(8, 5, 0), Along: t1.Shape.Length}})
	store := &reportertest.Store{
		Trips:  []model.TripSummary{first, second},
		Trails: map[int64][]model.LocationPoint{1: firstTrail, 2: secondTrail},
	}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })

	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	for _, route := range rep.Routes {
		for _, trip := range route.Trips {
			if trip.GtfsTripID != "T1" {
				continue
			}
			assert.Len(t, trip.Runs, 2)
			assert.Equal(t, [4]int{1, 1, 0, 1}, [4]int{trip.StopsOnTime, trip.StopsEarly, trip.StopsLate, trip.StopsUnknown})
			return
		}
	}
	t.Fatal("T1 is not in the report")
}

func TestServiceReporter_EmptyDay(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow.AddDate(0, 0, 10))

	// A Sunday: neither the weekday nor the Saturday service runs.
	rep, err := r.Report(context.Background(), "2026-09-06")
	require.NoError(t, err)
	assert.NotNil(t, rep.Routes, "no routes is an empty list, not null")
	assert.Empty(t, rep.Routes)
}

func TestServiceReporter_DefaultsToYesterdayInTheAgencyTimezone(t *testing.T) {
	// 01:30 on 3 September in Los Angeles is already 4 September in UTC.
	now := time.Date(2026, 9, 3, 8, 30, 0, 0, time.UTC)
	r, _, _ := reportertest.NewFixtureReporter(t, now)

	rep, err := r.Report(context.Background(), "")
	require.NoError(t, err)
	assert.Equal(t, "2026-09-02", rep.Date)
}

func TestServiceReporter_Errors(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	for _, bad := range []string{"2026-9-2", "20260902", "2026-02-30", "yesterday", "0000-12-31", "9999-01-01"} {
		_, err := r.Report(context.Background(), bad)
		assert.ErrorIs(t, err, reporting.ErrBadReportDate, bad)
	}
	// The first and last days whose neighbours a GTFS date can still hold.
	for _, edge := range []string{"0001-01-01", "9998-12-31"} {
		_, err := r.Report(context.Background(), edge)
		assert.NoError(t, err, edge)
	}

	dbErr := errors.New("database down")
	store.SetErr(dbErr)
	_, err := r.Report(context.Background(), "2026-09-02")
	assert.ErrorIs(t, err, dbErr)

	store.SetErr(nil)
	trailErr := errors.New("trails timed out")
	store.SetTrailErr(trailErr)
	_, err = r.Report(context.Background(), "2026-09-02")
	assert.ErrorIs(t, err, trailErr)

	noSchedule := reporting.NewServiceReporter(store, func() *rider.Index { return nil }, reportertest.Settings)
	_, err = noSchedule.Report(context.Background(), "2026-09-02")
	assert.ErrorIs(t, err, reporting.ErrNoSchedule)
}

func TestServiceReporter_KeepsPastDays(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	first, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	second, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	assert.Same(t, first, second)
	assert.Equal(t, 1, store.Reads)
}

// TestServiceReporter_APanicWorkingOutADayIsAnError: a day is worked out on a
// goroutine of its own, where a panic would end the server and the live feed
// with it. It comes back as an error to whoever waits, the slot is given back,
// and the next request for the day reads it again.
func TestServiceReporter_APanicWorkingOutADayIsAnError(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	logs := captureLogs(t)
	store.Mu.Lock()
	store.OnRead = func() { panic("boom") }
	store.Mu.Unlock()

	_, err := r.Report(context.Background(), "2026-09-02")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")
	assert.Contains(t, logs.String(), "panic working out a day")

	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err, "the slot was given back, and the day is read again")
	assert.NotNil(t, rep)
}

// TestServiceReporter_ReadsTheTrailsInOneRead: the trails of the day's seven
// runs come from one read, and the three trips that are not the day's are not
// read at all.
func TestServiceReporter_ReadsTheTrailsInOneRead(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	_, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	assert.Equal(t, 1, store.TrailReads)
	assert.ElementsMatch(t, []int64{1, 2, 3, 4, 5, 6, 7}, store.TrailIDs)
}

// TestServiceReporter_ReadsNoTrailsForADayWithoutRuns: a day on which no
// driver ran a scheduled trip has no trails, so the store is not asked for any.
func TestServiceReporter_ReadsNoTrailsForADayWithoutRuns(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	_, err := r.Report(context.Background(), "2026-09-01")
	require.NoError(t, err)
	assert.Equal(t, 1, store.Reads, "the day's trips are still read")
	assert.Zero(t, store.TrailReads)
}

func TestServiceReporter_WorksOutTodayEveryTime(t *testing.T) {
	cases := []struct {
		name string
		now  time.Time
	}{
		{"during the day", time.Date(2026, 9, 2, 15, 0, 0, 0, time.UTC)},
		// 01:10 in Los Angeles: T3 is still running, and the 03:00 cutoff
		// still calls it 2 September.
		{"after midnight, before the service day ends", time.Date(2026, 9, 3, 8, 10, 0, 0, time.UTC)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, store, _ := reportertest.NewFixtureReporter(t, tc.now)
			for range 2 {
				_, err := r.Report(context.Background(), "2026-09-02")
				require.NoError(t, err)
			}
			assert.Equal(t, 2, store.Reads)
		})
	}
}

func TestServiceReporter_Settled(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	la := ix.Timezone()
	// A day whose last scheduled arrival is 27:30, 03:30 the next morning,
	// and one whose service ends at 22:00.
	late := reporting.ReportEndingAt(time.Date(2026, 9, 3, 3, 30, 0, 0, la))
	early := reporting.ReportEndingAt(time.Date(2026, 9, 2, 22, 0, 0, 0, la))
	cases := []struct {
		name string
		rep  *reporting.ServiceReport
		now  time.Time
		want bool
	}{
		{"the next service date, the last run not over an hour", late, time.Date(2026, 9, 3, 4, 29, 0, 0, la), false},
		{"an hour after the last run", late, time.Date(2026, 9, 3, 4, 30, 0, 0, la), true},
		{"service over, but still today before the 03:00 cutoff", early, time.Date(2026, 9, 3, 2, 59, 0, 0, la), false},
		{"service over, and the next service date", early, time.Date(2026, 9, 3, 3, 0, 0, 0, la), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return ix }, reportertest.Settings)
			r.SetClock(func() time.Time { return tc.now })
			assert.Equal(t, tc.want, r.Settled(ix, "20260902", tc.rep))
		})
	}
}

func TestServiceReporter_RefreshedScheduleWorksDaysOutAgain(t *testing.T) {
	r, store, first := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	_, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)

	second := reportingtest.RefreshedReportFixtureIndex(t)
	require.NotSame(t, first, second)
	r.SetIndex(func() *rider.Index { return second })
	_, err = r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	assert.Equal(t, 2, store.Reads)
}

func TestServiceReporter_RefreshedScheduleDropsTheOldReports(t *testing.T) {
	r, _, first := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	for _, date := range []string{"2026-09-01", "2026-09-02"} {
		_, err := r.Report(context.Background(), date)
		require.NoError(t, err)
	}
	require.Len(t, r.Cache(), 2)
	require.Equal(t, reporting.LoadOf(first), r.Schedule())

	second := reportingtest.RefreshedReportFixtureIndex(t)
	r.SetIndex(func() *rider.Index { return second })
	// Today's report is never kept, so nothing takes the old reports' place:
	// asking is enough to let them go.
	_, err := r.Report(context.Background(), "2026-09-04")
	require.NoError(t, err)
	assert.Empty(t, r.Cache())
	assert.Empty(t, r.Order())
	assert.Equal(t, reporting.LoadOf(second), r.Schedule())

	_, err = r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	assert.Len(t, r.Cache(), 1)
	assert.Equal(t, []string{"20260902"}, r.Order())
}

func TestServiceReporter_DoesNotKeepAReportForAReplacedSchedule(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	second := reportingtest.RefreshedReportFixtureIndex(t)
	// While the first request is reading its trips, the schedule is
	// refreshed and another day is asked for against the new one.
	store.OnRead = func() {
		r.SetIndex(func() *rider.Index { return second })
		_, err := r.Report(context.Background(), "2026-09-01")
		require.NoError(t, err)
	}
	stale, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	require.Equal(t, 2, store.Reads)

	fresh, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	assert.NotSame(t, stale, fresh, "a report worked out against the replaced schedule was kept")
	assert.Equal(t, 3, store.Reads)
	assert.Equal(t, reporting.LoadOf(second), r.Schedule())
}

// TestServiceReporter_LetsAReplacedScheduleGo: the schedule is refreshed and
// nobody opens Reports afterwards. The day kept against the old index stays
// until the next request, but neither that index nor any trip of it may stay
// in memory with it.
func TestServiceReporter_LetsAReplacedScheduleGo(t *testing.T) {
	current := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, current)
	r := reporting.NewServiceReporter(&reportertest.Store{Trips: trips, Trails: trails}, func() *rider.Index { return current }, reportertest.Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	_, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	require.Len(t, r.Cache(), 1)
	replaced, replacedTrip := weak.Make(current), weak.Make(ridertest.MustTrip(t, current, "T1"))

	current = reportingtest.RefreshedReportFixtureIndex(t)
	runtime.GC()
	assert.Nil(t, replaced.Value(), "the replaced index is still reachable")
	assert.Nil(t, replacedTrip.Value(), "a trip of the replaced index is still reachable")
	assert.Len(t, r.Cache(), 1, "nothing has asked for a report since the refresh")
}

// TestServiceReporter_TheLoadNamesTheSchedule: the kept reports belong to one
// load of the schedule, named by the feed it was loaded from and when. The
// same load in another index value keeps them. A different feed or a more
// recent successful revalidation invalidates the cached reports.
func TestServiceReporter_TheLoadNamesTheSchedule(t *testing.T) {
	cases := []struct {
		name      string
		source    string
		rechecked time.Duration
		wantReads int
	}{
		{"the same load", "edited", 0, 1},
		{"another feed loaded at the same moment", "other.zip", 0, 2},
		{"the same timetable confirmed later", "edited", time.Minute, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, store, first := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
			_, err := r.Report(context.Background(), "2026-09-02")
			require.NoError(t, err)

			next := reportingtest.LoadReportFixture(t, tc.source, first.Stats().LoadedAt)
			if tc.rechecked != 0 {
				next = next.Revalidated(first.Stats().CheckedAt.Add(tc.rechecked))
			}
			require.NotSame(t, first, next)
			r.SetIndex(func() *rider.Index { return next })
			_, err = r.Report(context.Background(), "2026-09-02")
			require.NoError(t, err)
			assert.Equal(t, tc.wantReads, store.Reads)
		})
	}
}

func TestServiceReporter_CacheIsBounded(t *testing.T) {
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow.AddDate(1, 0, 0))
	day := func(i int) string {
		return time.Date(2026, 9, 1+i, 0, 0, 0, 0, time.UTC).Format(reporting.ReportDateLayout)
	}

	for i := range reporting.ReportCacheSize + 1 {
		_, err := r.Report(context.Background(), day(i))
		require.NoError(t, err)
	}
	require.Equal(t, reporting.ReportCacheSize+1, store.Reads)
	assert.Len(t, r.Cache(), reporting.ReportCacheSize)

	// The newest day is still kept; the oldest was dropped for it.
	_, err := r.Report(context.Background(), day(reporting.ReportCacheSize))
	require.NoError(t, err)
	assert.Equal(t, reporting.ReportCacheSize+1, store.Reads)
	_, err = r.Report(context.Background(), day(0))
	require.NoError(t, err)
	assert.Equal(t, reporting.ReportCacheSize+2, store.Reads)
}

// captureLogs points the default logger at a buffer for the rest of the test.
// Not safe for t.Parallel(); uses global logger.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })
	return &logs
}

func TestReportCountsMultiDayRun(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name == "stop_times.txt" {
			return []byte("trip_id,arrival_time,departure_time,stop_id,stop_sequence\nT2,47:30:00,47:30:00,ST1,1\nT2,49:30:00,49:30:00,ST3,2\n")
		}
		return body
	})
	start := time.Date(2026, 12, 7, 1, 0, 0, 0, ix.Timezone())
	store := &reportertest.Store{Trips: []model.TripSummary{{ID: 1, GtfsTripID: "T2", StartTime: start}}}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return start })
	rep, err := r.Report(context.Background(), "2026-12-05")
	require.NoError(t, err)
	require.Len(t, rep.Routes, 1)
	assert.Equal(t, 1, rep.Routes[0].TripsRun)
}

func TestReportDayAfterSkippedMidnight(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name == "agency.txt" {
			return bytes.ReplaceAll(body, []byte("America/Los_Angeles"), []byte("America/Santiago"))
		}
		return body
	})
	r := reporting.NewServiceReporter(nil, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return time.Date(2026, 9, 7, 0, 30, 0, 0, ix.Timezone()) })
	day, err := r.ReportDay(ix, "")
	require.NoError(t, err)
	assert.Equal(t, "2026-09-06", day.Format(reporting.ReportDateLayout))
}
