package alerting_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// TestAlerts_NotMovingCountsOnlyReportedTime: not_moving is for a vehicle that
// is still reporting and has stayed within 50 m for ALERT_STOPPED_AFTER. The
// silence after its latest report, short of ALERT_QUIET_AFTER, is not time
// it was seen standing still.
func TestAlerts_NotMovingCountsOnlyReportedTime(t *testing.T) {
	firstReport := alertingtest.AlertT0.Add(10 * time.Second)

	t.Run("reports stop short of the setting", func(t *testing.T) {
		w := newTestWatcher()
		lastReport := firstReport.Add(8 * time.Minute)
		alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, firstReport, lastReport, 5*time.Second)

		// Ten minutes after the first report and two after the last: under
		// ALERT_QUIET_AFTER, so not quiet either.
		got := w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, firstReport.Add(alertingtest.Settings.StoppedAfter))

		assert.Empty(t, got, "eight minutes of reports from one place are not ten")
	})

	t.Run("one report with a setting under the quiet one", func(t *testing.T) {
		w := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alerting.AlertSettings{QuietAfter: 3 * time.Minute, StoppedAfter: time.Minute})
		w.SetWatchingSince(alertingtest.AlertT0.Add(-time.Hour))
		alertingtest.ReportAt(w, "bus-7", alertingtest.AlertStop, firstReport)

		got := w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, firstReport.Add(2*time.Minute))

		assert.Empty(t, got, "a single report says nothing about how long the vehicle stood there")
	})

	t.Run("the reports reach the setting", func(t *testing.T) {
		w := newTestWatcher()
		lastReport := firstReport.Add(alertingtest.Settings.StoppedAfter)
		alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, firstReport, lastReport, 5*time.Second)
		now := lastReport.Add(2 * time.Minute)

		got := w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, now)

		require.Len(t, got, 1)
		assert.Equal(t, alerting.AlertNotMoving, got[0].Kind)
		assert.Equal(t, firstReport, got[0].Since)
		assert.Equal(t, int64(now.Sub(firstReport)/time.Second), got[0].DurationSeconds)
	})
}
