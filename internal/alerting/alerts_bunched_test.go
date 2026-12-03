package alerting_test

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

func TestAlerts_BunchedAfter(t *testing.T) {
	after := alertingtest.BunchedSettings.BunchedAfter
	tests := []struct {
		name string
		held time.Duration
		want bool
	}{
		{"just under", after - time.Second, false},
		{"exactly at", after, true},
		{"just over", after + time.Second, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := alertingtest.NewBunchTest(t, reportingtest.BunchClock)
			trips := b.Report(0, alertingtest.BunchedPair()...)
			require.Empty(t, b.Look(trips, 0), "the first look only starts the spell")

			trips = b.Report(tc.held, alertingtest.BunchedPair()...)
			got := b.Look(trips, tc.held)

			if !tc.want {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, alerting.AlertBunched, got[0].Kind)
			assert.Equal(t, reportingtest.BunchClock, got[0].Since)
			assert.Equal(t, int64(tc.held/time.Second), got[0].DurationSeconds)
			assert.Equal(t, trips[0], got[0].Trip, "raised on the vehicle behind")
			assert.Equal(t, &alerting.AlertAhead{VehicleID: "bus-L", VehicleLabel: "Bus L", SpacingS: 75, ScheduledGapS: 600}, got[0].Ahead)
			assert.Nil(t, got[0].NextTrip)
		})
	}
}

// TestAlerts_BunchedLevel: a vehicle whose report puts it level with the one
// ahead, or past it, is 0 s behind it, not less.
func TestAlerts_BunchedLevel(t *testing.T) {
	b := alertingtest.NewBunchTest(t, reportingtest.BunchClock)
	level := []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 250, Fix: 90 * time.Second}}
	b.Look(b.Report(0, level...), 0)

	got := b.Look(b.Report(3*time.Minute, level...), 3*time.Minute)

	require.Len(t, got, 1)
	assert.Equal(t, &alerting.AlertAhead{VehicleID: "bus-L", VehicleLabel: "Bus L", SpacingS: 0, ScheduledGapS: 600}, got[0].Ahead)
}

// TestAlerts_BunchedCountsOnlyReportedTime: the vehicles may have spread out
// in the silence after their latest reports, so a spell lasts to the reports
// it was found from and not to now.
func TestAlerts_BunchedCountsOnlyReportedTime(t *testing.T) {
	b := alertingtest.NewBunchTest(t, reportingtest.BunchClock)
	b.Look(b.Report(0, alertingtest.BunchedPair()...), 0)
	trips := b.Report(2*time.Minute, alertingtest.BunchedPair()...)
	b.Look(trips, 2*time.Minute)

	silentUntil := 2*time.Minute + alertingtest.BunchedSettings.QuietAfter
	assert.Empty(t, b.Look(trips, silentUntil), "five minutes on, but two of them reported")

	trips = b.Report(3*time.Minute, alertingtest.BunchedPair()...)
	got := b.Look(trips, silentUntil)
	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertBunched, got[0].Kind)
	assert.Equal(t, int64(silentUntil/time.Second), got[0].DurationSeconds)
}

// TestAlerts_BunchedStartsAgain: a look that does not find the vehicle
// bunched ends its spell, and the next one found starts a new one.
func TestAlerts_BunchedStartsAgain(t *testing.T) {
	b := alertingtest.NewBunchTest(t, reportingtest.BunchClock)
	b.Look(b.Report(0, alertingtest.BunchedPair()...), 0)
	spreadOut := []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "L", Trip: "GN", Along: 900}}
	b.Look(b.Report(time.Minute, spreadOut...), time.Minute)
	assert.Empty(t, b.W.BunchedSpells(), "the spell ends")

	b.Look(b.Report(2*time.Minute, alertingtest.BunchedPair()...), 2*time.Minute)
	assert.Empty(t, b.Look(b.Report(4*time.Minute, alertingtest.BunchedPair()...), 4*time.Minute), "two minutes into the new spell")

	got := b.Look(b.Report(5*time.Minute, alertingtest.BunchedPair()...), 5*time.Minute)
	require.Len(t, got, 1)
	assert.Equal(t, reportingtest.BunchClock.Add(2*time.Minute), got[0].Since)
}

