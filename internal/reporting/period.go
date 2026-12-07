package reporting

import (
	"context"
	"time"

	"golang.org/x/sync/errgroup"
)

// DayReporter works out the service report of one day.
type DayReporter func(ctx context.Context, day time.Time) (*ServiceReport, error)

// reportOf is report, or the reporter's own Report when it is nil.
func (r *ServiceReporter) reportOf(report DayReporter) DayReporter {
	if report != nil {
		return report
	}
	return func(ctx context.Context, day time.Time) (*ServiceReport, error) {
		return r.Report(ctx, day.Format(ReportDateLayout))
	}
}

// PeriodTotals adds up each of the days that end on last, oldest first.
// The days the reporter keeps totals for are read in one go; the others,
// yesterday and today and any day not kept yet, are worked out by report,
// or by the reporter when report is nil.
func (r *ServiceReporter) PeriodTotals(ctx context.Context, last time.Time, days int, report DayReporter) ([]DayTotals, error) {
	first := last.AddDate(0, 0, 1-days)
	stored, err := r.StoredDays(ctx, first, last)
	if err != nil {
		return nil, err
	}
	out := make([]DayTotals, days)
	var missing []time.Time
	var at []int
	for i := range out {
		day := first.AddDate(0, 0, i)
		if totals, ok := stored[day.Format(ReportDateLayout)]; ok {
			out[i] = totals
			continue
		}
		missing = append(missing, day)
		at = append(at, i)
	}
	reps, err := r.DayReports(ctx, missing, report)
	if err != nil {
		return nil, err
	}
	for j, rep := range reps {
		out[at[j]] = NewDayTotals(rep, r.settings)
	}
	return out, nil
}

// DayReports works out the service report of each of days, in their order,
// by report, or by the reporter when report is nil. Days are asked for
// ReportReadsAtOnce at a time, so a cold cache costs a few days' reads
// rather than all of them in a row, the first days are read first, and two
// requests' days take turns at the reporter's slots. The first day that
// fails, or the request ending, stops the days not started yet and gives up
// those under way, whose reads stop unless another request waits for them.
func (r *ServiceReporter) DayReports(ctx context.Context, days []time.Time, report DayReporter) ([]*ServiceReport, error) {
	report = r.reportOf(report)
	out := make([]*ServiceReport, len(days))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(ReportReadsAtOnce)
	for i, day := range days {
		g.Go(func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			rep, err := report(ctx, day)
			out[i] = rep
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}
