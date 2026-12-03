package alertingtest

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// BunchedSettings are main's defaults.
var BunchedSettings = alertDefaults

// BunchTest is a watcher over the gap fixture whose tracker holds the cars
// of the latest look, and which lists the trips of the latest look or
// listing. Fix times count from reportingtest.BunchClock, and the server's
// times from Heard.
type BunchTest struct {
	t       *testing.T
	Ix      *rider.Index
	W       *alerting.AlertWatcher
	lister  *TripLister
	Heard   time.Time
	mu      sync.Mutex
	tracked []*tracking.VehicleState
}

// NewBunchTest is a BunchTest whose watcher started an hour before heard.
func NewBunchTest(t *testing.T, heard time.Time) *BunchTest {
	b := &BunchTest{t: t, Ix: reportingtest.GapFixtureIndex(t), lister: &TripLister{}, Heard: heard}
	b.W = alerting.NewAlertWatcher(b.lister, BunchedSettings)
	b.W.SetWatchingSince(heard.Add(-time.Hour))
	b.W.WatchRoutes(func() *rider.Index { return b.Ix })
	b.W.WatchBunching(func() []*tracking.VehicleState {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.tracked
	})
	return b
}

// Report has each car report after after: the tracker keeps it, and the
// watcher records where it was. A car's own fix and heard are added on.
func (b *BunchTest) Report(after time.Duration, cars ...reportingtest.LiveCar) []model.TripSummary {
	b.t.Helper()
	cars = slices.Clone(cars)
	for i := range cars {
		cars[i].Fix += after
		cars[i].Heard += after
	}
	trips, states := reportingtest.LiveCars(b.t, b.Ix, reportingtest.BunchClock, b.Heard, cars...)
	for _, v := range states {
		info := ridertest.MustTrip(b.t, b.Ix, v.TripID)
		ReportAt(b.W, v.VehicleID, info.Shape.PointAt(*v.AlongShape), v.UpdatedAt)
	}
	b.mu.Lock()
	b.tracked = states
	b.mu.Unlock()
	return trips
}

// Look works the alerts out after after, with trips the active ones.
func (b *BunchTest) Look(trips []model.TripSummary, after time.Duration) []alerting.AlertEntry {
	b.t.Helper()
	b.List(trips)
	alerts, err := b.W.List(context.Background(), b.Heard.Add(after))
	require.NoError(b.t, err)
	return alerts
}

// List makes trips the active ones, for whoever reads the watcher next.
func (b *BunchTest) List(trips []model.TripSummary) {
	b.lister.mu.Lock()
	defer b.lister.mu.Unlock()
	b.lister.Trips = trips
}

// BunchedPair is bus-F 75 s behind bus-L on GN, every 10 minutes at ST2.
func BunchedPair() []reportingtest.LiveCar {
	return []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 250}}
}

// ListedBunch is a BunchTest with bus-F found bunched at the start, as the
// recorder, the webhook and the pages then read it.
func ListedBunch(t *testing.T, heard time.Time) *BunchTest {
	b := NewBunchTest(t, heard)
	b.Look(b.Report(0, BunchedPair()...), 0)
	return b
}
