package app

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// fakeReportStore serves the trips and trails a report reads from memory,
// counting how often each is read. The Analytics page reads several days at
// once, so the counts are kept under mu.
type fakeReportStore struct {
	trips  []model.TripSummary
	trails map[int64][]model.LocationPoint
	err    error

	mu    sync.Mutex
	reads int
	// onRead runs once, in the middle of the next read of the trips.
	onRead func()

	trailErr   error
	trailReads int
	// trailIDs are the trips whose trails were asked for, in every read.
	trailIDs []int64

	// days are the service days kept, by date YYYY-MM-DD, as service_day_totals
	// would keep them; saves counts every save, a day saved again included.
	days     map[string]storedServiceDay
	saves    int
	daysErr  error
	dayReads int
	// saveGate, when set, holds every save until it is closed, and
	// saveCtxErr is the context's error each held save then saw.
	saveGate   chan struct{}
	saveCtxErr []error
	// saveFails fails the save of each date YYYY-MM-DD it names, and
	// readFails the read of the trips started from that instant on.
	saveFails map[string]error
	readFails map[time.Time]error
}

func (f *fakeReportStore) ListServiceDays(_ context.Context, first, last time.Time) ([]storedServiceDay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dayReads++
	if f.daysErr != nil {
		return nil, f.daysErr
	}
	out := make([]storedServiceDay, 0)
	for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
		if d, ok := f.days[day.Format(reporting.ReportDateLayout)]; ok {
			out = append(out, d)
		}
	}
	return out, nil
}

func (f *fakeReportStore) SaveServiceDay(ctx context.Context, day storedServiceDay) error {
	f.mu.Lock()
	gate := f.saveGate
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if gate != nil {
		f.saveCtxErr = append(f.saveCtxErr, ctx.Err())
	}
	if err := f.saveFails[day.Date.Format(reporting.ReportDateLayout)]; err != nil {
		return err
	}
	f.saves++
	if f.days == nil {
		f.days = make(map[string]storedServiceDay)
	}
	day.Totals.Date = day.Date.Format(reporting.ReportDateLayout)
	f.days[day.Totals.Date] = day
	return nil
}

func (f *fakeReportStore) ListTripsStartedBetween(_ context.Context, from, to time.Time) ([]model.TripSummary, error) {
	f.mu.Lock()
	f.reads++
	during := f.onRead
	f.onRead = nil
	readErr := f.readFails[from]
	f.mu.Unlock()
	if readErr != nil {
		return nil, readErr
	}
	// Outside the lock: it reads again itself.
	if during != nil {
		during()
	}
	if f.err != nil {
		return nil, f.err
	}
	out := make([]model.TripSummary, 0)
	for _, tr := range f.trips {
		if !tr.StartTime.Before(from) && tr.StartTime.Before(to) {
			out = append(out, tr)
		}
	}
	return out, nil
}

func (f *fakeReportStore) ListTrails(_ context.Context, tripIDs []int64) (map[int64][]model.LocationPoint, error) {
	f.mu.Lock()
	f.trailReads++
	f.trailIDs = append(f.trailIDs, tripIDs...)
	f.mu.Unlock()
	if f.trailErr != nil {
		return nil, f.trailErr
	}
	trails := make(map[int64][]model.LocationPoint, len(tripIDs))
	for _, id := range tripIDs {
		trails[id] = f.trails[id]
	}
	return trails, nil
}

var testReportSettings = reporting.ReportSettings{
	OnTimeEarly:      reporting.DefaultReportOnTimeEarly,
	OnTimeLate:       reporting.DefaultReportOnTimeLate,
	MaxShapeDistance: rider.DefaultThresholds().MaxShapeDistance,
}

func ptr(n int) *int { return &n }

// newFixtureReporter is a reporter over the fixture day, its clock at now.
func newFixtureReporter(t *testing.T, now time.Time) (*serviceReporter, *fakeReportStore, *rider.Index) {
	t.Helper()
	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	store := &fakeReportStore{trips: trips, trails: trails}
	r := newServiceReporter(store, func() *rider.Index { return ix }, testReportSettings)
	r.SetClock(func() time.Time { return now })
	return r, store, ix
}
