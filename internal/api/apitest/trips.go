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
	Calls    int
}

func (f *FakeTripLister) ListTrips(_ context.Context, filter model.TripFilter) ([]model.TripSummary, error) {
	f.Calls++
	f.Captured = filter
	if f.Err != nil {
		return nil, f.Err
	}
	return f.Trips, nil
}

func (f *FakeTripTrailStore) ListTripLocations(
	_ context.Context,
	_ int64,
) ([]model.LocationPoint, error) {
	return f.Points, f.PointsErr
}

// FakeTripTrailStore is a TripTrailStore test double.
type FakeTripTrailStore struct {
	Trip          *model.TripSummary
	TripErr       error
	Points        []model.LocationPoint
	PointsErr     error
	AfterID       int64
	ReceivedAfter time.Time
	Calls         int
}

func (f *FakeTripTrailStore) GetTripSummary(_ context.Context, _ int64) (*model.TripSummary, error) {
	f.Calls++
	return f.Trip, f.TripErr
}

func (f *FakeTripTrailStore) ListTripLocationPage(_ context.Context, _ int64, after *store.TripLocationCursor, limit int) (store.TripLocationPage, error) {
	if f.PointsErr != nil {
		return store.TripLocationPage{}, f.PointsErr
	}
	start := 0
	if after != nil {
		for i, point := range f.Points {
			if point.ID == after.ID && point.Timestamp == after.Timestamp && point.ReceivedAt.Equal(after.ReceivedAt) {
				start = i + 1
				break
			}
		}
	}
	end := min(start+limit, len(f.Points))
	points := append([]model.LocationPoint(nil), f.Points[start:end]...)
	page := store.TripLocationPage{Points: points, HasMore: end < len(f.Points)}
	if page.HasMore && len(points) > 0 {
		last := points[len(points)-1]
		page.NextCursor = &store.TripLocationCursor{Timestamp: last.Timestamp, ReceivedAt: last.ReceivedAt, ID: last.ID}
	}
	return page, nil
}

func (f *FakeTripTrailStore) ListTripLocationExport(_ context.Context, _, _, _ int64, _ int) ([]model.LocationPoint, error) {
	return nil, nil
}

func (f *FakeTripTrailStore) ListTripLocationTimestampCounts(_ context.Context, _ int64) ([]store.TripTimestampCount, error) {
	if f.PointsErr != nil {
		return nil, f.PointsErr
	}
	return countByTimestamp(f.Points), nil
}

func countByTimestamp(points []model.LocationPoint) []store.TripTimestampCount {
	counts := make([]store.TripTimestampCount, 0)
	for _, p := range points {
		if n := len(counts); n > 0 && counts[n-1].Timestamp == p.Timestamp {
			counts[n-1].Count++
		} else {
			counts = append(counts, store.TripTimestampCount{Timestamp: p.Timestamp, Count: 1})
		}
	}
	return counts
}

func (f *FakeTripTrailStore) ListTripLocationUpdates(_ context.Context, _ int64, afterID int64, receivedAfter time.Time, limit int) (store.TripLocationPage, error) {
	f.AfterID = afterID
	f.ReceivedAfter = receivedAfter
	if f.PointsErr != nil {
		return store.TripLocationPage{}, f.PointsErr
	}
	updates := make([]model.LocationPoint, 0)
	for _, point := range f.Points {
		if point.ID > afterID {
			updates = append(updates, point)
		}
	}
	end := min(limit+1, len(updates))
	hasMore := end > limit
	if hasMore {
		end = limit
	}
	points := append([]model.LocationPoint(nil), updates[:end]...)
	page := store.TripLocationPage{Points: points, HasMore: hasMore}
	if len(points) > 0 {
		last := points[len(points)-1]
		page.NextCursor = &store.TripLocationCursor{Timestamp: last.Timestamp, ReceivedAt: last.ReceivedAt, ID: last.ID}
	}
	return page, nil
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
