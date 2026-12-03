package apitest

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
)

// FakeActiveTrips answers ListActiveTripsByVehicle with M.
type FakeActiveTrips struct {
	M map[string]store.ActiveTripInfo
}

func (f *FakeActiveTrips) ListActiveTripsByVehicle(_ context.Context) (map[string]store.ActiveTripInfo, error) {
	return f.M, nil
}

// ErrActiveTrips fails ListActiveTripsByVehicle.
type ErrActiveTrips struct{}

func (f *ErrActiveTrips) ListActiveTripsByVehicle(_ context.Context) (map[string]store.ActiveTripInfo, error) {
	return nil, assert.AnError
}

// FakeTripLister is a TripLister test double that captures the TripFilter it
// was called with, so tests can assert query params were translated
// correctly.
type FakeTripLister struct {
	Trips    []model.TripSummary
	Err      error
	Captured model.TripFilter
}

func (f *FakeTripLister) ListTrips(_ context.Context, filter model.TripFilter) ([]model.TripSummary, error) {
	f.Captured = filter
	if f.Err != nil {
		return nil, f.Err
	}
	return f.Trips, nil
}

// FakeTripTrailStore is a TripTrailStore test double.
type FakeTripTrailStore struct {
	Trip      *model.TripSummary
	TripErr   error
	Points    []model.LocationPoint
	PointsErr error
}

func (f *FakeTripTrailStore) GetTripSummary(_ context.Context, _ int64) (*model.TripSummary, error) {
	return f.Trip, f.TripErr
}

func (f *FakeTripTrailStore) ListTripLocations(_ context.Context, _ int64) ([]model.LocationPoint, error) {
	return f.Points, f.PointsErr
}

// FakeTripByIDEnder returns a scripted result and records how it was called.
type FakeTripByIDEnder struct {
	Trip  *model.TripSummary
	Err   error
	Calls int
	ID    int64
}

func (f *FakeTripByIDEnder) EndTripByID(_ context.Context, id int64) (*model.TripSummary, error) {
	f.Calls++
	f.ID = id
	return f.Trip, f.Err
}

// NewTestTracker returns a tracker in which each vehicle in reporting has just
// reported, so it is in the feed.
func NewTestTracker(t *testing.T, reporting ...string) *tracking.Tracker {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	for _, id := range reporting {
		tracker.Update(&model.LocationReport{VehicleID: id, Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})
	}
	return tracker
}

// FeedVehicleIDs returns the ids of the vehicles the feed publishes, sorted.
func FeedVehicleIDs(tracker *tracking.Tracker) []string {
	ids := make([]string, 0)
	for _, v := range tracker.ActiveVehicles() {
		ids = append(ids, v.VehicleID)
	}
	slices.Sort(ids)
	return ids
}
