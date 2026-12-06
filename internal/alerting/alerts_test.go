package alerting_test

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// newTestWatcher is a watcher that started an hour before alertingtest.AlertT0, so that
// only the tests about a restart see its start.
func newTestWatcher() *alerting.AlertWatcher {
	w := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.Settings)
	w.SetWatchingSince(alertingtest.AlertT0.Add(-time.Hour))
	return w
}

// metresNorth is a point the given distance north of alertingtest.AlertStop. OffsetMetres
// and rider.Distance use different Earth models, so a distance used at a
// threshold must stay a metre or so clear of it.
func metresNorth(metres float64) rider.LatLon {
	return rider.OffsetMetres(alertingtest.AlertStop, metres, 0)
}

func TestAlerts_GoneQuiet(t *testing.T) {
	quietAfter := alertingtest.Settings.QuietAfter
	lastReport := alertingtest.AlertT0.Add(time.Minute)

	tests := []struct {
		name  string
		after time.Duration
		want  bool
	}{
		{"just under", quietAfter - time.Second, false},
		{"exactly at", quietAfter, false},
		{"just over", quietAfter + time.Second, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTestWatcher()
			trip := alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)
			alertingtest.ReportAt(w, "bus-7", alertingtest.AlertStop, lastReport)

			got := w.Alerts([]model.TripSummary{trip}, lastReport.Add(tc.after))

			if !tc.want {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, alerting.AlertQuiet, got[0].Kind)
			assert.Equal(t, lastReport, got[0].Since)
			assert.Equal(t, int64(tc.after/time.Second), got[0].DurationSeconds)
			assert.Equal(t, trip, got[0].Trip)
		})
	}
}

// TestAlerts_GoneQuietWithNoReportOnTheTrip pins where a vehicle that has not
// reported on its trip is counted from: the trip's start, and not a report
// from its last trip, or the watcher's start when the server restarted
// mid-trip.
func TestAlerts_GoneQuietWithNoReportOnTheTrip(t *testing.T) {
	quietAfter := alertingtest.Settings.QuietAfter
	restart := alertingtest.AlertT0.Add(20 * time.Minute)

	tests := []struct {
		name          string
		watchingSince time.Time
		lastTrip      bool
		wantSince     time.Time
	}{
		{"no report at all", alertingtest.AlertT0.Add(-time.Hour), false, alertingtest.AlertT0},
		{"only a report from the last trip", alertingtest.AlertT0.Add(-time.Hour), true, alertingtest.AlertT0},
		{"server restarted mid-trip", restart, false, restart},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTestWatcher()
			w.SetWatchingSince(tc.watchingSince)
			if tc.lastTrip {
				alertingtest.ReportAt(w, "bus-7", alertingtest.AlertStop, alertingtest.AlertT0.Add(-time.Minute))
			}
			trips := []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}

			assert.Empty(t, w.Alerts(trips, tc.wantSince.Add(quietAfter-time.Second)))

			got := w.Alerts(trips, tc.wantSince.Add(quietAfter+time.Second))
			require.Len(t, got, 1)
			assert.Equal(t, alerting.AlertQuiet, got[0].Kind)
			assert.Equal(t, tc.wantSince, got[0].Since)
		})
	}
}

func TestAlerts_NotMoving(t *testing.T) {
	stoppedAfter := alertingtest.Settings.StoppedAfter
	firstReport := alertingtest.AlertT0.Add(10 * time.Second)

	tests := []struct {
		name  string
		after time.Duration
		want  bool
	}{
		{"just under", stoppedAfter - time.Second, false},
		{"exactly at", stoppedAfter, true},
		{"just over", stoppedAfter + time.Second, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTestWatcher()
			trip := alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)
			now := firstReport.Add(tc.after)
			alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, firstReport, now, 5*time.Second)

			got := w.Alerts([]model.TripSummary{trip}, now)

			if !tc.want {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, alerting.AlertNotMoving, got[0].Kind)
			assert.Equal(t, firstReport, got[0].Since)
			assert.Equal(t, int64(tc.after/time.Second), got[0].DurationSeconds)
			assert.Equal(t, trip, got[0].Trip)
		})
	}
}

