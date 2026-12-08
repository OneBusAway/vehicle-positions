package arrivals

import (
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// Arrival is when a vehicle is expected to reach one of the stops ahead of it.
type Arrival struct {
	// Stop is the stop's place in the trip's StopTimes.
	Stop int
	// At is the expected arrival, to the second, and Delay how long after
	// the stop's scheduled arrival that is.
	At    time.Time
	Delay time.Duration
}

// Predict is when a vehicle running trip is expected at each stop ahead of
// it, from the stop it is at or heading to on. The vehicle is along metres
// into the trip's shape at now, where tracking looks for its stop, and delay
// behind its timetable, as tracking measured it, on the run whose service day
// began at dayStart.
//
// Each stretch still to drive adds to the delay the difference between its
// estimate and what the timetable gives it, and the stretch the vehicle is on
// adds the part of that still ahead of it. So with nothing learned every stop
// is its scheduled arrival plus the delay, which is what a reader of the feed
// works out today from the one delay it is given. A stretch is estimated for
// the kind of day and the hour the vehicle is expected to start it in.
//
// Arrivals are at least a second apart, as GTFS Realtime wants the times of a
// trip's stops to rise, and none is before now but that of a stop the vehicle
// is at. The stops the timetable has no time for, which can only be a trip's
// last, are left out.
func Predict(table *Table, trip *rider.TripInfo, dayStart time.Time, tz *time.Location, along float64, now time.Time, delay time.Duration) []Arrival {
	next := 0
	for next < len(trip.StopTimes) && trip.StopTimes[next].AlongShape < along-tracking.StoppedAtDistance {
		next++
	}
	return predictFrom(table, trip, dayStart, tz, next, stillAhead(trip, next, along), now, delay)
}

// predictFrom is Predict for a vehicle whose stop, the one it is at or
// heading to, is trip's next'th, with ahead of the stretch into it still to
// drive: 0 when it is at the stop.
func predictFrom(table *Table, trip *rider.TripInfo, dayStart time.Time, tz *time.Location, next int, ahead float64, now time.Time, delay time.Duration) []Arrival {
	stops := trip.StopTimes
	arrivals := make([]Arrival, 0, len(stops)-next)
	var earliest time.Time
	for i := next; i < len(stops) && timed(trip, i); i++ {
		if i > 0 {
			scheduled := stretchClock(trip, i) - stretchClock(trip, i-1)
			dayType, hour := slotTime(dayStart.Add(stretchClock(trip, i-1)+delay), tz)
			over := table.Estimate(stops[i-1].StopID, stops[i].StopID, dayType, hour, scheduled) - scheduled
			if i == next {
				over = time.Duration(ahead * float64(over))
			}
			delay += over
		}
		scheduled := dayStart.Add(stops[i].Arrival)
		at := scheduled.Add(delay).Round(time.Second)
		if i > next || ahead > 0 {
			earliest = laterOf(earliest, now.Round(time.Second))
		}
		if at.Before(earliest) {
			// Held back, the stop takes the stops after it with it.
			at, delay = earliest, earliest.Sub(scheduled)
		}
		arrivals = append(arrivals, Arrival{Stop: i, At: at, Delay: at.Sub(scheduled)})
		earliest = at.Add(time.Second)
	}
	return arrivals
}

// stillAhead is the part of the stretch into trip's i'th stop, the one the
// vehicle is at or heading to, that a vehicle along metres into the shape has
// yet to drive: 0 once it has reached the stop, and under 1 before, since a
// vehicle heading to the stop is past where the stretch began.
func stillAhead(trip *rider.TripInfo, i int, along float64) float64 {
	if i == 0 || i == len(trip.StopTimes) {
		return 0
	}
	to := stretchLine(trip, i)
	if along >= to {
		return 0
	}
	return (to - along) / (to - stretchLine(trip, i-1))
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
