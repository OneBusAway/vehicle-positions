package tracking

import (
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// MaxRunGap is the furthest from a scheduled run of its GTFS trip that a
// driver may start a trip for it to count as that run. Half a day keeps a
// trip run every day on the nearest day's run, wherever its driver
// started it, and a day the trip does not run off the day after.
const MaxRunGap = 12 * time.Hour

// RunServiceDate is the service date, YYYYMMDD, of the run of trip that a
// driver who started it at start was driving: of the days around start's
// calendar day that the trip runs on, the one whose run, from first departure
// to last arrival, is nearest start. A run after midnight on a service day
// that began the evening before is one; so is a driver starting the first
// run of the day a little before midnight. ok is false when no run of the
// trip is within MaxRunGap of start: a trip driven on a holiday it does not
// run on is not the next day's run.
//
// A trip in frequencies.txt runs all day from a pattern of one run, so its
// run is dated by the window that holds its start (rider.Index.RunServiceDate)
// rather than by the pattern: a run at 20:00 of a pattern from 06:00 to 06:10
// is that day's, not the next morning's. ok is false when the trip does not
// run on that date.
func RunServiceDate(ix *rider.Index, trip *rider.TripInfo, start time.Time) (string, bool) {
	if trip.InFrequencies() {
		date := ix.RunServiceDate(trip, start)
		if !ix.ActiveOn(trip, date) {
			return "", false
		}
		return date, true
	}
	last := trip.StopTimes[len(trip.StopTimes)-1].Arrival
	first, _, next := ix.ServiceDateRange(start, last+MaxRunGap)

	best, bestGap := "", time.Duration(0)
	for day := first; !day.After(next); day = day.AddDate(0, 0, 1) {
		date := day.Format(model.GtfsDateLayout)
		if !ix.ActiveOn(trip, date) {
			continue
		}
		dayStart, err := rider.ServiceDayStart(date, ix.Timezone())
		if err != nil {
			continue
		}
		if gap := scheduledRunGap(trip, dayStart, start); gap <= MaxRunGap && (best == "" || gap < bestGap) {
			best, bestGap = date, gap
		}
	}
	return best, best != ""
}

// scheduledRunGap is how far t is from trip's run on the service day starting
// at dayStart: zero during it, otherwise the time to its first departure or
// since its last arrival.
func scheduledRunGap(trip *rider.TripInfo, dayStart, t time.Time) time.Duration {
	first := dayStart.Add(trip.StopTimes[0].Departure)
	last := dayStart.Add(trip.StopTimes[len(trip.StopTimes)-1].Arrival)
	switch {
	case t.Before(first):
		return first.Sub(t)
	case t.After(last):
		return t.Sub(last)
	}
	return 0
}
