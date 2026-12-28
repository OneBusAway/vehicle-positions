package arrivals

import (
	"iter"
	"math"
	"slices"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// Run is one run of a trip that has ended, as a replay takes it.
type Run struct {
	Trip *rider.TripInfo
	// DayStart is when the run's service day began.
	DayStart time.Time
	// TimetableOrigin shifts the template clock to an exact frequency run.
	// A zero value uses DayStart for regular trips and skips scoring for
	// frequency trips whose run has no known timetable.
	TimetableOrigin time.Time
	// Reached is when the vehicle reached each of the trip's stops, and for
	// the first stop left it, as Reached works it out of a trail. A stop's
	// time is zero when it is not known.
	Reached []time.Time
}

// horizonEnds are how far ahead, by the timetable, a replay's predictions are
// told apart: under 5 minutes, 5 to 10, 10 to 20, 20 to 40, and over.
var horizonEnds = [...]time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute}

// Horizons is the bounds of Report.ByHorizon's bands: band i is from
// Horizons()[i-1] up to Horizons()[i], the first from now and the last
// without end.
func Horizons() []time.Duration { return horizonEnds[:] }

// Report is how a replay's predictions scored.
type Report struct {
	// Runs is how many runs were replayed and Stretches how many stretches
	// they taught.
	Runs      int
	Stretches int
	All       Scores
	// ByHorizon is the same predictions by how far ahead of the vehicle, by
	// the timetable, the stop was.
	ByHorizon [len(horizonEnds) + 1]Scores
	// ByWeek is the same by the week of the replay the run was in, which
	// shows the misses fall as the weeks before teach.
	ByWeek []Scores
}

// Scores is how far three ways of saying when a vehicle reaches a stop ahead
// of it missed, over the same predictions.
type Scores struct {
	// Timetable is the stop's scheduled arrival.
	Timetable Tally
	// Delay is the scheduled arrival plus the delay measured when the
	// prediction was made: what a reader of today's feed works out.
	Delay Tally
	// Learned is Predict.
	Learned Tally
	// LearnedCloser is how many predictions Learned was closer in than
	// Delay, and DelayMuchCloser how many Delay was more than a minute
	// closer in.
	LearnedCloser   int
	DelayMuchCloser int
}

func (s *Scores) add(timetable, delay, learned time.Duration) {
	s.Timetable.add(timetable)
	s.Delay.add(delay)
	s.Learned.add(learned)
	if learned < delay {
		s.LearnedCloser++
	}
	if learned > delay+time.Minute {
		s.DelayMuchCloser++
	}
}

// Replay plays ended runs back in the order they were driven and scores, for
// each stop a run reached, what would have been predicted for every stop
// still ahead of it against when the vehicle got there. A run is predicted
// with what the runs of the days before its own taught, so a day's runs teach
// only once the day is over and their final observations are available.
//
// runs must come a service day at a time, the earliest day first. Runs of a
// day before scoreFrom teach and are not scored. tz is the agency's clock.
//
// A prediction is made at a stop, where the delay is measured as tracking
// measures it there, and not between stops: the part of a stretch still ahead
// of a vehicle on it is not replayed. A headway run teaches. An exact frequency
// run is also scored when its timetable origin is known.
func Replay(runs iter.Seq[Run], tz *time.Location, scoreFrom time.Time) Report {
	table := NewTable(nil)
	var report Report
	var first, day time.Time
	type completedRun struct {
		lastObservation time.Time
		stretches       []Stretch
	}
	var pending []completedRun
	for run := range runs {
		if !run.DayStart.Equal(day) {
			// After the learning count caps, the most recent observations
			// carry more weight. Fold runs in the order they completed.
			slices.SortStableFunc(pending, func(a, b completedRun) int {
				return a.lastObservation.Compare(b.lastObservation)
			})
			later := pending[:0]
			for _, past := range pending {
				if past.lastObservation.After(run.DayStart) {
					later = append(later, past)
					continue
				}
				for _, st := range past.stretches {
					table.learn(st)
				}
			}
			clear(pending[len(later):])
			pending, day = later, run.DayStart
		}
		if first.IsZero() {
			first = day
		}
		report.Runs++
		origin := run.TimetableOrigin
		if origin.IsZero() && !run.Trip.InFrequencies() {
			origin = day
		}
		if !day.Before(scoreFrom) && !origin.IsZero() {
			week := daysBetween(first, day, tz) / 7
			for len(report.ByWeek) <= week {
				report.ByWeek = append(report.ByWeek, Scores{})
			}
			report.score(table, run, origin, tz, &report.ByWeek[week])
		}
		stretches := stretchesBetween(run.Trip, run.Reached, tz)
		report.Stretches += len(stretches)
		if len(stretches) > 0 {
			var last time.Time
			for _, at := range run.Reached {
				last = laterOf(last, at)
			}
			pending = append(pending, completedRun{last, stretches})
		}
	}
	return report
}