// TestAlerts_NotMovingRadius moves the vehicle partway through its stop: a
// move short of alerting.StoppedRadius is still the same stop, and one past it starts a
// new one, which has not lasted long enough yet. The short StoppedAfter keeps
// the whole stop in the history, so only the radius decides where it began.
func TestAlerts_NotMovingRadius(t *testing.T) {
	stoppedAfter := 3 * time.Minute
	moveAt := alertingtest.AlertT0.Add(4 * time.Minute)
	now := moveAt.Add(time.Minute)

	tests := []struct {
		name   string
		metres float64
		want   bool
	}{
		{"moved just under the radius", alerting.StoppedRadius - 1, true},
		{"moved just over the radius", alerting.StoppedRadius + 1, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTestWatcher()
			settings := w.Settings()
			settings.StoppedAfter = stoppedAfter
			w.SetSettings(settings)
			alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, alertingtest.AlertT0, moveAt.Add(-5*time.Second), 5*time.Second)
			alertingtest.ReportEvery(w, "bus-7", metresNorth(tc.metres), moveAt, now, 5*time.Second)

			got := w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, now)

			if !tc.want {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, alerting.AlertNotMoving, got[0].Kind)
			assert.Equal(t, alertingtest.AlertT0, got[0].Since)
		})
	}
}

// TestAlerts_QuietIsNotAlsoNotMoving: a vehicle that stood still and then went
// quiet has one alert, the quiet one. Its last position says nothing about
// where it is now.
func TestAlerts_QuietIsNotAlsoNotMoving(t *testing.T) {
	w := newTestWatcher()
	lastReport := alertingtest.AlertT0.Add(20 * time.Minute)
	alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, alertingtest.AlertT0, lastReport, 5*time.Second)

	got := w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, lastReport.Add(alertingtest.Settings.QuietAfter+time.Second))

	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertQuiet, got[0].Kind)
}

func TestAlerts_TripEndClearsAlerts(t *testing.T) {
	w := newTestWatcher()
	now := alertingtest.AlertT0.Add(time.Hour)
	alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, alertingtest.AlertT0, now, 5*time.Second)
	require.Len(t, w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, now), 1, "the vehicle has been standing still for an hour")

	assert.Empty(t, w.Alerts(nil, now), "the trip has ended")
	assert.NotContains(t, w.History(), "bus-7", "an ended trip's reports must go with it")
}

// TestAlerts_NewTripIgnoresTheLastTripsReports covers a vehicle that ends one
// trip and starts the next where it stands, before alerts were worked out in
// between to clear its history: the wait before the new trip is not part of
// it.
func TestAlerts_NewTripIgnoresTheLastTripsReports(t *testing.T) {
	w := newTestWatcher()
	secondTrip := alertingtest.AlertT0.Add(time.Hour)
	alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, alertingtest.AlertT0, secondTrip.Add(-time.Second), 5*time.Second)
	now := secondTrip.Add(2 * time.Minute)
	alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, secondTrip, now, 5*time.Second)

	assert.Empty(t, w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", secondTrip)}, now))
}

// TestAlerts_StopCarriesIntoTheNextTrip covers a vehicle that stays at the
// terminal from the end of one trip into the next, with no alerts worked out
// in between to clear its history. The full history pins a sample from the
// first trip, which the second trip cannot use, and the second trip's own
// oldest samples are the ones that make way: the stop has to count from the
// second trip's start all the same.
func TestAlerts_StopCarriesIntoTheNextTrip(t *testing.T) {
	stoppedAfter := alertingtest.Settings.StoppedAfter
	secondTrip := alertingtest.AlertT0.Add(30 * time.Minute)

	tests := []struct {
		name  string
		after time.Duration
		want  bool
	}{
		{"just under", stoppedAfter - time.Second, false},
		{"exactly at", stoppedAfter, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newTestWatcher()
			alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, alertingtest.AlertT0, secondTrip.Add(-5*time.Second), 5*time.Second)
			now := secondTrip.Add(tc.after)
			alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, secondTrip, now, 5*time.Second)

			got := w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", secondTrip)}, now)

			if !tc.want {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, alerting.AlertNotMoving, got[0].Kind)
			assert.Equal(t, secondTrip, got[0].Since)
		})
	}
}

func TestAlerts_HistoryStaysBounded(t *testing.T) {
	t.Run("a moving vehicle", func(t *testing.T) {
		w := newTestWatcher()
		for i := range 2000 {
			alertingtest.ReportAt(w, "bus-7", metresNorth(float64(i)*100), alertingtest.AlertT0.Add(time.Duration(i)*5*time.Second))
		}
		samples := w.History()["bus-7"]
		assert.Len(t, samples, alerting.PositionHistorySize)
		assert.Equal(t, alertingtest.AlertT0.Add(1999*5*time.Second), samples[len(samples)-1].At(), "the newest sample is the latest report")
	})

	// The history holds about eight minutes, and the stop has lasted two hours:
	// its start must still be in there for the alert to say so.
	t.Run("a vehicle standing still keeps the start of its stop", func(t *testing.T) {
		w := newTestWatcher()
		now := alertingtest.AlertT0.Add(2 * time.Hour)
		alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, alertingtest.AlertT0, now, 5*time.Second)

		assert.Len(t, w.History()["bus-7"], alerting.PositionHistorySize)
		got := w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, now)
		require.Len(t, got, 1)
		assert.Equal(t, alerting.AlertNotMoving, got[0].Kind)
		assert.Equal(t, alertingtest.AlertT0, got[0].Since)
	})
}