// TestAlerts_BunchedBehindAnotherVehicleKeepsItsSpell: the vehicle ahead can
// change, when it ends its trip or another overtakes, and the vehicle is
// still bunched: one alert, naming the vehicle ahead now.
func TestAlerts_BunchedBehindAnotherVehicleKeepsItsSpell(t *testing.T) {
	b := alertingtest.NewBunchTest(t, reportingtest.BunchClock)
	b.Look(b.Report(0, alertingtest.BunchedPair()...), 0)
	behindM := []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "M", Trip: "GN", Along: 225}}
	b.Look(b.Report(time.Minute, behindM...), time.Minute)

	got := b.Look(b.Report(3*time.Minute, behindM...), 3*time.Minute)
	require.Len(t, got, 1)
	assert.Equal(t, reportingtest.BunchClock, got[0].Since)
	assert.Equal(t, &alerting.AlertAhead{VehicleID: "bus-M", VehicleLabel: "Bus M", SpacingS: 60, ScheduledGapS: 600}, got[0].Ahead)
}

// TestAlerts_BunchedOnANewTripStartsAgain: a spell belongs to the trip it was
// found on.
func TestAlerts_BunchedOnANewTripStartsAgain(t *testing.T) {
	b := alertingtest.NewBunchTest(t, reportingtest.BunchClock)
	b.Look(b.Report(0, alertingtest.BunchedPair()...), 0)
	trips := b.Report(2*time.Minute, alertingtest.BunchedPair()...)
	trips[0].ID = 9
	b.Look(trips, 2*time.Minute)

	trips = b.Report(4*time.Minute, alertingtest.BunchedPair()...)
	trips[0].ID = 9
	assert.Empty(t, b.Look(trips, 4*time.Minute))

	trips = b.Report(5*time.Minute, alertingtest.BunchedPair()...)
	trips[0].ID = 9
	got := b.Look(trips, 5*time.Minute)
	require.Len(t, got, 1)
	assert.Equal(t, reportingtest.BunchClock.Add(2*time.Minute), got[0].Since)
}

// TestAlerts_BunchedClearsWhenTheTripEnds: a vehicle with no active trip has
// no alert, and nothing kept for it.
func TestAlerts_BunchedClearsWhenTheTripEnds(t *testing.T) {
	b := alertingtest.NewBunchTest(t, reportingtest.BunchClock)
	b.Look(b.Report(0, alertingtest.BunchedPair()...), 0)
	trips := b.Report(3*time.Minute, alertingtest.BunchedPair()...)
	require.Len(t, b.Look(trips, 3*time.Minute), 1)

	assert.Empty(t, b.Look(trips[1:], 3*time.Minute))
	assert.Empty(t, b.W.BunchedSpells())
}

// TestAlerts_NotMovingComesBeforeBunched: two vehicles stuck together in
// traffic are not moving, which is the one to see to first.
func TestAlerts_NotMovingComesBeforeBunched(t *testing.T) {
	b := alertingtest.NewBunchTest(t, reportingtest.BunchClock)
	for after := time.Duration(0); after <= alertingtest.BunchedSettings.StoppedAfter; after += 30 * time.Second {
		b.Look(b.Report(after, alertingtest.BunchedPair()...), after)
	}
	got := b.Look(b.Report(alertingtest.BunchedSettings.StoppedAfter, alertingtest.BunchedPair()...), alertingtest.BunchedSettings.StoppedAfter)

	require.Len(t, got, 2)
	for _, a := range got {
		assert.Equal(t, alerting.AlertNotMoving, a.Kind, a.Trip.VehicleID)
		assert.Nil(t, a.Ahead)
	}
}

// TestAlerts_OffRouteComesBeforeBunched: a vehicle off its route keeps its
// place from before it left the route, and is bunched behind no one.
func TestAlerts_OffRouteComesBeforeBunched(t *testing.T) {
	b := alertingtest.NewBunchTest(t, reportingtest.BunchClock)
	b.Look(b.Report(0, alertingtest.BunchedPair()...), 0)
	trips := b.Report(3*time.Minute, alertingtest.BunchedPair()...)
	b.W.SetRouteState("bus-F", trips[0].StartTime, b.Heard, b.Heard.Add(3*time.Minute))
	settings := b.W.Settings()
	settings.OffRouteAfter = time.Minute
	b.W.SetSettings(settings)

	got := b.Look(trips, 3*time.Minute)
	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
}

