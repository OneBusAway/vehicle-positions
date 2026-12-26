package admin

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
)

// TestAheadWords_SaysTheGapAsTheRunRowsDo: an alert names the gap and the
// headway in the words the Analytics run row uses for the same gap, so the
// two pages never disagree about one pair of vehicles.
func TestAheadWords_SaysTheGapAsTheRunRowsDo(t *testing.T) {
	runs := map[int64]routeRun{12: {TripRun: reporting.TripRun{ID: 12, VehicleID: "bus-12", VehicleLabel: "Bus 12"}}}
	for _, spacing := range []int{0, 40, 60, 75, 110, 149} {
		row := newReportRunGap(&reporting.StopGap{Gap: time.Duration(spacing) * time.Second, Scheduled: 450 * time.Second, Ahead: 12}, runs)
		alert := alerting.AheadWords(&alerting.AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: spacing, ScheduledGapS: 450})
		assert.Equal(t, strings.Replace(row.Text, " after ", " behind ", 1)+", "+row.Every, alert, "%d s", spacing)
	}
}

// TestDefaultAlertWebhookTiming pins the timing configuration.md states, and
// keeps the check in step with the Alerts page's reload.
func TestDefaultAlertWebhookTiming(t *testing.T) {
	timing := alerting.DefaultAlertWebhookTiming()
	assert.Equal(t, 30*time.Second, timing.Interval)
	assert.Equal(t, alertsPageRefresh, strconv.Itoa(int(timing.Interval.Seconds())))
	assert.Equal(t, 5*time.Second, timing.Timeout)
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}, timing.Backoff)
	assert.Equal(t, []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}, timing.RetrySchedule)
	assert.Equal(t, 10, timing.MaxAttempts)
	assert.Equal(t, 100, timing.QueueSize)
}