// TestAlerts_StopOutlastsDrift creeps a stopped vehicle 30 m, and 30 m again,
// so the start of its stop ends up out of range. The stop is then counted from
// the oldest sample still in range, which a history spanning minutes rather
// than the last sixteen reports still holds.
func TestAlerts_StopOutlastsDrift(t *testing.T) {
	w := newTestWatcher()
	every := 5 * time.Second
	alertingtest.ReportEvery(w, "bus-7", alertingtest.AlertStop, alertingtest.AlertT0, alertingtest.AlertT0.Add(5*time.Minute-every), every)
	alertingtest.ReportEvery(w, "bus-7", metresNorth(30), alertingtest.AlertT0.Add(5*time.Minute), alertingtest.AlertT0.Add(13*time.Minute-every), every)
	now := alertingtest.AlertT0.Add(19 * time.Minute)
	alertingtest.ReportEvery(w, "bus-7", metresNorth(60), alertingtest.AlertT0.Add(13*time.Minute), now, every)

	got := w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, now)

	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertNotMoving, got[0].Kind)
	assert.False(t, got[0].Since.Before(alertingtest.AlertT0.Add(5*time.Minute)), "the stop no longer reaches back to where it started")
}

// TestAlerts_LateReportIsDropped covers two reports from one vehicle racing:
// the one accepted second but taken first must not become its latest.
func TestAlerts_LateReportIsDropped(t *testing.T) {
	w := newTestWatcher()
	latest := alertingtest.AlertT0.Add(20 * time.Second)
	alertingtest.ReportAt(w, "bus-7", alertingtest.AlertStop, latest)
	alertingtest.ReportAt(w, "bus-7", alertingtest.AlertStop, alertingtest.AlertT0.Add(10*time.Second))

	got := w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, latest.Add(alertingtest.Settings.QuietAfter+time.Second))

	require.Len(t, got, 1)
	assert.Equal(t, latest, got[0].Since)
}

func TestAlerts_LongestRunningFirst(t *testing.T) {
	w := newTestWatcher()
	now := alertingtest.AlertT0.Add(time.Hour)
	alertingtest.ReportAt(w, "bus-c", alertingtest.AlertStop, now.Add(-10*time.Minute))
	alertingtest.ReportAt(w, "bus-b", alertingtest.AlertStop, now.Add(-20*time.Minute))
	alertingtest.ReportAt(w, "bus-a", alertingtest.AlertStop, now.Add(-10*time.Minute))
	trips := []model.TripSummary{alertingtest.AlertTrip("bus-c", alertingtest.AlertT0), alertingtest.AlertTrip("bus-b", alertingtest.AlertT0), alertingtest.AlertTrip("bus-a", alertingtest.AlertT0)}

	got := w.Alerts(trips, now)

	require.Len(t, got, 3)
	assert.Equal(t, "bus-b", got[0].Trip.VehicleID, "the longest-running alert comes first")
	assert.Equal(t, "bus-a", got[1].Trip.VehicleID, "a tie goes by vehicle id")
	assert.Equal(t, "bus-c", got[2].Trip.VehicleID)
}

// TestAlerts_ListReadsEveryActiveTrip pins the read: active trips only, and
// all of them, since a page of them would leave the rest unchecked.
func TestAlerts_ListReadsEveryActiveTrip(t *testing.T) {
	trips := &alertingtest.TripLister{Trips: []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}}
	w := alerting.NewAlertWatcher(trips, alertingtest.Settings)
	w.SetWatchingSince(alertingtest.AlertT0)

	got, err := w.List(context.Background(), alertingtest.AlertT0.Add(time.Hour))

	require.NoError(t, err)
	assert.Len(t, got, 1)
	assert.Equal(t, model.TripFilter{Status: "active", Limit: math.MaxInt32}, trips.Captured)

	_, err = alerting.NewAlertWatcher(&alertingtest.TripLister{Err: errors.New("database down")}, alertingtest.Settings).List(context.Background(), alertingtest.AlertT0)
	assert.ErrorContains(t, err, "list active trips: database down")
}
