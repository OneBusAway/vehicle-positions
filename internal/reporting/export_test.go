package reporting

import (
	"context"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// The reporter's own tests are in package reporting_test, so they can use
// reportertest, which imports this package. These are the parts of the
// reporter they read that nothing else does.

// ReportCacheSize is how many reports the reporter keeps in memory.
const ReportCacheSize = reportCacheSize

// DayTotalsVersion is the shape of the totals NewDayTotals adds up.
const DayTotalsVersion = dayTotalsVersion

// DayRead is one day's report being worked out.
type DayRead = dayRead

// Saved is closed once the day's totals are kept, or the day is not one to
// keep.
func (d *dayRead) Saved() <-chan struct{} { return d.saved }

// SaveErr is why keeping the day's totals failed, read once Saved is closed.
func (d *dayRead) SaveErr() error { return d.saveErr }

// SetIndex makes the reporter read its schedule from index, as a reload of
// the schedule does.
func (r *ServiceReporter) SetIndex(index func() *rider.Index) { r.index = index }

// Cache is the reports kept in memory, by service date.
func (r *ServiceReporter) Cache() map[string]*ServiceReport { return r.cache }

// Order is the service dates of the reports kept in memory, oldest first.
func (r *ServiceReporter) Order() []string { return r.order }

// Schedule is the load of the schedule the kept reports were worked out
// against.
func (r *ServiceReporter) Schedule() ScheduleLoad { return r.schedule }

// Settled is settled.
func (r *ServiceReporter) Settled(ix *rider.Index, date string, rep *ServiceReport) bool {
	return r.settled(ix, date, rep)
}

// Warm is warm, one pass of the warmer.
func (r *ServiceReporter) Warm(ctx context.Context) error { return r.warm(ctx) }

// ReportRead is reportRead: Report, and the read that worked the report out.
func (r *ServiceReporter) ReportRead(ctx context.Context, date string) (*ServiceReport, *DayRead, error) {
	return r.reportRead(ctx, date)
}

// ServiceEnds is the day's last scheduled arrival.
func (r *ServiceReport) ServiceEnds() time.Time { return r.serviceEnds }

// ReportEndingAt is the report of a day whose last scheduled arrival is ends.
func ReportEndingAt(ends time.Time) *ServiceReport { return &ServiceReport{serviceEnds: ends} }