// TestAlerts_BunchedNeedsTheTrackerAndTheSchedule: until main wires both in,
// no vehicle is bunched.
func TestAlerts_BunchedNeedsTheTrackerAndTheSchedule(t *testing.T) {
	for _, tc := range []struct {
		name               string
		vehicles, schedule bool
	}{
		{"neither", false, false},
		{"no tracker", false, true},
		{"no schedule", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := alertingtest.NewBunchTest(t, reportingtest.BunchClock)
			if !tc.vehicles {
				b.W.WatchBunching(nil)
			}
			if !tc.schedule {
				b.W.WatchRoutes(nil)
			}
			b.Look(b.Report(0, alertingtest.BunchedPair()...), 0)
			assert.Empty(t, b.Look(b.Report(5*time.Minute, alertingtest.BunchedPair()...), 5*time.Minute))
		})
	}
}

// trackerBunchTest is the gap fixture's route 5 run through a real tracker
// and its trip locator, as main wires them: bus-F and bus-L report on GN,
// placed from their positions.
type trackerBunchTest struct {
	tracker *tracking.Tracker
	ix      *rider.Index
	w       *alerting.AlertWatcher
	trips   []model.TripSummary
}

func newTrackerBunchTest(t *testing.T, settings alerting.AlertSettings) *trackerBunchTest {
	ix := reportingtest.GapFixtureIndex(t)
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.SetTripLocator(tracking.NewTripLocator(func() *rider.Index { return ix }, rider.DefaultThresholds().MaxShapeDistance))
	w := alerting.NewAlertWatcher(&alertingtest.TripLister{}, settings)
	w.SetWatchingSince(time.Now().Add(-time.Hour))
	w.WatchRoutes(func() *rider.Index { return ix })
	w.WatchBunching(tracker.ActiveVehicles)
	start := time.Now().Add(-10 * time.Minute)
	return &trackerBunchTest{tracker: tracker, ix: ix, w: w, trips: []model.TripSummary{
		{ID: 1, VehicleID: "bus-F", VehicleLabel: "Bus F", RouteID: "R5", GtfsTripID: "GN", StartTime: start, Status: "active"},
		{ID: 2, VehicleID: "bus-L", VehicleLabel: "Bus L", RouteID: "R5", GtfsTripID: "GN", StartTime: start, Status: "active"},
	}}
}

// report has bus-F report from 120 m up S1 and bus-L from 250 m, both fixed
// at reportingtest.BunchClock, through the tracker and the watcher.
func (b *trackerBunchTest) report() {
	gn, _ := b.ix.Trip("GN")
	for _, fix := range []struct {
		vehicle string
		along   float64
	}{{"bus-F", 120}, {"bus-L", 250}} {
		pos := gn.Shape.PointAt(fix.along)
		loc := &model.LocationReport{VehicleID: fix.vehicle, TripID: "GN", RouteID: "R5", StartDate: "20260902",
			Latitude: pos.Lat, Longitude: pos.Lon, Timestamp: reportingtest.BunchClock.Unix(), TripStartedAt: b.trips[0].StartTime}
		b.tracker.UpdateAuthorized(loc, time.Time{})
		b.w.Report(loc, time.Now())
	}
}

// TestAlerts_BunchedFromTheTracker runs the alert over the tracker's own
// places: what tracking.TripLocator names and ActiveVehicles copies is what the check
// reads.
func TestAlerts_BunchedFromTheTracker(t *testing.T) {
	settings := alertingtest.BunchedSettings
	settings.BunchedAfter = time.Nanosecond
	b := newTrackerBunchTest(t, settings)

	assert.Eventually(t, func() bool {
		b.report()
		got := b.w.Alerts(b.trips, time.Now())
		return len(got) == 1 && got[0].Kind == alerting.AlertBunched
	}, 5*time.Second, time.Millisecond)

	b.report()
	got := b.w.Alerts(b.trips, time.Now())
	require.Len(t, got, 1)
	assert.Equal(t, "bus-F", got[0].Trip.VehicleID)
	require.NotNil(t, got[0].Ahead)
	assert.Equal(t, "bus-L", got[0].Ahead.VehicleID)
	assert.InDelta(t, 78, got[0].Ahead.SpacingS, 1, "130 m at 0.6 s a metre")
	assert.Equal(t, 600, got[0].Ahead.ScheduledGapS)
}

