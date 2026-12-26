package main

import (
	"fmt"
	"io"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

func printRunNotes(out io.Writer, ended *endedRuns) {
	if first, last := ended.span(); !first.IsZero() {
		fmt.Fprintf(out, "%d ended trips, of service days %s to %s\n", len(ended.runs), first.Format(time.DateOnly), last.Format(time.DateOnly))
	}
	if ended.unscheduled > 0 {
		fmt.Fprintf(out, "%d ended trips are of a trip the schedule no longer has and were left out\n", ended.unscheduled)
	}
	if ended.undated > 0 {
		fmt.Fprintf(out, "%d ended trips started on no day their trip runs and were left out\n", ended.undated)
	}
}

// printReport writes what a replay scored: for each way of predicting, the
// mean miss and the miss nine predictions in ten were under, in seconds.
func printReport(w io.Writer, r arrivals.Report) {
	fmt.Fprintf(w, "runs replayed %d, stretches learned %d, predictions scored %d\n", r.Runs, r.Stretches, r.All.Learned.Count())
	if r.All.Learned.Count() == 0 {
		fmt.Fprintln(w, "nothing to score: no run reached two stops of a timetabled trip")
		return
	}

	fmt.Fprintln(w, "\nmean miss in seconds (and the miss 9 in 10 were under)")
	fmt.Fprintf(w, "%-18s %11s  %-12s %-12s %-12s %s\n", "stop ahead by", "predictions", "timetable", "with delay", "learned", "learned against with delay")
	bounds := arrivals.Horizons()
	for i := range r.ByHorizon {
		label := fmt.Sprintf("over %d min", int(bounds[len(bounds)-1].Minutes()))
		switch {
		case i == 0:
			label = fmt.Sprintf("under %d min", int(bounds[0].Minutes()))
		case i < len(bounds):
			label = fmt.Sprintf("%d to %d min", int(bounds[i-1].Minutes()), int(bounds[i].Minutes()))
		}
		printScores(w, label, &r.ByHorizon[i])
	}
	printScores(w, "all", &r.All)

	fmt.Fprintln(w, "\nby week of the replay, each week predicted with what the weeks before it taught")
	for i := range r.ByWeek {
		printScores(w, fmt.Sprintf("week %d", i+1), &r.ByWeek[i])
	}

	n := float64(r.All.Learned.Count())
	fmt.Fprintf(w, "\nlearned was the closer in %.0f%% of predictions; with delay was closer by over a minute in %.0f%%\n",
		100*float64(r.All.LearnedCloser)/n, 100*float64(r.All.DelayMuchCloser)/n)
	fmt.Fprintln(w, "timetable: the scheduled arrival. with delay: that plus the delay measured, today's feed. learned: arrival predictions.")
}

func printScores(w io.Writer, label string, s *arrivals.Scores) {
	if s.Learned.Count() == 0 {
		fmt.Fprintf(w, "%-18s %11d\n", label, 0)
		return
	}
	cell := func(t *arrivals.Tally) string {
		return fmt.Sprintf("%.0f (%.0f)", t.Mean().Seconds(), t.Within(0.9).Seconds())
	}
	change := "the same"
	if delay, learned := s.Delay.Mean(), s.Learned.Mean(); delay > 0 && learned != delay {
		change = fmt.Sprintf("%.1f%% lower", 100*(1-learned.Seconds()/delay.Seconds()))
		if learned > delay {
			change = fmt.Sprintf("%.1f%% HIGHER", 100*(learned.Seconds()/delay.Seconds()-1))
		}
	}
	fmt.Fprintf(w, "%-18s %11d  %-12s %-12s %-12s %s\n", label, s.Learned.Count(), cell(&s.Timetable), cell(&s.Delay), cell(&s.Learned), change)
}

// parseDay reads a -score-from day as the start of that service day on tz's
// clock, as rider.ServiceDayStart gives it to the runs, and "" as no day:
// score everything. On the day a clock goes forward the service day starts an
// hour before that day's midnight.
func parseDay(s string, tz *time.Location) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	day, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("-score-from %q is not YYYY-MM-DD", s)
	}
	return rider.ServiceDayStart(day.Format("20060102"), tz)
}
