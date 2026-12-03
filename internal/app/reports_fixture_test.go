package app

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

func ptr(n int) *int { return &n }

// newFixtureReporter is a reporter over the fixture day, its clock at now.
func newFixtureReporter(t *testing.T, now time.Time) (*serviceReporter, *reportertest.Store, *rider.Index) {
	t.Helper()
	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	store := &reportertest.Store{Trips: trips, Trails: trails}
	r := newServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return now })
	return r, store, ix
}
