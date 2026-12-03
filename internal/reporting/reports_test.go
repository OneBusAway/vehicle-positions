package reporting

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// testReportSettings is the window and off-route distance the package's tests
// judge by: the server's defaults, as its own tests use.
var testReportSettings = ReportSettings{
	OnTimeEarly:      DefaultReportOnTimeEarly,
	OnTimeLate:       DefaultReportOnTimeLate,
	MaxShapeDistance: rider.DefaultThresholds().MaxShapeDistance,
}

func TestScheduledRuns(t *testing.T) {
	dayStart := reportingtest.ReportDayStart
	at := func(d time.Duration) time.Time { return dayStart.Add(d) }
	tests := []struct {
		name string
		rows []rider.Frequency
		want []time.Time
	}{
		{"a run every headway, the end left out",
			[]rider.Frequency{{StartTime: reportingtest.HMS(6, 0, 0), EndTime: reportingtest.HMS(6, 30, 0), Headway: 10 * time.Minute}},
			[]time.Time{at(reportingtest.HMS(6, 0, 0)), at(reportingtest.HMS(6, 10, 0)), at(reportingtest.HMS(6, 20, 0))}},
		{"a window that is not a whole number of headways",
			[]rider.Frequency{{StartTime: reportingtest.HMS(6, 0, 0), EndTime: reportingtest.HMS(6, 25, 0), Headway: 10 * time.Minute}},
			[]time.Time{at(reportingtest.HMS(6, 0, 0)), at(reportingtest.HMS(6, 10, 0)), at(reportingtest.HMS(6, 20, 0))}},
		{"exact times are counted the same way",
			[]rider.Frequency{{StartTime: reportingtest.HMS(9, 0, 0), EndTime: reportingtest.HMS(10, 0, 0), Headway: 20 * time.Minute, ExactTimes: true}},
			[]time.Time{at(reportingtest.HMS(9, 0, 0)), at(reportingtest.HMS(9, 20, 0)), at(reportingtest.HMS(9, 40, 0))}},
		{"two windows, in time order",
			[]rider.Frequency{
				{StartTime: reportingtest.HMS(23, 30, 0), EndTime: reportingtest.HMS(24, 30, 0), Headway: 30 * time.Minute},
				{StartTime: reportingtest.HMS(6, 0, 0), EndTime: reportingtest.HMS(6, 20, 0), Headway: 15 * time.Minute},
			},
			[]time.Time{at(reportingtest.HMS(6, 0, 0)), at(reportingtest.HMS(6, 15, 0)), at(reportingtest.HMS(23, 30, 0)), at(reportingtest.HMS(24, 0, 0))}},
		{"no headway is one run at the start",
			[]rider.Frequency{{StartTime: reportingtest.HMS(6, 0, 0), EndTime: reportingtest.HMS(7, 0, 0)}},
			[]time.Time{at(reportingtest.HMS(6, 0, 0))}},
		{"a window that ends where it starts has none",
			[]rider.Frequency{{StartTime: reportingtest.HMS(6, 0, 0), EndTime: reportingtest.HMS(6, 0, 0), Headway: 10 * time.Minute}},
			[]time.Time{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, scheduledRuns(tc.rows, dayStart))
		})
	}
}

func TestFillRuns(t *testing.T) {
	at := func(h, m int) time.Time { return reportingtest.ReportDayStart.Add(reportingtest.HMS(h, m, 0)) }
	slots := []time.Time{at(6, 0), at(6, 10), at(6, 20), at(6, 30)}
	tests := []struct {
		name   string
		starts []time.Time
		want   []bool
	}{
		{"none ran", nil, []bool{false, false, false, false}},
		{"each run fills the run nearest it", []time.Time{at(6, 1), at(6, 29)}, []bool{true, false, false, true}},
		{"a run whose nearest is taken fills the next nearest", []time.Time{at(6, 12), at(6, 9)}, []bool{false, true, true, false}},
		{"half way between two, the earlier", []time.Time{at(6, 5)}, []bool{true, false, false, false}},
		{"before the first and after the last", []time.Time{at(5, 40), at(7, 30)}, []bool{true, false, false, true}},
		{"more runs than the windows schedule fill them all once", []time.Time{at(6, 0), at(6, 1), at(6, 2), at(6, 3), at(6, 4)}, []bool{true, true, true, true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, fillRuns(slots, tc.starts))
		})
	}
}
