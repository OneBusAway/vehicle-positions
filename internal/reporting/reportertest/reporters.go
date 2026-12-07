package reportertest

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// NewFixtureReporter is a reporter over the fixture day, its clock at now.
func NewFixtureReporter(t *testing.T, now time.Time) (*reporting.ServiceReporter, *Store, *rider.Index) {
	t.Helper()
	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	store := &Store{Trips: trips, Trails: trails}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, Settings)
	r.SetClock(func() time.Time { return now })
	return r, store, ix
}

// NewDriverReporter is a reporter over DriverMonthRuns, its clock at the
// fixture's now, the day after the last of them.
func NewDriverReporter(t *testing.T) (*reporting.ServiceReporter, *Store, *rider.Index) {
	t.Helper()
	ix := reportingtest.TimetableFixtureIndex(t)
	trips, trails := reportingtest.DriverTrips(t, ix, 1, reportingtest.DriverMonthRuns())
	store := &Store{Trips: trips, Trails: trails}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	return r, store, ix
}

// NewHeadwayReporter is a reporter over the headway fixture, its clock at the
// fixture's now.
func NewHeadwayReporter(t *testing.T) (*reporting.ServiceReporter, *Store, *rider.Index) {
	t.Helper()
	ix := reportingtest.HeadwayFixtureIndex(t)
	trips, trails := reportingtest.HeadwayFixtureTrips(t, ix)
	store := &Store{Trips: trips, Trails: trails}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	return r, store, ix
}

// HeadwayDay is the headway fixture's report of 2 September.
func HeadwayDay(t *testing.T) (*reporting.ServiceReport, *rider.Index) {
	t.Helper()
	r, _, ix := NewHeadwayReporter(t)
	rep, err := r.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)
	return rep, ix
}

// NewGapReporter is a reporter over the gap fixture, its clock at the
// fixture's now.
func NewGapReporter(t *testing.T) (*reporting.ServiceReporter, *Store, *rider.Index) {
	t.Helper()
	ix := reportingtest.GapFixtureIndex(t)
	trips, trails := reportingtest.GapFixtureTrips(t, ix)
	store := &Store{Trips: trips, Trails: trails}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	return r, store, ix
}

// ForgottenTripRuns is a day north on route 5 whose Z was never ended: it
// leaves ST1 at 07:30 between A and B, its phone goes silent a minute later,
// short of ST2, and it is still running. P and Q run late at night, every
// 30 minutes. Every run leaves ST2 five minutes after ST1.
var ForgottenTripRuns = []reportingtest.GapRun{
	{Name: "A", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(7, 20, 0), reportingtest.HMS(7, 25, 0))},
	{Name: "Z", TripID: "GN", Running: true, Legs: func(*rider.TripInfo) []reportingtest.ReportLeg {
		return []reportingtest.ReportLeg{{At: reportingtest.HMS(7, 29, 0), Along: 0}, {At: reportingtest.HMS(7, 30, 0), Along: 0}, {At: reportingtest.HMS(7, 31, 0), Along: 300}}
	}},
	{Name: "B", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(7, 40, 0), reportingtest.HMS(7, 45, 0))},
	{Name: "P", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(23, 40, 0), reportingtest.HMS(23, 45, 0))},
	{Name: "Q", TripID: "GN", Legs: reportingtest.North(reportingtest.HMS(24, 10, 0), reportingtest.HMS(24, 15, 0))},
}

// NewForgottenTripReporter is a reporter over ForgottenTripRuns alone, its
// clock at the fixture's now.
func NewForgottenTripReporter(t *testing.T) (*reporting.ServiceReporter, *Store) {
	t.Helper()
	ix := reportingtest.GapFixtureIndex(t)
	trips, trails := reportingtest.GapTrips(t, ix, 1, ForgottenTripRuns)
	store := &Store{Trips: trips, Trails: trails}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	return r, store
}

// NewTimetableReporter is a reporter over the report fixture's day with
// routes 6 and 7 run, its clock at the fixture's now.
func NewTimetableReporter(t *testing.T) (*reporting.ServiceReporter, *Store) {
	t.Helper()
	ix := reportingtest.TimetableFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	more, moreTrails := reportingtest.GapTrips(t, ix, 200, reportingtest.TimetableDayRuns)
	for id, points := range moreTrails {
		trails[id] = points
	}
	store := &Store{Trips: append(trips, more...), Trails: trails}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportFixtureNow })
	return r, store
}

// NewHeldReporter is a reporter over store a month after the report fixture's
// day, so the week to that day is settled and kept once read.
func NewHeldReporter(store reporting.ServiceReportStore, ix *rider.Index) *reporting.ServiceReporter {
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, Settings)
	r.SetClock(func() time.Time { return reportingtest.ReportDayStart.AddDate(0, 0, 30) })
	return r
}

// KeptDates are the dates the store keeps, oldest first.
func KeptDates(store *Store) []string {
	store.Mu.Lock()
	defer store.Mu.Unlock()
	dates := make([]string, 0, len(store.Days))
	for d := range store.Days {
		dates = append(dates, d)
	}
	slices.Sort(dates)
	return dates
}

// WarmedDays are the dates the Analytics page opens on that warm keeps, with
// the fixture clock on 4 September: the 56 days to yesterday, less yesterday.
func WarmedDays() []string {
	days := make([]string, 0, 55)
	for d := time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC); !d.After(time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)); d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format(reporting.ReportDateLayout))
	}
	return days
}
