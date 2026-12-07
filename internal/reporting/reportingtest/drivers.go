package reportingtest

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// DriverNames are the drivers of the driver fixtures, by user id.
var DriverNames = map[int64]string{1: "Asha", 2: "Brian", 3: "Chege", 4: "Dalia"}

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

// DriverMonthRuns is four weeks of four drivers on the timetable fixture,
// the 20 weekdays from 7 August to 3 September, the day before
// ReportFixtureNow. Route 6's trips from 07:00 are all in one hour, so its
// drivers are set beside each other. Each weekday Asha runs 6B and 6D on
// time, Brian leaves the first stop of 6C and 6E three minutes early and is
// on time after it, and Chege leaves 6F's first stop seven minutes late and
// is on time after it. Dalia drives once, on ReportDay: T1, where no other
// driver is, and then 7F, a trip in frequencies.txt.
//
// Over the 28 days Asha is on time at 120 stops of 120, Brian at 80 of 120
// and Chege at 40 of 60, so she is beside 66.7%, he beside 88.9% and Chege
// beside 83.3%. The 7 days to 3 September have five weekdays, which leave
// each of them under the 50 stops a comparison needs.
func DriverMonthRuns() []DriverRun {
	onTime := func(leave time.Duration) func(*rider.TripInfo) []ReportLeg {
		return StraightLegs(leave-3*time.Minute, leave, leave+HMS(0, 8, 10))
	}
	earlyAway := func(leave time.Duration) func(*rider.TripInfo) []ReportLeg {
		return StraightLegs(leave-6*time.Minute, leave-3*time.Minute, leave+HMS(0, 8, 10))
	}
	lateAway := func(leave time.Duration) func(*rider.TripInfo) []ReportLeg {
		return StraightLegs(leave+4*time.Minute, leave+7*time.Minute, leave+HMS(0, 8, 50))
	}
	runs := make([]DriverRun, 0, 102)
	for day := -26; day <= 1; day++ {
		if weekday := ReportDay.AddDate(0, 0, day).Weekday(); weekday == time.Saturday || weekday == time.Sunday {
			continue
		}
		runs = append(runs,
			DriverRun{UserID: 1, Day: day, TripID: "6B", Legs: onTime(HMS(7, 0, 0))},
			DriverRun{UserID: 1, Day: day, TripID: "6D", Legs: onTime(HMS(7, 20, 0))},
			DriverRun{UserID: 2, Day: day, TripID: "6C", Legs: earlyAway(HMS(7, 10, 0))},
			DriverRun{UserID: 2, Day: day, TripID: "6E", Legs: earlyAway(HMS(7, 30, 0))},
			DriverRun{UserID: 3, Day: day, TripID: "6F", Legs: lateAway(HMS(7, 42, 0))},
		)
	}
	return append(runs,
		DriverRun{UserID: 4, TripID: "T1", Legs: onTime(HMS(8, 0, 0))},
		DriverRun{UserID: 4, TripID: "7F", Legs: North(HMS(8, 20, 0), HMS(8, 25, 0))},
	)
}
