package reporting

import (
	"math"
	"time"
)

// The measures of the Analytics page, as ?metric= names them.
const (
	MetricOnTime   = "on_time"
	MetricTripsRun = "trips_run"
	MetricEarly    = "early"
	MetricLate     = "late"
	MetricNoReport = "no_report"
	MetricBunched  = "bunched"
	MetricLongGaps = "long_gaps"
)

// ReportCounts are the counts the page takes its shares from: a route's, a
// day's, an hour's or a whole period's.
type ReportCounts struct {
	Scheduled int
	Run       int
	OnTime    int
	Early     int
	Late      int
	Unknown   int
	// Gaps is the gaps between vehicles on headway trips.
	Gaps GapCounts
}

func (c *ReportCounts) Add(o ReportCounts) {
	c.Scheduled += o.Scheduled
	c.Run += o.Run
	c.OnTime += o.OnTime
	c.Early += o.Early
	c.Late += o.Late
	c.Unknown += o.Unknown
	c.Gaps.AddCounts(o.Gaps)
}

// AddCounts adds o's gaps to c's.
func (c *GapCounts) AddCounts(o GapCounts) {
	c.Gaps += o.Gaps
	c.Bunched += o.Bunched
	c.LongGaps += o.LongGaps
	c.Unknown += o.Unknown
	c.SumGapS += o.SumGapS
	c.SumGapSq += o.SumGapSq
	c.SumScheduledS += o.SumScheduledS
	c.SumScheduledSq += o.SumScheduledSq
}

// Judged is the stops known to be on time, early or late.
func (c ReportCounts) Judged() int { return c.OnTime + c.Early + c.Late }

// Measure is one of the page's measures as a percentage, nil when there is
// nothing to take it of.
func (c ReportCounts) Measure(metric string) *float64 {
	switch metric {
	case MetricTripsRun:
		return Share(c.Run, c.Scheduled)
	case MetricEarly:
		return Share(c.Early, c.Judged())
	case MetricLate:
		return Share(c.Late, c.Judged())
	case MetricNoReport:
		return Share(c.Unknown, c.Judged()+c.Unknown)
	case MetricBunched:
		return Share(c.Gaps.Bunched, c.Gaps.Gaps)
	case MetricLongGaps:
		return Share(c.Gaps.LongGaps, c.Gaps.Gaps)
	}
	return Share(c.OnTime, c.Judged())
}

func Share(n, of int) *float64 {
	if of == 0 {
		return nil
	}
	p := float64(n) * 100 / float64(of)
	return &p
}

// OnTimeSplit is how stops stood against the timetable, as whole percentages
// of the stops judged. Known is false when none was judged, and the shares
// then say nothing.
type OnTimeSplit struct {
	Known   bool
	Percent int
	Early   int
	Late    int
}

// newOnTimeSplit rounds each share on its own, so each is the number the
// page shows for it elsewhere; the three can add up to 99 or 101.
func newOnTimeSplit(onTime, early, late int) OnTimeSplit {
	judged := onTime + early + late
	if judged == 0 {
		return OnTimeSplit{}
	}
	whole := func(n int) int { return int(math.Round(float64(n) * 100 / float64(judged))) }
	return OnTimeSplit{Known: true, Percent: whole(onTime), Early: whole(early), Late: whole(late)}
}

func (c ReportCounts) Split() OnTimeSplit { return newOnTimeSplit(c.OnTime, c.Early, c.Late) }

// AllCounts is the route's counts as counts adds them up from its hours,
// with the gaps between vehicles in each of its directions.
func (r RouteDayTotals) AllCounts() ReportCounts {
	c := r.Counts()
	for _, d := range r.Gaps {
		for _, h := range d.Hours {
			c.Gaps.AddCounts(h.GapCounts)
		}
	}
	return c
}

// AllCounts adds up the day's routes with their gaps between vehicles.
func (d DayTotals) AllCounts() ReportCounts {
	var c ReportCounts
	for _, r := range d.Routes {
		c.Add(r.AllCounts())
	}
	return c
}

// serviceHour is the hour of rep's service day that t falls in, on the
// agency's clock: 24 and up after midnight, so the last trips of a day sort
// after its evening.
func serviceHour(rep *ServiceReport, t time.Time) int {
	day, _ := time.Parse(ReportDateLayout, rep.Date)
	local := t.In(rep.Location)
	y, m, d := local.Date()
	return local.Hour() + 24*int(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Sub(day).Hours()/24)
}

// Tone names a verdict for the page to colour by.
func (v StopVerdict) Tone() string {
	switch v {
	case StopOnTime:
		return "on-time"
	case StopEarly:
		return "early"
	case StopLate:
		return "late"
	}
	return "unknown"
}
