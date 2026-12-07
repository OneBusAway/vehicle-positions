package reportingtest

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// DriverNames are the drivers of the driver fixtures, by user id.
var DriverNames = map[int64]string{1: "Asha", 2: "Brian", 3: "Chege"}

// DriverRun is one driver trip of a driver fixture: who drove which GTFS
// trip, how many days after ReportDay, the vehicle's waypoints, and a
// stretch its phone was silent.
type DriverRun struct {
	UserID int64
	Day    int
	TripID string
	Legs   func(trip *rider.TripInfo) []ReportLeg
	Silent [2]time.Duration
}

// DriverTrips are runs as the store holds them, numbered from first, each
// started at its first waypoint.
func DriverTrips(t *testing.T, ix *rider.Index, first int64, runs []DriverRun) ([]model.TripSummary, map[int64][]model.LocationPoint) {
	t.Helper()
	trips := make([]model.TripSummary, 0, len(runs))
	trails := make(map[int64][]model.LocationPoint, len(runs))
	for i, run := range runs {
		trip := ridertest.MustTrip(t, ix, run.TripID)
		dayStart := ReportDayStart.AddDate(0, 0, run.Day)
		legs := run.Legs(trip)
		points := DriveTrip(trip, dayStart, legs, nil)
		if run.Silent != [2]time.Duration{} {
			points = WithoutFixes(points, dayStart, run.Silent[0], run.Silent[1])
		}
		id := first + int64(i)
		name := DriverNames[run.UserID]
		trips = append(trips, model.TripSummary{
			ID: id, VehicleID: "bus-" + name, VehicleLabel: "Bus " + name, UserID: run.UserID, DriverName: name,
			RouteID: trip.RouteID, GtfsTripID: run.TripID, StartTime: dayStart.Add(legs[0].At), Status: "completed",
		})
		trails[id] = points
	}
	return trips, trails
}

// DriverDayRuns is a day of three drivers on the timetable fixture. Asha
// starts 6B on time and breaks down past ST2, runs T1 on time, then 7F, a
// trip in frequencies.txt, from 08:19, and RE three minutes early at every
// stop.
// Chege takes 6B on from where she stopped and reaches ST3 late. Brian
// leaves RL's first stop seven minutes late and makes some of it up, and
// runs RG on time with his phone silent as it passes ST2.
var DriverDayRuns = []DriverRun{
	{UserID: 1, TripID: "T1", Legs: StraightLegs(HMS(7, 57, 0), HMS(8, 0, 0), HMS(8, 8, 10))},
	{UserID: 1, TripID: "RE", Legs: StraightLegs(HMS(8, 55, 0), HMS(8, 57, 0), HMS(8, 58, 40))},
	{UserID: 1, TripID: "6B", Legs: func(*rider.TripInfo) []ReportLeg {
		return []ReportLeg{{HMS(6, 57, 0), 0}, {HMS(7, 0, 0), 0}, {HMS(7, 1, 40), 500}, {HMS(7, 5, 0), 500}, {HMS(7, 5, 40), 700}}
	}},
	{UserID: 3, TripID: "6B", Legs: func(trip *rider.TripInfo) []ReportLeg {
		return []ReportLeg{{HMS(7, 20, 0), 650}, {HMS(7, 21, 10), trip.Shape.Length}, {HMS(7, 23, 0), trip.Shape.Length}}
	}},
	{UserID: 1, TripID: "7F", Legs: North(HMS(8, 20, 0), HMS(8, 25, 0))},
	{UserID: 2, TripID: "RL", Legs: StraightLegs(HMS(11, 0, 0), HMS(11, 7, 0), HMS(11, 12, 0))},
	{UserID: 2, TripID: "RG", Legs: StraightLegs(HMS(12, 57, 0), HMS(13, 0, 0), HMS(13, 8, 10)), Silent: [2]time.Duration{HMS(13, 6, 50), HMS(13, 9, 20)}},
}
