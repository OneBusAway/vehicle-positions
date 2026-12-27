package reporting

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// TestScheduleStops_OneStop: laid out alone, as the bunched alert lays out
// the stop a vehicle is heading to, a stop gets the scheduled gap Analytics
// judges by there.
func TestScheduleStops_OneStop(t *testing.T) {
	ix := reportingtest.GapFixtureIndex(t)
	var north []*rider.TripInfo
	var keys [][]StopKey
	for _, trip := range ix.TripsOnRoute("R5", "20260902") {
		if DirectionOf(trip) == (DirectionKey{id: 0}) {
			north = append(north, trip)
			keys = append(keys, StopKeys(trip.StopTimes))
		}
	}
	require.Len(t, north, 3, "GN, GT and GX")
	at := func(h, m int) time.Time { return reportingtest.ReportDayStart.Add(reportingtest.HMS(h, m, 0)) }

	laidOut := func(stop string) *StopSchedule {
		s := &StopSchedule{}
		ScheduleStops(map[StopKey]*StopSchedule{{stop, 0}: s}, north, keys, reportingtest.ReportDayStart)
		return s
	}
	st1, st2, st3 := laidOut("ST1"), laidOut("ST2"), laidOut("ST3")

	assert.Equal(t, 10*time.Minute, st2.GapAt(at(7, 20)), "GN every 10 minutes, reaching ST2 five minutes after it leaves")
	assert.Equal(t, 10*time.Minute, st2.GapAt(at(7, 40)), "GX's 07:40 alone is no frequent timetable")
	assert.Equal(t, 10*time.Minute, st2.GapAt(at(19, 30)), "GT turns short at ST2, so it adds nothing there")
	assert.Equal(t, 5*time.Minute, st1.GapAt(at(19, 30)), "but does at ST1")
	assert.Zero(t, st3.GapAt(at(7, 20)), "every trip ends at ST3, where nobody boards")
	assert.Empty(t, st3.trips)
}

func TestScheduleStopsTripWithNoStops(t *testing.T) {
	assert.NotPanics(t, func() {
		ScheduleStops(map[StopKey]*StopSchedule{}, []*rider.TripInfo{{}}, [][]StopKey{{}}, time.Now())
	})
}

func TestDirectionStopsExcludesDropOffOnlyTrips(t *testing.T) {
	ix := reportingtest.GapFixtureNoPickupIndex(t)
	var north []*rider.TripInfo
	for _, trip := range ix.TripsOnRoute("R5", "20260902") {
		if DirectionOf(trip) == (DirectionKey{id: 0}) {
			north = append(north, trip)
		}
	}
	stops := directionStops(north, reportingtest.ReportDayStart, nil, nil, 100)
	require.Contains(t, stops, StopKey{"ST1", 0})
	require.Contains(t, stops, StopKey{"ST2", 0})
	assert.Equal(t, 10*time.Minute, stops[StopKey{"ST1", 0}].schedule.GapAt(reportingtest.ReportDayStart.Add(reportingtest.HMS(19, 30, 0))),
		"GT does not add departures at ST1 where it only drops off")
	assert.Zero(t, stops[StopKey{"ST2", 0}].schedule.GapAt(reportingtest.ReportDayStart.Add(reportingtest.HMS(7, 20, 0))),
		"GN does not add boarding service at ST2")
}
