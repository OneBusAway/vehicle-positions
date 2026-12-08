package reporting

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// ReportFixWindow is how close in time a fix must be, on each side, to the
// moment a vehicle passed a stop for that moment to count as known. Two
// minutes is two report intervals of slack for either driver app, and short
// enough that a vehicle cannot have stood at the stop for long unseen. A stop
// with a wider gap around it is unknown, not late: the phone lost signal or
// the app stopped, and the report cannot tell how the vehicle ran there.
const ReportFixWindow = 2 * time.Minute

// StopVerdict is how a run passed one stop.
type StopVerdict int

const (
	stopUnknown StopVerdict = iota
	stopOnTime
	stopEarly
	stopLate
)

// PlacedFix is a location point placed on its trip's shape.
type PlacedFix struct {
	at    time.Time
	Along float64
}

// RunEvaluation is how one run of a scheduled trip kept to the schedule.
type RunEvaluation struct {
	// departure is how far from schedule the run left its first stop, and
	// arrival how far from schedule it reached its last; positive is late.
	// Each is nil when unknown.
	departure *time.Duration
	arrival   *time.Duration
	counts    stopCounts
	// repeat is a run by a driver who has an earlier run of the same trip,
	// which is judged for the two together.
	repeat bool
}

// stopCounts tallies the verdicts at the stops a run is judged at.
type stopCounts struct {
	onTime, early, late, unknown int
}

func (c *stopCounts) add(v StopVerdict) {
	switch v {
	case stopOnTime:
		c.onTime++
	case stopEarly:
		c.early++
	case stopLate:
		c.late++
	default:
		c.unknown++
	}
}

func (c *stopCounts) merge(o stopCounts) {
	c.onTime += o.onTime
	c.early += o.early
	c.late += o.late
	c.unknown += o.unknown
}

// onTimePercent is the share of the stops with a known passing time that were
// passed on time, or nil when none is known.
func (c stopCounts) onTimePercent() *float64 {
	return percent(c.onTime, c.onTime+c.early+c.late)
}

// unknownPercent is the share of the judged stops with no known passing
// time, or nil when no stop was judged.
func (c stopCounts) unknownPercent() *float64 {
	return percent(c.unknown, c.onTime+c.early+c.late+c.unknown)
}

// percent is part of whole as a percentage to one decimal place, or nil when
// whole is zero.
func percent(part, whole int) *float64 {
	if whole == 0 {
		return nil
	}
	p := math.Round(1000*float64(part)/float64(whole)) / 10
	return &p
}

// Verdict judges a deviation from schedule, positive late, against the
// on-time window. Both ends of the window are on time.
func (s ReportSettings) Verdict(deviation time.Duration) StopVerdict {
	switch {
	case deviation < -s.OnTimeEarly:
		return stopEarly
	case deviation > s.OnTimeLate:
		return stopLate
	}
	return stopOnTime
}

// EvaluateRuns judges trip on the service day starting at dayStart from the
// trails of the driver trips that ran it, one trail a run. A run leaves the first stop when it is more than
// tracking.StoppedAtDistance past it, the distance at which the feed stops calling it
// STOPPED_AT the stop, so a driver waiting at the first stop before departure
// is not counted early; it reaches the last stop when it comes within that
// distance of it. Every other stop is judged on departure too, the moment a
// timetable's times are kept to.
//
// The stops judged are the trip's timepoints, or every stop when the feed
// marks none of them. A trip whose shape was drawn through its stops is not
// placed at all, as tracking.TripLocator does not place one, so every stop is unknown.
//
// A trip run more than once is judged at each stop on the first run known to
// have passed it. Each run is placed and followed on its own: two vehicles'
// points put together read as one vehicle jumping between them, and a time
// worked out across the jump is one that neither vehicle kept.
func EvaluateRuns(trip *rider.TripInfo, dayStart time.Time, trails [][]model.LocationPoint, s ReportSettings) RunEvaluation {
	whole, _ := judgeRuns(trip, dayStart, placeRuns(trip, trails, s), s)
	return whole
}

