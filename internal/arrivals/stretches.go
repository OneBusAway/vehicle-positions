// Package arrivals learns how long vehicles take between stops from the trails
// of ended driver trips.
package arrivals

import (
	"math"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// DayType is the kind of day a stretch was driven on. The same road at the
// same hour is a different drive on a weekday, a Saturday and a Sunday.
type DayType int16

const (
	Weekday DayType = iota
	Saturday
	Sunday
)

// A stretch that took longer than maxStretchFactor times its scheduled time
// plus maxStretchSlack is not learned from: the vehicle broke down, waited out
// a layover or was parked with the trip still running. The slack is what lets
// a stretch the timetable gives no time at all, two stops in the same minute,
// be learned.
const (
	maxStretchFactor = 3
	maxStretchSlack  = 10 * time.Minute
)

// Stretch is one run's drive from one stop of its trip to the next: from
// reaching the first to reaching the second, so the wait at the first is in
// it. A trip's first stretch starts when the vehicle leaves the first stop,
// since how long it stood there before the trip is not part of the drive.
type Stretch struct {
	FromStopID string
	ToStopID   string
	DayType    DayType
	// Hour is the hour of the day, 0 to 23, the stretch began in.
	Hour int
	// Took is how long the vehicle took and Scheduled how long the timetable
	// gave it.
	Took      time.Duration
	Scheduled time.Duration
}

// Stretches is each stretch of trip that points, the trail of one run of it,
// shows from end to end, with the day and hour read on tz's clock. A stretch
// is left out when either end falls in a silence (reporting.PassedAt does not
// guess across one), when the run began past its start, when the timetable
// has no time for either stop, and when it took too long to learn from. A
// trip whose shape was drawn through its stops has none: reporting places no
// run on such a shape either.
func Stretches(trip *rider.TripInfo, points []model.LocationPoint, maxShapeDistance float64, tz *time.Location) []Stretch {
	return stretchesBetween(trip, Reached(trip, points, maxShapeDistance), tz)
}

// Reached is when points, the trail of one run of trip, show the vehicle
// reach each of the trip's stops, and for the first stop leave it: where a
// stretch ends and the next begins. A stop's time is zero when it is not
// known, as every stop's is on a shape drawn through the stops.
func Reached(trip *rider.TripInfo, points []model.LocationPoint, maxShapeDistance float64) []time.Time {
	reached := make([]time.Time, len(trip.StopTimes))
	if trip.ShapeFromStops {
		return reached
	}
	fixes := reporting.PlaceFixes(trip, points, maxShapeDistance)
	for i := range reached {
		// PassedAt's time is zero when it is not known.
		reached[i], _ = reporting.PassedAt(fixes, stretchLine(trip, i))
	}
	return reached
}

// learningFromTrail derives segment samples and actual stop arrivals from the
// same Reached result, so both datasets use identical map matching.
func learningFromTrail(trip *rider.TripInfo, points []model.LocationPoint, maxShapeDistance float64, tz *time.Location) TripLearning {
	reached := Reached(trip, points, maxShapeDistance)
	result := TripLearning{
		Stretches: stretchesBetween(trip, reached, tz),
	}
	for i := 1; i < len(reached); i++ {
		if reached[i].IsZero() || !timed(trip, i) {
			continue
		}
		result.StopArrivals = append(result.StopArrivals, StopArrival{
			StopSequence: int32(trip.StopTimes[i].Sequence),
			At:           reached[i],
		})
	}
	return result
}

// stretchesBetween is the stretches of trip whose two ends are both in
// reached and which are worth learning from.
func stretchesBetween(trip *rider.TripInfo, reached []time.Time, tz *time.Location) []Stretch {
	stretches := make([]Stretch, 0, max(len(reached)-1, 0))
	for i := 1; i < len(reached); i++ {
		began, at := reached[i-1], reached[i]
		if began.IsZero() || at.IsZero() || !timed(trip, i) {
			continue
		}
		took, scheduled := at.Sub(began), stretchClock(trip, i)-stretchClock(trip, i-1)
		if !worthLearning(took, scheduled) {
			continue
		}
		dayType, hour := slotTime(began, tz)
		stretches = append(stretches, Stretch{
			FromStopID: trip.StopTimes[i-1].StopID,
			ToStopID:   trip.StopTimes[i].StopID,
			DayType:    dayType,
			Hour:       hour,
			Took:       took,
			Scheduled:  scheduled,
		})
	}
	return stretches
}

// stretchLine is how far along trip's shape a stretch begins or ends at its
// i'th stop: where the vehicle has left the trip's first stop, and
// tracking.StoppedAtDistance short of any other, where it has reached it.
func stretchLine(trip *rider.TripInfo, i int) float64 {
	if i == 0 {
		return reporting.LeftStopAt(trip, 0)
	}
	return math.Max(trip.StopTimes[i].AlongShape-tracking.StoppedAtDistance, 0)
}

// stretchClock is when the timetable has a vehicle at stretchLine: leaving the
// first stop, and arriving at any other.
func stretchClock(trip *rider.TripInfo, i int) time.Duration {
	if i == 0 {
		return trip.StopTimes[0].Departure
	}
	return trip.StopTimes[i].Arrival
}

// timed is whether the timetable has a time for trip's i'th stop. The GTFS
// parser fills a blank time in between the timed stops either side of it, and
// leaves it at 0, before the trip's first departure, when no timed stop
// follows. So the stops without a time are the last ones of a trip, and a
// stretch whose second stop has a time has one for its first. The first stop
// always has its times, and may be reached before it is due to leave.
func timed(trip *rider.TripInfo, i int) bool {
	return i == 0 || trip.StopTimes[i].Arrival >= trip.StopTimes[0].Departure
}

func worthLearning(took, scheduled time.Duration) bool {
	return took > 0 && scheduled >= 0 && took <= maxStretchFactor*scheduled+maxStretchSlack
}

func dayTypeOf(day time.Weekday) DayType {
	switch day {
	case time.Saturday:
		return Saturday
	case time.Sunday:
		return Sunday
	default:
		return Weekday
	}
}
