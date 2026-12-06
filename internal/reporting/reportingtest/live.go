package reportingtest

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// BunchClock is 07:20 on the report fixture's day, while route 5's GN runs
// every 10 minutes (GapFixtureIndex): its runs reach ST2, 500 m
// along S1 and five minutes after ST1, every 10 minutes from 07:05 to 08:05.
// Between ST1 and ST2 its timetable gives 0.6 s a metre, so a vehicle 125 m
// behind another is 75 s behind it.
var BunchClock = ReportDayStart.Add(HMS(7, 20, 0))

// LiveCar is one vehicle of a bunching test: bus-<Name>, "Bus <Name>", on GTFS
// trip Trip, Along metres up its shape, its fix taken Fix after the test's
// clock and heard by the server Heard after it. Unplaced is a latest report
// that tracking.TripLocator did not place, off the route, so it named no stop.
// StartDate is the run's start_date, the report fixture's day unless
// NoStartDate, when the run is dated by its trip's start, StartedAt after
// the report fixture's day began.
type LiveCar struct {
	Name        string
	Trip        string
	Along       float64
	Fix         time.Duration
	Heard       time.Duration
	Unplaced    bool
	StartDate   string
	NoStartDate bool
	StartedAt   time.Duration
}

// LiveCars are cars as the active trips and the tracker have them, each
// trip numbered from 1 in order. A placed car names the stop tracking.TripLocator
// would: the first at or past along less tracking.StoppedAtDistance. Fix times count
// from fixClock and the server's from heardClock.
func LiveCars(t *testing.T, ix *rider.Index, fixClock, heardClock time.Time, cars ...LiveCar) ([]model.TripSummary, []*tracking.VehicleState) {
	t.Helper()
	trips := make([]model.TripSummary, 0, len(cars))
	states := make([]*tracking.VehicleState, 0, len(cars))
	for i, c := range cars {
		info := ridertest.MustTrip(t, ix, c.Trip)
		along := c.Along
		v := &tracking.VehicleState{
			VehicleID: "bus-" + c.Name, VehicleLabel: "Bus " + c.Name, TripID: c.Trip, RouteID: info.RouteID,
			StartDate: cmpOr(c.StartDate, "20260902"), Timestamp: fixClock.Add(c.Fix).Unix(),
			UpdatedAt: heardClock.Add(c.Heard), AlongShape: &along,
		}
		if c.NoStartDate {
			v.StartDate = ""
		}
		if stop, ok := rider.NextStop(info, along-tracking.StoppedAtDistance); ok && !c.Unplaced {
			v.StopID, v.StopSequence = stop.StopID, stop.Sequence
		}
		states = append(states, v)
		trips = append(trips, model.TripSummary{
			ID: int64(i + 1), VehicleID: v.VehicleID, VehicleLabel: v.VehicleLabel, RouteID: info.RouteID,
			GtfsTripID: c.Trip, StartTime: ReportDayStart.Add(c.StartedAt), Status: "active",
		})
	}
	return trips, states
}

func cmpOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