// evaluateRuns is EvaluateRuns, and each run judged for the driver who ran
// it, in the order of trails; drivers is who ran each of them.
//
// A driver's runs of the trip, say one ended and started again in the app,
// are one trip run and judged together, on the first of them: a later one
// is a repeat, which counts nothing more. A trip is shared when more than
// one driver's vehicle was placed on it, so a run that placed no fix shares
// nothing. On a trip that is not shared the driver whose vehicle was placed
// has the trip's figures, a stop with no report included, and so has every
// driver of a trip nobody was placed on, as each would alone. On a shared
// trip each driver is judged on their own runs, at the stops from the first
// to the last their vehicle is known to have passed, timepoint or not: the
// part of the trip that driver drove. A stop outside it is another
// driver's, or nobody's, and is no missing report of theirs; a stop two of
// them passed is judged for both.
func evaluateRuns(trip *rider.TripInfo, dayStart time.Time, trails [][]model.LocationPoint, drivers []int64, s ReportSettings) (RunEvaluation, []RunEvaluation) {
	runs := placeRuns(trip, trails, s)
	whole, _ := judgeRuns(trip, dayStart, runs, s)
	if len(trails) == 1 {
		return whole, []RunEvaluation{whole}
	}

	placed := make(map[int64][][]PlacedFix)
	for i, fixes := range runs {
		if len(fixes) > 0 {
			placed[drivers[i]] = append(placed[drivers[i]], fixes)
		}
	}
	each := make([]RunEvaluation, len(trails))
	judged := make(map[int64]bool, len(drivers))
	for i, driver := range drivers {
		if judged[driver] {
			each[i].repeat = true
			continue
		}
		judged[driver] = true
		own := placed[driver]
		switch {
		case len(placed) == 0, len(placed) == 1 && own != nil:
			each[i] = whole
		case own != nil:
			each[i] = judgeDriven(trip, dayStart, own, s)
		}
	}
	return whole, each
}

// placeRuns places each of trails on trip's shape, in their order. A trip
// whose shape was drawn through its stops has no run placed.
func placeRuns(trip *rider.TripInfo, trails [][]model.LocationPoint, s ReportSettings) [][]PlacedFix {
	runs := make([][]PlacedFix, len(trails))
	if trip.ShapeFromStops {
		return runs
	}
	for i, points := range trails {
		runs[i] = PlaceFixes(trip, points, s.MaxShapeDistance)
	}
	return runs
}

// judgeDriven judges trip from one driver's runs of it, counting the judged
// stops from the first stop to the last their vehicle is known to have
// passed. The two are looked for among all the trip's stops, so a timepoint
// with no report next to a stop the vehicle was seen at is a stop with no
// report, not one outside the part the driver drove.
func judgeDriven(trip *rider.TripInfo, dayStart time.Time, runs [][]PlacedFix, s ReportSettings) RunEvaluation {
	eval, verdicts := judgeRuns(trip, dayStart, runs, s)
	eval.counts = stopCounts{}
	passed := func(i int) bool {
		_, ok := firstPassedAt(runs, judgedAt(trip, i))
		return ok
	}
	first := 0
	for first < len(trip.StopTimes) && !passed(first) {
		first++
	}
	last := len(trip.StopTimes) - 1
	for last > first && !passed(last) {
		last--
	}
	for n, i := range JudgedStops(trip.StopTimes) {
		if i >= first && i <= last {
			eval.counts.add(verdicts[n])
		}
	}
	return eval
}

// judgeRuns judges trip from runs, the fixes of each of its runs placed on
// its shape, and returns with the evaluation the verdict at each stop
// JudgedStops lists, in their order.
func judgeRuns(trip *rider.TripInfo, dayStart time.Time, runs [][]PlacedFix, s ReportSettings) (RunEvaluation, []StopVerdict) {
	last := len(trip.StopTimes) - 1
	departure := func(i int) (time.Duration, bool) {
		at, ok := firstPassedAt(runs, LeftStopAt(trip, i))
		return at.Sub(dayStart.Add(trip.StopTimes[i].Departure)), ok
	}
	arrival := func(i int) (time.Duration, bool) {
		stop := trip.StopTimes[i]
		at, ok := firstPassedAt(runs, judgedAt(trip, i))
		return at.Sub(dayStart.Add(stop.Arrival)), ok
	}

	var eval RunEvaluation
	if d, ok := departure(0); ok {
		eval.departure = &d
	}
	if d, ok := arrival(last); ok {
		eval.arrival = &d
	}
	judged := JudgedStops(trip.StopTimes)
	verdicts := make([]StopVerdict, 0, len(judged))
	for _, i := range judged {
		judge := departure
		if i == last {
			judge = arrival
		}
		verdict := stopUnknown
		if d, ok := judge(i); ok {
			verdict = s.Verdict(d)
		}
		eval.counts.add(verdict)
		verdicts = append(verdicts, verdict)
	}
	return eval, verdicts
}

