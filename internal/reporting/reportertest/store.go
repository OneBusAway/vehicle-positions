// Package reportertest has what tests of the service reporter and of the
// pages that read it share: a store that serves a day's trips and trails from
// memory, one that holds its reads, the settings a report is worked out under
// and ways into a report. It imports reporting, so the tests inside that
// package use reportingtest, which does not.
package reportertest

import (
	"context"
	"sync"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// Store serves the trips and trails a report reads from memory, counting how
// often each is read, and keeps the days saved to it. The Analytics page
// reads several days at once, so tests that change error injections, counts, or
// days while a report may still be worked out or saved use SetErr/SetTrailErr
// or hold Mu (which protects Reads, TrailReads, TrailIDs, Days, Saves,
// DayReads, SaveCtxErr, err, trailErr, Names, NamesErr, OnRead, and
// ReadFails).
type Store struct {
	Trips  []model.TripSummary
	Trails map[int64][]model.LocationPoint
	err    error

	Mu    sync.Mutex
	Reads int
	// OnRead runs once, in the middle of the next read of the trips.
	OnRead func()

	trailErr   error
	TrailReads int
	// TrailIDs are the trips whose trails were asked for, in every read.
	TrailIDs []int64

	// Days are the service days kept, by date YYYY-MM-DD, as service_day_totals
	// would keep them; Saves counts every save, a day saved again included.
	Days     map[string]reporting.StoredServiceDay
	Saves    int
	DaysErr  error
	DayReads int
	// SaveGate, when set, holds every save until it is closed, and
	// SaveStarted signals that a save reached the gate. SaveCtxErr is the
	// context's error each held save then saw.
	SaveGate    chan struct{}
	SaveStarted chan struct{}
	SaveCtxErr  []error
	// SaveFails fails the save of each date YYYY-MM-DD it names, and
	// ReadFails the read of the trips started from that instant on.
	SaveFails map[string]error
	ReadFails map[time.Time]error

	// Names are the accounts' names by user id, which the trips' own names
	// stand in for when it is nil; NamesErr fails the read of them.
	Names    map[int64]string
	NamesErr error
}

// SetErr sets the error returned by ListTripsStartedBetween under Mu.
func (f *Store) SetErr(err error) {
	f.Mu.Lock()
	f.err = err
	f.Mu.Unlock()
}

// Err returns the error currently configured for ListTripsStartedBetween.
func (f *Store) Err() error {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.err
}

// SetTrailErr sets the error returned by ListTrails under Mu.
func (f *Store) SetTrailErr(err error) {
	f.Mu.Lock()
	f.trailErr = err
	f.Mu.Unlock()
}

// TrailErr returns the error currently configured for ListTrails.
func (f *Store) TrailErr() error {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.trailErr
}

// ListUserNames returns the name of each of userIDs in Names, or with no
// Names the name its trips carry.
func (f *Store) ListUserNames(_ context.Context, userIDs []int64) (map[int64]string, error) {
	f.Mu.Lock()
	namesErr := f.NamesErr
	known := f.Names
	f.Mu.Unlock()
	if namesErr != nil {
		return nil, namesErr
	}
	if known == nil {
		known = make(map[int64]string)
		for _, tr := range f.Trips {
			known[tr.UserID] = tr.DriverName
		}
	}
	names := make(map[int64]string, len(userIDs))
	for _, id := range userIDs {
		if name, ok := known[id]; ok {
			names[id] = name
		}
	}
	return names, nil
}

// ListServiceDays returns the kept days from first to last, oldest first.
func (f *Store) ListServiceDays(_ context.Context, first, last time.Time) ([]reporting.StoredServiceDay, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.DayReads++
	if f.DaysErr != nil {
		return nil, f.DaysErr
	}
	out := make([]reporting.StoredServiceDay, 0)
	for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
		if d, ok := f.Days[day.Format(reporting.ReportDateLayout)]; ok {
			out = append(out, d)
		}
	}
	return out, nil
}

// SaveServiceDay keeps day, in place of the day kept for its date before.
func (f *Store) SaveServiceDay(ctx context.Context, day reporting.StoredServiceDay) error {
	f.Mu.Lock()
	gate := f.SaveGate
	f.Mu.Unlock()
	if gate != nil {
		f.Mu.Lock()
		started := f.SaveStarted
		f.Mu.Unlock()
		if started != nil {
			select {
			case started <- struct{}{}:
			default:
			}
		}
		<-gate
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if gate != nil {
		f.SaveCtxErr = append(f.SaveCtxErr, ctx.Err())
	}
	if err := f.SaveFails[day.Date.Format(reporting.ReportDateLayout)]; err != nil {
		return err
	}
	f.Saves++
	if f.Days == nil {
		f.Days = make(map[string]reporting.StoredServiceDay)
	}
	day.Totals.Date = day.Date.Format(reporting.ReportDateLayout)
	f.Days[day.Totals.Date] = day
	return nil
}

// ListTripsStartedBetween returns the trips started in [from, to), in the
// order Trips has them.
func (f *Store) ListTripsStartedBetween(_ context.Context, from, to time.Time) ([]model.TripSummary, error) {
	f.Mu.Lock()
	f.Reads++
	during := f.OnRead
	f.OnRead = nil
	readErr := f.ReadFails[from]
	if readErr == nil {
		readErr = f.err
	}
	f.Mu.Unlock()
	// Outside the lock: it reads again itself.
	if during != nil {
		during()
	}
	if readErr != nil {
		return nil, readErr
	}
	out := make([]model.TripSummary, 0)
	for _, tr := range f.Trips {
		if !tr.StartTime.Before(from) && tr.StartTime.Before(to) {
			out = append(out, tr)
		}
	}
	return out, nil
}

// ListTrails returns the trail of each of tripIDs, by trip id.
func (f *Store) ListTrails(_ context.Context, tripIDs []int64) (map[int64][]model.LocationPoint, error) {
	f.Mu.Lock()
	f.TrailReads++
	f.TrailIDs = append(f.TrailIDs, tripIDs...)
	trailErr := f.trailErr
	f.Mu.Unlock()
	if trailErr != nil {
		return nil, trailErr
	}
	trails := make(map[int64][]model.LocationPoint, len(tripIDs))
	for _, id := range tripIDs {
		trails[id] = f.Trails[id]
	}
	return trails, nil
}

// Settings are the settings the server works its reports out under when the
// environment sets none.
var Settings = reporting.ReportSettings{
	OnTimeEarly:      reporting.DefaultReportOnTimeEarly,
	OnTimeLate:       reporting.DefaultReportOnTimeLate,
	MaxShapeDistance: rider.DefaultThresholds().MaxShapeDistance,
}

// TotalsVersion is the version NewDayTotals gives the totals it adds up, the
// one a kept day must have for the reporter to read it.
var TotalsVersion = reporting.NewDayTotals(&reporting.ServiceReport{}, Settings).Version
