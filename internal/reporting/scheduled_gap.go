package reporting

import (
	"math"
	"slices"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// FrequentSpacing is the longest spacing between two departures in a row of
// a stop's timetable that makes frequent service there: every 12 minutes,
// five or more an hour, TfL's line for high-frequency routes. Riders turn up
// at random at a stop served that often, so the gap between vehicles is what
// they wait. Served less often, they time their trips by the timetable, and
// On time already says how well it was kept.
const FrequentSpacing = 12 * time.Minute

// StopSchedule is the frequent service at one stop of a route's direction:
// the frequencies.txt windows of each trip that serves it, shifted to when
// that trip's runs reach the stop, and its timetable where it runs every
// FrequentSpacing or more often.
type StopSchedule struct {
	trips []windowSet
	// timetable is a window for each two departures in a row of the
	// timetable no more than FrequentSpacing apart, and timetabled those
	// departures, both in time order.
	timetable  []stopWindow
	timetabled []time.Time
	// timetableRuns are the runs of the timetable's windows, as runsOf lays
	// them out.
	timetableRuns []stopRun
}

// stopWindow is a frequencies.txt row as it reaches a stop, or a frequent
// spacing of a timetable: a run every headway passing it from from up to but
// not including to.
type stopWindow struct {
	from, to time.Time
	headway  time.Duration
}

// stopRun is the run of windows one of a set's windows is part of: it and
// those before and after it in an unbroken chain, each ending as the next
// begins, as a trip's rows and the timetable's spacings can. began is when
// the run's first window begins, and last is the index of its last window in
// the set.
type stopRun struct {
	began time.Time
	last  int
}

// windowSet is a set of windows whose rates add at the stop, a trip's or the
// timetable's, with the run of each: runs[k] is the run of windows[k].
type windowSet struct {
	windows []stopWindow
	runs    []stopRun
}

// runsOf lays out the run of each of a set's windows once, so takenOver can
// look them up for every passing it judges. Where two windows end, or begin,
// at the same time, the first of them in the set is the link. A window that
// ends as it begins is no link, or a run could chain to itself.
func runsOf(windows []stopWindow) []stopRun {
	ending := make(map[int64]int, len(windows))
	starting := make(map[int64]int, len(windows))
	for k, w := range windows {
		if !w.from.Before(w.to) {
			continue
		}
		if _, ok := ending[w.to.UnixNano()]; !ok {
			ending[w.to.UnixNano()] = k
		}
		if _, ok := starting[w.from.UnixNano()]; !ok {
			starting[w.from.UnixNano()] = k
		}
	}
	runs := make([]stopRun, len(windows))
	order := make([]int, len(windows))
	for k := range order {
		order[k] = k
	}
	// The window before one begins before it, so in order of start each
	// run's start is laid out before the windows that carry it on.
	slices.SortFunc(order, func(a, b int) int { return windows[a].from.Compare(windows[b].from) })
	for _, k := range order {
		runs[k].began = windows[k].from
		if before, ok := ending[windows[k].from.UnixNano()]; ok {
			runs[k].began = runs[before].began
		}
	}
	// The window after one ends after it, so from the latest end each run's
	// last window is laid out before the windows that lead to it.
	slices.SortFunc(order, func(a, b int) int { return windows[b].to.Compare(windows[a].to) })
	for _, k := range order {
		runs[k].last = k
		if after, ok := starting[windows[k].to.UnixNano()]; ok {
			runs[k].last = runs[after].last
		}
	}
	return runs
}

// timeSpan is from up to but not including to.
type timeSpan struct {
	from, to time.Time
}

// ScheduleStops lays out the frequent service at each stop in schedules from
// a direction's trips on the service day starting at dayStart, keys being
// each trip's StopKeys. Every trip that boards at a stop other than its last
// counts there: a trip in frequencies.txt adds its
// windows, shifted to when its runs reach the stop, and a timetabled trip its
// departure to the stop's timetable. Analytics lays out the stops it measures
// gaps at this way, and the bunched alert the stop a vehicle is heading to,
// so the two agree on how often a stop is served.
func ScheduleStops(schedules map[StopKey]*StopSchedule, trips []*rider.TripInfo, keys [][]StopKey, dayStart time.Time) {
	departures := make(map[StopKey][]time.Time)
	for j, trip := range trips {
		if len(keys[j]) == 0 {
			continue
		}
		rows := trip.Frequencies()
		for i, key := range keys[j][:len(keys[j])-1] {
			s, ok := schedules[key]
			if !ok || trip.StopTimes[i].NoPickup {
				continue
			}
			if trip.InFrequencies() {
				s.addTrip(rows, dayStart, trip.StopTimes[i].Departure-trip.StopTimes[0].Departure)
			} else {
				departures[key] = append(departures[key], dayStart.Add(trip.StopTimes[i].Departure))
			}
		}
	}
	for key, times := range departures {
		schedules[key].setTimetable(times)
	}
}

// addTrip adds a trip's frequencies.txt rows on the service day starting at
// dayStart, its runs reaching the stop offset after leaving the first. A row
// with no headway is a single run, which sets no gap between vehicles.
func (s *StopSchedule) addTrip(rows []rider.Frequency, dayStart time.Time, offset time.Duration) {
	windows := make([]stopWindow, 0, len(rows))
	for _, row := range rows {
		if row.Headway <= 0 {
			continue
		}
		windows = append(windows, stopWindow{from: dayStart.Add(row.StartTime + offset), to: dayStart.Add(row.EndTime + offset), headway: row.Headway})
	}
	s.trips = append(s.trips, windowSet{windows, runsOf(windows)})
}

// setTimetable sets the stop's timetable: when the direction's timetabled
// trips are due to leave it, in any order. Two trips due at the same time
// are one departure, as a rider waiting there sees them. Where two
// departures in a row are no more than FrequentSpacing apart, the timetable
// is frequent service, and their spacing is the scheduled gap of a vehicle
// passing nearer the later of them than any other departure: from halfway
// after the earlier up to halfway to the next. So a vehicle on time, or a
// little early or late, is judged against the gap riders waiting for it were
// promised, not the one after it. The first spacing of a run of them holds
// from its first departure, and the last up to its last departure, then a
// spacing more, as a frequencies.txt window is held past its end. Further
// apart, the timetable is not measured by gaps.
func (s *StopSchedule) setTimetable(departures []time.Time) {
	times := slices.SortedFunc(slices.Values(departures), time.Time.Compare)
	times = slices.CompactFunc(times, time.Time.Equal)
	// frequent reports whether the spacing up to the i'th departure is.
	frequent := func(i int) bool {
		return i > 0 && i < len(times) && times[i].Sub(times[i-1]) <= FrequentSpacing
	}
	halfway := func(i int) time.Time { return times[i-1].Add(times[i].Sub(times[i-1]) / 2) }
	s.timetable = make([]stopWindow, 0, len(times))
	s.timetabled = make([]time.Time, 0, len(times))
	for i, at := range times {
		if frequent(i) || frequent(i+1) {
			s.timetabled = append(s.timetabled, at)
		}
		if !frequent(i) {
			continue
		}
		w := stopWindow{from: times[i-1], to: at, headway: at.Sub(times[i-1])}
		if frequent(i - 1) {
			w.from = halfway(i)
		}
		if frequent(i + 1) {
			w.to = halfway(i + 1)
		}
		s.timetable = append(s.timetable, w)
	}
	s.timetableRuns = runsOf(s.timetable)
}

// TimetabledAt reports whether a timetabled trip due to leave the stop at at
// is part of the timetable's frequent service there. Its runs are then in
// the order of vehicles at the stop; otherwise On time alone judges them.
func (s *StopSchedule) TimetabledAt(at time.Time) bool {
	_, found := slices.BinarySearchFunc(s.timetabled, at, time.Time.Compare)
	return found
}

// due are the sets of windows whose rates add at the stop: each trip's, and
// the timetable's.
func (s *StopSchedule) due() []windowSet {
	return append(slices.Clip(s.trips), windowSet{s.timetable, s.timetableRuns})
}

// stretches are the spans of scheduled service at the stop, in time order:
// every window, each held one headway past its end so a late last run still
// counts, joined where they meet or overlap. A gap is judged only between two
// passings in one stretch, so the evening's first run is not a gap after the
// morning's last.
func (s *StopSchedule) stretches() []timeSpan {
	var spans []timeSpan
	for _, set := range s.due() {
		for _, w := range set.windows {
			spans = append(spans, timeSpan{w.from, w.to.Add(w.headway)})
		}
	}
	slices.SortFunc(spans, func(a, b timeSpan) int { return a.from.Compare(b.from) })
	out := make([]timeSpan, 0, len(spans))
	for _, span := range spans {
		if n := len(out); n > 0 && !span.from.After(out[n-1].to) {
			if span.to.After(out[n-1].to) {
				out[n-1].to = span.to
			}
			continue
		}
		out = append(out, span)
	}
	return out
}

// stretchAt is the index of the stretch that holds t, or -1.
func stretchAt(stretches []timeSpan, t time.Time) int {
	return slices.IndexFunc(stretches, func(span timeSpan) bool {
		return !t.Before(span.from) && t.Before(span.to)
	})
}

// GapAt is the scheduled gap at the stop at t, to the second: one over the
// sum of the rates of the trips and the timetable due there then, so two
// patterns every 10 minutes that share the stop make it every 5. A trip's
// rate is one run a headway in the window that holds t or, failing that, in
// the window that ended less than a headway before it, so a late last run is
// held to the gap it was due at. The timetable's is one run a spacing, the
// spacing up to its departure nearest t, as setTimetable lays them out.
// Either counts only until another trip or the timetable takes over from
// that window (takenOver). It is zero when nothing is due, which no stretch
// holds, and a second at the least.
func (s *StopSchedule) GapAt(t time.Time) time.Duration {
	due := s.due()
	found := make([]int, len(due))
	for i, set := range due {
		found[i] = windowAt(set.windows, t)
	}
	rate := 0.0
	for i, k := range found {
		if k >= 0 && !takenOver(due, found, i) {
			rate += 1 / due[i].windows[k].headway.Seconds()
		}
	}
	if rate == 0 {
		return 0
	}
	return max(time.Second, time.Duration(math.Round(1/rate))*time.Second)
}

// takenOver reports whether another set of due has taken over from w, the
// window of due[i] that windowAt found (found has each set's index, or -1):
// one due then whose run began after the last headway of w's run did, so
// that at most one of w's runs is due after it began, or, once w has ended,
// began just as w ended, carrying on from it as a trip's own next row would.
// w's run is followed to its end, and on into any other trip's or the
// timetable's that begins just as it ends (until), so a trip written as
// back-to-back rows or as one trip a row, and a frequent timetable, laid out
// a window a spacing, are measured to the end of their service, not of the
// window that holds the time. A trip's window that ends as another trip's
// begins is then held no longer, just as a trip's own next row comes before
// the row that has just ended, so the same service gets the same gap whether
// a feed writes it as rows of one trip or as one trip a row. Each trip's
// windows are shifted by its own time to the stop, so where the next trip is
// quicker to it, its first run is due there before w ends, and w counts no
// more from that run on, through the next trip's last headway too. The other
// set's run is followed back the same way to where it began (since), unless
// it begins just as w ends. A set already running as the last headway of w's
// run began, two patterns sharing the stop, does not take over. Nor does one that began no later than w's
// run did, when that run is shorter than a headway. So a set only takes over
// from one whose run began before its own, carrying it on or not, and the
// set due whose run began last always counts.
func takenOver(due []windowSet, found []int, i int) bool {
	w, began := due[i].windows[found[i]], due[i].runs[found[i]].began
	for j, k := range found {
		if j == i || k < 0 {
			continue
		}
		v, start := due[j].windows[k], due[j].runs[k].began
		if !start.Equal(w.to) {
			start = since(due, i, j, k)
		}
		if !start.After(began) {
			continue
		}
		if start.Equal(w.to) && v.to.After(w.to) {
			return true
		}
		if end := until(due, j, i, found[i]); start.After(end.to.Add(-end.headway)) {
			return true
		}
	}
	return false
}

// since is when the run of due[j].windows[k] began, followed back from its
// start into any run of another set but due[skip] that ends just as it
// begins, and so on: the earliest of those. It is until the other way round,
// so a trip written one trip a row has begun when its first row did, as it
// would have written as rows of one trip, and does not take over from a set
// that was running beside it all along. due[skip] is the set asked about:
// where its own window ends just as this run begins, takenOver doesn't ask,
// as that run carries the asking set's on, whichever other run also ends
// there.
func since(due []windowSet, skip, j, k int) time.Time {
	began := due[j].runs[k].began
	starts := []time.Time{began}
	for n := 0; n < len(starts); n++ {
		at := starts[n]
		for x, set := range due {
			if x == skip {
				continue
			}
			for y, v := range set.windows {
				if !v.to.Equal(at) || !v.from.Before(at) || set.runs[y].last != y {
					continue
				}
				start := set.runs[y].began
				if !slices.ContainsFunc(starts, start.Equal) {
					starts = append(starts, start)
				}
				if start.Before(began) {
					began = start
				}
			}
		}
	}
	return began
}

// until is the last window of the run of due[i].windows[k], followed on from
// its end into any run of another set but due[skip] that begins just as it
// ends, and so on: of those, the latest to end, or of two that end together,
// the one whose last headway began later. A window partway through another
// set's run carries nothing on, as that run began before. due[skip] is the
// set asking whether it takes over, and its own window beginning as the run
// ends is the handover, not more of the run. Where two sets carry on from the
// same end, as two patterns each written one trip a row do, each end is
// followed once. Where a run begins just as both this run and the asking
// set's end, the feed doesn't say which it carries on, and as rows of one
// trip it could be either's: it carries this one on, so the asking set
// doesn't take over.
func until(due []windowSet, skip, i, k int) stopWindow {
	end := due[i].windows[due[i].runs[k].last]
	ends := []time.Time{end.to}
	for n := 0; n < len(ends); n++ {
		at := ends[n]
		for j, set := range due {
			if j == skip {
				continue
			}
			for x, v := range set.windows {
				if !v.from.Equal(at) || !v.to.After(at) || !set.runs[x].began.Equal(at) {
					continue
				}
				last := set.windows[set.runs[x].last]
				if !slices.ContainsFunc(ends, last.to.Equal) {
					ends = append(ends, last.to)
				}
				if last.to.After(end.to) || last.to.Equal(end.to) && last.to.Add(-last.headway).After(end.to.Add(-end.headway)) {
					end = last
				}
			}
		}
	}
	return end
}

// holding is the index of the one of windows that holds t, or -1.
func holding(windows []stopWindow, t time.Time) int {
	return slices.IndexFunc(windows, func(w stopWindow) bool {
		return !t.Before(w.from) && t.Before(w.to)
	})
}

// windowAt is the index of the one of a set's windows that holds t, or else
// of the latest to end of those whose last headway does, or -1. A set's
// windows never overlap: frequencies.txt allows none between a trip's, and a
// timetable's follow one another. So at most one holds t, but a short window
// can end inside the last headway of the one before it.
func windowAt(windows []stopWindow, t time.Time) int {
	if k := holding(windows, t); k >= 0 {
		return k
	}
	found := -1
	for k, w := range windows {
		if !t.Before(w.to) && t.Before(w.to.Add(w.headway)) && (found < 0 || w.to.After(windows[found].to)) {
			found = k
		}
	}
	return found
}