// LeftStopAt is how far along trip's shape a run has left its i'th stop:
// tracking.StoppedAtDistance past it, or the end of the shape if that is nearer. On
// time judges a departure there, the gaps between vehicles are measured there
// and a trip's first stretch is timed from there (internal/arrivals), so all
// three agree on when a vehicle left a stop.
func LeftStopAt(trip *rider.TripInfo, i int) float64 {
	return math.Min(trip.StopTimes[i].AlongShape+tracking.StoppedAtDistance, trip.Shape.Length)
}

// judgedAt is how far along trip's shape a run is when its i'th stop is
// judged: where it has left the stop, or at the last stop where it reaches
// it.
func judgedAt(trip *rider.TripInfo, i int) float64 {
	if i == len(trip.StopTimes)-1 {
		return math.Max(trip.StopTimes[i].AlongShape-tracking.StoppedAtDistance, 0)
	}
	return LeftStopAt(trip, i)
}

// JudgedStops returns the indexes of the stops a run is judged at: the
// timepoints, or all of them when the feed marks none.
func JudgedStops(stops []rider.StopTimeInfo) []int {
	judged := make([]int, 0, len(stops))
	for i, stop := range stops {
		if stop.Timepoint {
			judged = append(judged, i)
		}
	}
	if len(judged) > 0 {
		return judged
	}
	for i := range stops {
		judged = append(judged, i)
	}
	return judged
}

// PlaceFixes places a trip's points on its shape as tracking.TripLocator places a
// driver vehicle's reports: in time order, each projected from where the one
// before it was placed, the first from the start of the shape, and a point
// further from the shape than the off-route distance plus its own accuracy
// left out with the hint carried past it. The hint keeps the two legs of an
// out-and-back, and the two passes of a loop, apart.
func PlaceFixes(trip *rider.TripInfo, points []model.LocationPoint, maxShapeDistance float64) []PlacedFix {
	sorted := slices.Clone(points)
	slices.SortStableFunc(sorted, func(a, b model.LocationPoint) int { return cmp.Compare(a.Timestamp, b.Timestamp) })

	fixes := make([]PlacedFix, 0, len(sorted))
	hint := 0.0
	for _, p := range sorted {
		proj := trip.Shape.Project(rider.LatLon{Lat: p.Latitude, Lon: p.Longitude}, &hint)
		tolerance := maxShapeDistance
		if p.Accuracy != nil {
			tolerance += math.Max(*p.Accuracy, 0)
		}
		if proj.DistanceToShape > tolerance {
			continue
		}
		fixes = append(fixes, PlacedFix{at: time.Unix(p.Timestamp, 0), Along: proj.AlongShape})
		hint = proj.AlongShape
	}
	return fixes
}

// firstPassedAt is when the first of a trip's runs got target metres along
// the shape, unknown when no run's passing time is known.
func firstPassedAt(runs [][]PlacedFix, target float64) (time.Time, bool) {
	var first time.Time
	known := false
	for _, fixes := range runs {
		if at, ok := PassedAt(fixes, target); ok && (!known || at.Before(first)) {
			first, known = at, true
		}
	}
	return first, known
}

// PassedAt is when the vehicle first got target metres along the shape,
// interpolated between the last fix short of it and the first fix at or past
// it, to the second. It is unknown when no fix got that far, when the first
// fix was already there, and when either fix is more than ReportFixWindow
// from the moment.
func PassedAt(fixes []PlacedFix, target float64) (time.Time, bool) {
	for j, fix := range fixes {
		if fix.Along < target {
			continue
		}
		if j == 0 {
			return time.Time{}, false
		}
		before := fixes[j-1]
		fraction := (target - before.Along) / (fix.Along - before.Along)
		at := before.at.Add(time.Duration(fraction * float64(fix.at.Sub(before.at)))).Round(time.Second)
		if at.Sub(before.at) > ReportFixWindow || fix.at.Sub(at) > ReportFixWindow {
			return time.Time{}, false
		}
		return at, true
	}
	return time.Time{}, false
}