// daysBetween is how many days the service day that began at b comes after
// the one that began at a, on tz's calendar. A service day begins twelve hours
// before its noon (rider.ServiceDayStart), and its date is that noon's.
// Counting dates and not hours keeps a day a clock change made 23 or 25 hours
// long from moving the days after it into another week.
func daysBetween(a, b time.Time, tz *time.Location) int {
	date := func(dayStart time.Time) time.Time {
		noon := dayStart.Add(12 * time.Hour).In(tz)
		return time.Date(noon.Year(), noon.Month(), noon.Day(), 0, 0, 0, 0, time.UTC)
	}
	return int(date(b).Sub(date(a)) / (24 * time.Hour))
}

// score adds what table predicts from each stop run reached, for every stop
// after it that the run also reached.
func (r *Report) score(table *Table, run Run, origin time.Time, tz *time.Location, week *Scores) {
	stops := run.Trip.StopTimes
	for i, now := range run.Reached {
		if now.IsZero() || !timed(run.Trip, i) {
			continue
		}
		// Leaving the first stop, the vehicle is as late as it left.
		delay := now.Sub(origin.Add(stops[0].Departure))
		if i > 0 {
			delay = tracking.DeviationAtStop(stops[i], origin, now)
		}
		if delay.Abs() > tracking.MaxScheduleDeviation {
			continue
		}
		for _, a := range predictFrom(table, run.Trip, origin, tz, i, 0, now, delay) {
			if a.Stop == i || run.Reached[a.Stop].IsZero() {
				continue
			}
			got := run.Reached[a.Stop]
			scheduled := origin.Add(stops[a.Stop].Arrival)
			misses := [3]time.Duration{got.Sub(scheduled).Abs(), got.Sub(scheduled.Add(delay.Round(time.Second))).Abs(), got.Sub(a.At).Abs()}

			band := 0
			for band < len(horizonEnds) && stops[a.Stop].Arrival-stretchClock(run.Trip, i) >= horizonEnds[band] {
				band++
			}
			for _, s := range []*Scores{&r.All, &r.ByHorizon[band], week} {
				s.add(misses[0], misses[1], misses[2])
			}
		}
	}
}

// learn adds one drive to what is kept, as the store does (FoldSegmentTime):
// the count stops at MaxRuns, from where each drive moves the means by one
// part in MaxRuns.
func (t *Table) learn(st Stretch) {
	s := slot{stopPair{st.FromStopID, st.ToStopID}, st.DayType, st.Hour}
	k := t.slots[s]
	k.runs = min(k.runs+1, MaxRuns)
	k.took += (st.Took.Seconds() - k.took) / float64(k.runs)
	k.scheduled += (st.Scheduled.Seconds() - k.scheduled) / float64(k.runs)
	t.put(s, k)
}

// A Tally keeps misses in bins tallyStep wide, up to an hour, which is enough
// to say what share of them were under some size.
const (
	tallyStep = 5 * time.Second
	tallyBins = int(time.Hour / tallyStep)
)

// Tally is how far a set of predictions missed by.
type Tally struct {
	count      int
	sumSeconds float64
	bins       [tallyBins + 1]int
}

func (t *Tally) add(miss time.Duration) {
	t.count++
	t.sumSeconds += miss.Seconds()
	t.bins[min(int(miss/tallyStep), tallyBins)]++
}

// Count is how many predictions were scored.
func (t *Tally) Count() int { return t.count }

// Mean is the mean miss, and 0 with nothing scored.
func (t *Tally) Mean() time.Duration {
	if t.count == 0 {
		return 0
	}
	return time.Duration(t.sumSeconds / float64(t.count) * float64(time.Second))
}

// Within is the miss that share of the predictions, from 0 to 1, were under:
// Within(0.9) is the 90th percentile. It is to five seconds, an hour for any
// miss longer than that, and 0 with nothing scored.
func (t *Tally) Within(share float64) time.Duration {
	need := int(math.Ceil(share * float64(t.count)))
	seen := 0
	for i, n := range t.bins {
		seen += int(n)
		if seen > 0 && seen >= need {
			return time.Duration(min(i+1, tallyBins)) * tallyStep
		}
	}
	return 0
}