// TestAlerts_BunchedWhileReportsArrive works the alerts out while reports
// move the tracker's vehicles and reach the watcher, for go test -race: each
// look reads the tracker's copies under the watcher's lock.
func TestAlerts_BunchedWhileReportsArrive(t *testing.T) {
	b := newTrackerBunchTest(t, alertingtest.BunchedSettings)
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 200 {
			b.report()
		}
	})
	wg.Go(func() {
		for range 200 {
			b.w.Alerts(b.trips, time.Now())
		}
	})
	wg.Wait()
	b.report()
	assert.Empty(t, b.w.Alerts(b.trips, time.Now()), "found bunched, not yet for three minutes")
	assert.Contains(t, b.w.BunchedSpells(), "bus-F")
}

// TestHandleListAlerts_OthersNameNoVehicleAhead: only a bunched alert has
// "ahead".
func TestHandleListAlerts_OthersNameNoVehicleAhead(t *testing.T) {
	body, err := json.Marshal(alertingtest.WebhookAlert(alerting.AlertQuiet))
	require.NoError(t, err)
	assert.NotContains(t, string(body), `"ahead"`)
}

// TestAlertRecorder_Bunched records the watcher's own bunched alert: one row
// on the vehicle behind's trip, raised at the start of its spell, which a
// change of the vehicle ahead keeps and spreading out clears.
func TestAlertRecorder_Bunched(t *testing.T) {
	b := alertingtest.ListedBunch(t, reportingtest.BunchClock)
	store := &fakeAlertHistory{}
	r := alerting.NewAlertRecorder(store, b.W, reportingtest.BunchClock, time.Hour, time.Hour)
	t.Cleanup(r.Stop)

	b.List(b.Report(3*time.Minute, alertingtest.BunchedPair()...))
	r.Check(reportingtest.BunchClock.Add(3 * time.Minute))
	behindM := []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "M", Trip: "GN", Along: 225}}
	b.List(b.Report(4*time.Minute, behindM...))
	r.Check(reportingtest.BunchClock.Add(4 * time.Minute))

	require.Len(t, store.raised, 1, "one alert while the vehicle ahead changes")
	assert.Empty(t, store.cleared)
	raised := store.raised[0]
	assert.Equal(t, alerting.AlertBunched, raised.Kind)
	assert.Equal(t, reportingtest.BunchClock, raised.Since)
	assert.Equal(t, int64(1), raised.Trip.ID)
	assert.Equal(t, "bus-F", raised.Trip.VehicleID)

	spreadOut := []reportingtest.LiveCar{{Name: "F", Trip: "GN", Along: 125}, {Name: "M", Trip: "GN", Along: 900}}
	b.List(b.Report(5*time.Minute, spreadOut...))
	r.Check(reportingtest.BunchClock.Add(5 * time.Minute))
	assert.Equal(t, []historyClear{{1, reportingtest.BunchClock.Add(5 * time.Minute)}}, store.cleared)
}

// TestAlertWebhook_Bunched posts the watcher's own bunched alert, naming the
// vehicle ahead, and its clear.
func TestAlertWebhook_Bunched(t *testing.T) {
	b := alertingtest.ListedBunch(t, reportingtest.BunchClock)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), b.W, b.Ix, idleWebhookTiming())

	b.List(b.Report(3*time.Minute, alertingtest.BunchedPair()...))
	h.Check(reportingtest.BunchClock.Add(3 * time.Minute))
	b.List(b.Report(4*time.Minute, alertingtest.BunchedPair()[:1]...))
	h.Check(reportingtest.BunchClock.Add(4 * time.Minute))
	receiver.WaitFor(t, 2)

	posts := receiver.Payloads(t)
	assert.Equal(t, alerting.AlertRaised, posts[0]["event"])
	assert.Equal(t, alerting.AlertBunched, posts[0]["kind"])
	assert.Equal(t, "bus-F", posts[0]["vehicle_id"])
	assert.Equal(t, "Bus F on route 5 is bunched: 1 min 15 s behind Bus L, every 10 min, since 07:20.", posts[0]["text"])
	assert.Equal(t, alerting.AlertCleared, posts[1]["event"])
	assert.Equal(t, "Cleared: Bus F on route 5, bunched since 07:20.", posts[1]["text"])
}
