package rider

import (
	"slices"
	"time"

	gtfs "github.com/OneBusAway/go-gtfs"
)

// ScheduledServiceEnd is when the last run of any indexed trip finishes.
// It is zero when no indexed trip has scheduled service.
func (ix *Index) ScheduledServiceEnd() time.Time { return ix.serviceEnd }

func (ix *Index) findScheduledServiceEnd() time.Time {
	starts := make(map[string]time.Time, len(ix.services))
	var end time.Time
	for _, trip := range ix.trips {
		dayStart, known := starts[trip.ServiceID]
		if !known {
			if day := ix.services[trip.ServiceID].lastServiceDay(); !day.IsZero() {
				dayStart, _ = ServiceDayStart(day.Format(serviceDateLayout), ix.tz)
			}
			starts[trip.ServiceID] = dayStart
		}
		if !dayStart.IsZero() {
			if finish := trip.scheduledFinish(dayStart); finish.After(end) {
				end = finish
			}
		}
	}
	return end
}

func (svc serviceCalendar) lastServiceDay() time.Time {
	last := 0
	for key := range svc.added {
		if !svc.removed[key] {
			last = max(last, key)
		}
	}
	// Check weekdays backwards from the end of regular service. Each
	// removed regular date can add at most one week to the search.
	if svc.end > last && slices.Contains(svc.days[:], true) {
		for day := calendarDate(svc.end); ; day = day.AddDate(0, 0, -1) {
			key := dateKey(day)
			if key < svc.start || key <= last {
				break
			}
			if svc.runsOn(day, key) {
				return day
			}
		}
	}
	if last == 0 {
		return time.Time{}
	}
	return calendarDate(last)
}

func calendarDate(key int) time.Time {
	return time.Date(key/10000, time.Month(key/100%100), key%100, 0, 0, 0, 0, time.UTC)
}

func (t *TripInfo) lastStopTime() time.Duration {
	var last time.Duration
	for _, stop := range t.StopTimes {
		last = max(last, stop.Arrival, stop.Departure)
	}
	return last
}

func (t *TripInfo) scheduledFinish(dayStart time.Time) time.Time {
	lastTime := t.lastStopTime()
	if !t.InFrequencies() {
		return dayStart.Add(lastTime)
	}

	var lastDeparture time.Duration
	found := false
	for _, row := range t.frequencies {
		if row.StartTime >= row.EndTime || row.Headway <= 0 {
			continue
		}
		departure := row.EndTime
		if row.ExactTimes == gtfs.ScheduleBased {
			departure = scheduledDeparture(row, row.EndTime)
		}
		lastDeparture = max(lastDeparture, departure)
		found = true
	}
	if !found {
		return time.Time{}
	}
	return dayStart.Add(lastDeparture).Add(lastTime - t.StopTimes[0].Departure)
}
