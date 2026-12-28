package arrivals

import (
	"sync"
	"time"
)

// priorRuns is how many drives at the timetable's pace an estimate starts
// from. A stop pair's hour with no drives is estimated from the timetable,
// one with priorRuns drives sits half way to their mean, and one with many is
// their mean. It is also what a stop pair's usual difference from the
// timetable is held toward nothing by. Measured on two months of a large
// agency's stop events, 3, 5 and 10 score within a second of each other; a
// minimum count below which the timetable is used whole scores far worse
// while history is thin.
const priorRuns = 5

// SegmentTime is what is kept for one stop pair, kind of day and hour: how
// many drives it counts, and the means of how long they took and of how long
// the timetable gave them.
type SegmentTime struct {
	FromStopID string
	ToStopID   string
	DayType    DayType
	Hour       int
	Runs       int
	Took       time.Duration
	Scheduled  time.Duration
	// UpdatedAt is when the row last changed, on the database's clock: when
	// the transaction that changed it began.
	UpdatedAt time.Time
}

type stopPair struct{ from, to string }

type slot struct {
	stopPair
	dayType DayType
	hour    int
}

// kept is a slot's drives: how many, and their mean times in seconds.
type kept struct {
	runs            int
	took, scheduled float64
}

// usual is a stop pair's drives over every day and hour: how many, and how
// many seconds longer than the timetable gave them they took in all.
type usual struct {
	runs int
	over float64
}

// Table is the kept times, to estimate a stretch from. A nil Table has
// learned nothing. Estimates may be asked of it while Update changes it.
type Table struct {
	mu    sync.RWMutex
	slots map[slot]kept
	pairs map[stopPair]usual
}

// NewTable is a Table of rows.
func NewTable(rows []SegmentTime) *Table {
	t := &Table{slots: make(map[slot]kept, len(rows)), pairs: make(map[stopPair]usual)}
	for _, r := range rows {
		t.put(slot{stopPair{r.FromStopID, r.ToStopID}, r.DayType, r.Hour}, kept{r.Runs, r.Took.Seconds(), r.Scheduled.Seconds()})
	}
	return t
}

// Update takes in rows that changed since the table was made, in place: at a
// large agency's million rows, building the table again would take a second
// and some 700 MB each time, where a pass changes a few thousand rows. A row
// it already has is taken in again to no effect.
func (t *Table) Update(rows []SegmentTime) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range rows {
		t.put(slot{stopPair{r.FromStopID, r.ToStopID}, r.DayType, r.Hour}, kept{r.Runs, r.Took.Seconds(), r.Scheduled.Seconds()})
	}
}

func (t *Table) rowCount() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.slots)
}

// put sets what is kept for s, which keeps the stop pair's usual difference
// in step.
func (t *Table) put(s slot, now kept) {
	was := t.slots[s]
	u := t.pairs[s.stopPair]
	u.runs += now.runs - was.runs
	u.over += float64(now.runs)*(now.took-now.scheduled) - float64(was.runs)*(was.took-was.scheduled)
	t.slots[s], t.pairs[s.stopPair] = now, u
}

// Estimate is how long a vehicle is expected to take from one stop to the
// next on a trip the timetable gives scheduled for it, starting on that kind
// of day in that hour.
//
// It starts from the timetable moved by the stop pair's usual difference from
// it, over every day and hour, and moves from there toward the mean of the
// hour's own drives as they add up. So a stop pair nobody has driven is the
// timetable, an hour nobody has driven it in still knows the road is slower
// than the timetable says, and a trip the timetable gives longer than the
// others on the same road gets longer.
func (t *Table) Estimate(from, to string, dayType DayType, hour int, scheduled time.Duration) time.Duration {
	if t == nil {
		return scheduled
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	pair := stopPair{from, to}
	u, ok := t.pairs[pair]
	if !ok {
		return scheduled
	}
	estimate := scheduled.Seconds() + u.over/float64(u.runs+priorRuns)
	if k, ok := t.slots[slot{pair, dayType, hour}]; ok {
		estimate = (float64(k.runs)*k.took + priorRuns*estimate) / float64(k.runs+priorRuns)
	}
	return max(time.Duration(estimate*float64(time.Second)), 0)
}

// slotTime is the kind of day and the hour at is in on tz's clock, which is
// how a stretch's start picks what is kept for it.
func slotTime(at time.Time, tz *time.Location) (DayType, int) {
	local := at.In(tz)
	return dayTypeOf(local.Weekday()), local.Hour()
}
