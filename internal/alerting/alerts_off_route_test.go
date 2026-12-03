package alerting_test

import (
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// newRouteWatcher is newTestWatcher with alertingtest.OffRouteSettings, judging reports
// against the trips in ix.
func newRouteWatcher(ix *rider.Index) *alerting.AlertWatcher {
	w := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	w.SetWatchingSince(alertingtest.AlertT0.Add(-time.Hour))
	w.WatchRoutes(func() *rider.Index { return ix })
	return w
}

// newJoinedWatcher is newRouteWatcher with bus-7 already near T1's shape, 30 s
// into a trip that started at alertingtest.AlertT0: a vehicle can only go off a route it
// has been on.
func newJoinedWatcher(ix *rider.Index) *alerting.AlertWatcher {
	w := newRouteWatcher(ix)
	w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(10, 3), nil), alertingtest.AlertT0.Add(30*time.Second))
	return w
}

// driveT1 has bus-7 report on T1 every 5 s from from to to, both included,
// east metres east of the shape. It starts north metres up the shape and goes
// 2 m further with each report, so it is never standing still, and it returns
// how far up the shape it got.
func driveT1(w *alerting.AlertWatcher, from, to time.Time, north, east float64, accuracy *float64) float64 {
	for at := from; !at.After(to); at = at.Add(5 * time.Second) {
		w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(north, east), accuracy), at)
		north += 2
	}
	return north
}

func metres(m float64) *float64 { return &m }

func TestAlerts_OffRoute(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	after := alertingtest.OffRouteSettings.OffRouteAfter
	firstOff := alertingtest.AlertT0.Add(time.Minute)

	tests := []struct {
		name string
		// lastOff is when the second report, also off route, comes after the
		// first.
		lastOff time.Duration
		want    bool
	}{
		{"just under", after - time.Second, false},
		{"exactly at", after, false},
		{"just over", after + time.Second, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newJoinedWatcher(ix)
			trip := alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)
			lastOff := firstOff.Add(tc.lastOff)
			w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(100, 200), nil), firstOff)
			w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(400, 200), nil), lastOff)

			got := w.Alerts([]model.TripSummary{trip}, lastOff)

			if !tc.want {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
			assert.Equal(t, firstOff, got[0].Since)
			assert.Equal(t, int64(tc.lastOff/time.Second), got[0].DurationSeconds)
			assert.Equal(t, trip, got[0].Trip)
		})
	}
}

// TestAlerts_OffRouteCountsOnlyReportedTime: the vehicle may have come back
// to its route in the silence after its latest report, so the time off route
// runs to that report and not to now.
func TestAlerts_OffRouteCountsOnlyReportedTime(t *testing.T) {
	w := newJoinedWatcher(ridertest.PlainFixtureIndex(t))
	trips := []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}
	firstOff := alertingtest.AlertT0.Add(time.Minute)
	lastOff := firstOff.Add(4 * time.Minute)
	w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(100, 200), nil), firstOff)
	w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(400, 200), nil), lastOff)

	silentUntil := lastOff.Add(alertingtest.OffRouteSettings.QuietAfter - time.Second)
	require.Greater(t, silentUntil.Sub(firstOff), alertingtest.OffRouteSettings.OffRouteAfter, "now is past the threshold, the reports are not")
	assert.Empty(t, w.Alerts(trips, silentUntil))
}

// TestAlerts_OffRouteStays: once raised, the alert keeps its start while the
// vehicle stays off route, through fixes that cannot tell either way.
func TestAlerts_OffRouteStays(t *testing.T) {
	w := newJoinedWatcher(ridertest.PlainFixtureIndex(t))
	trips := []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}
	firstOff := alertingtest.AlertT0.Add(time.Minute)
	raised := firstOff.Add(alertingtest.OffRouteSettings.OffRouteAfter + 5*time.Second)
	north := driveT1(w, firstOff, raised, 50, 200, nil)
	require.Len(t, w.Alerts(trips, raised), 1)

	tests := []struct {
		name     string
		east     float64
		accuracy *float64
	}{
		{"still off route", 200, nil},
		{"a poor fix on the route", 5, metres(100)},
		{"a fix just past the distance, within its accuracy", 75, metres(20)},
		{"off route again", 300, nil},
	}
	at := raised
	for _, tc := range tests {
		at = at.Add(time.Minute)
		north = driveT1(w, at.Add(-55*time.Second), at, north, tc.east, tc.accuracy)

		got := w.Alerts(trips, at)
		require.Len(t, got, 1, tc.name)
		assert.Equal(t, alerting.AlertOffRoute, got[0].Kind, tc.name)
		assert.Equal(t, firstOff, got[0].Since, tc.name)
		assert.Equal(t, int64(at.Sub(firstOff)/time.Second), got[0].DurationSeconds, tc.name)
	}
}

func TestAlerts_OffRouteClearsOnReturn(t *testing.T) {
	w := newJoinedWatcher(ridertest.PlainFixtureIndex(t))
	trips := []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}
	firstOff := alertingtest.AlertT0.Add(time.Minute)
	raised := firstOff.Add(alertingtest.OffRouteSettings.OffRouteAfter + 5*time.Second)
	north := driveT1(w, firstOff, raised, 50, 200, nil)
	require.Len(t, w.Alerts(trips, raised), 1)

	back := raised.Add(5 * time.Second)
	w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(north, 5), metres(10)), back)
	assert.Empty(t, w.Alerts(trips, back), "one good fix near the shape clears it")

	// Leaving the route again starts a new spell, from its first report.
	offAgain := back.Add(5 * time.Second)
	driveT1(w, offAgain, offAgain.Add(alertingtest.OffRouteSettings.OffRouteAfter), north+2, 200, nil)
	assert.Empty(t, w.Alerts(trips, offAgain.Add(alertingtest.OffRouteSettings.OffRouteAfter)))
	w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(north+300, 200), nil), offAgain.Add(alertingtest.OffRouteSettings.OffRouteAfter+time.Second))
	got := w.Alerts(trips, offAgain.Add(alertingtest.OffRouteSettings.OffRouteAfter+time.Second))
	require.Len(t, got, 1)
	assert.Equal(t, offAgain, got[0].Since)
}

// TestAlerts_OffRouteClearsWhenTripEnds: the alert goes with its trip, and
// the vehicle's next trip, even on the same GTFS trip, starts from nothing,
// whether or not the alerts were worked out in between to see the end.
func TestAlerts_OffRouteClearsWhenTripEnds(t *testing.T) {
	for _, seen := range []bool{true, false} {
		t.Run(fmt.Sprintf("end seen by the alerts %v", seen), func(t *testing.T) {
			w := newJoinedWatcher(ridertest.PlainFixtureIndex(t))
			firstOff := alertingtest.AlertT0.Add(time.Minute)
			raised := firstOff.Add(alertingtest.OffRouteSettings.OffRouteAfter + 5*time.Second)
			north := driveT1(w, firstOff, raised, 50, 200, nil)
			require.Len(t, w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, raised), 1)

			ended := raised.Add(5 * time.Second)
			if seen {
				assert.Empty(t, w.Alerts(nil, ended), "an ended trip has no alert")
				assert.NotContains(t, w.Routes(), "bus-7", "nor anything kept for it")
			}

			// The vehicle starts the next run of the same GTFS trip where it is,
			// off the shape, and stays off it past the threshold, counted from
			// either the trip's start or its first report.
			next := alertingtest.AlertTrip("bus-7", ended.Add(time.Minute))
			next.ID = 8
			firstReport := next.StartTime.Add(time.Minute)
			assert.Empty(t, w.Alerts([]model.TripSummary{next}, firstReport), "no report on this trip yet")
			last := firstReport.Add(alertingtest.OffRouteSettings.OffRouteAfter + time.Minute)
			for at := firstReport; !at.After(last); at, north = at.Add(5*time.Second), north+2 {
				w.Report(alertingtest.OnRun(alertingtest.RouteFix("T1", ridertest.AlongT1(north, 200), nil), next.StartTime), at)
			}
			assert.Empty(t, w.Alerts([]model.TripSummary{next}, last),
				"the last trip's time off route does not count towards this one")
		})
	}
}

// TestAlerts_OffRouteDropsAnOlderReport: a report older than the newest its
// vehicle has sent changes nothing, as in the position history. Counted, an
// off-route report of the last run that arrives after a near one of the new
// run would start a spell on the new run.
func TestAlerts_OffRouteDropsAnOlderReport(t *testing.T) {
	w := newRouteWatcher(ridertest.PlainFixtureIndex(t))
	nextRun := alertingtest.AlertT0.Add(20 * time.Minute)
	near := nextRun.Add(30 * time.Second)
	w.Report(alertingtest.OnRun(alertingtest.RouteFix("T1", ridertest.AlongT1(10, 3), nil), nextRun), near)

	// Off the shape, from the run that started at alertingtest.AlertT0, and 10 s older.
	w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(500, 200), nil), near.Add(-10*time.Second))

	state := w.Routes()["bus-7"]
	assert.True(t, state.OffSince().IsZero(), "the late report starts no time off the route")
	assert.Equal(t, nextRun, state.TripStart())
}

// TestAlerts_OffRouteOnlyAfterJoiningTheRoute: a trip can go off its route
// only once it has been on it. A driver who starts the trip at a layover spot
// or a depot away from the shape is on the way to the route, not off it, and
// one who waits there shows as not moving instead.
func TestAlerts_OffRouteOnlyAfterJoiningTheRoute(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	trips := []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}
	after := alertingtest.OffRouteSettings.OffRouteAfter

	waits := []struct {
		name    string
		layover rider.LatLon
	}{
		{"beside the first stop", ridertest.AlongT1(0, 200)},
		{"behind the first stop, past the end of the shape", ridertest.AlongT1(-150, 0)},
	}
	for _, tc := range waits {
		t.Run("waiting "+tc.name, func(t *testing.T) {
			w := newRouteWatcher(ix)
			report := func(from, to time.Time) {
				for at := from; !at.After(to); at = at.Add(5 * time.Second) {
					w.Report(alertingtest.RouteFix("T1", tc.layover, nil), at)
				}
			}
			first := alertingtest.AlertT0.Add(5 * time.Second)
			pastOffRoute := first.Add(after + time.Minute)
			report(first, pastOffRoute)
			assert.Empty(t, w.Alerts(trips, pastOffRoute))

			pastStopped := first.Add(alertingtest.OffRouteSettings.StoppedAfter + time.Minute)
			report(pastOffRoute.Add(5*time.Second), pastStopped)
			got := w.Alerts(trips, pastStopped)
			require.Len(t, got, 1)
			assert.Equal(t, alerting.AlertNotMoving, got[0].Kind)
		})
	}

	t.Run("driving from the depot", func(t *testing.T) {
		w := newRouteWatcher(ix)
		reached := alertingtest.AlertT0.Add(after + time.Minute)
		north := driveT1(w, alertingtest.AlertT0.Add(5*time.Second), reached, 0, 200, nil)
		assert.Empty(t, w.Alerts(trips, reached), "on its way to the route")

		w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(north, 5), nil), reached.Add(5*time.Second))
		firstOff := reached.Add(10 * time.Second)
		last := firstOff.Add(after + 5*time.Second)
		driveT1(w, firstOff, last, north+2, 200, nil)
		got := w.Alerts(trips, last)
		require.Len(t, got, 1, "off route once it has been on it")
		assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
		assert.Equal(t, firstOff, got[0].Since)
	})
}

// TestAlerts_OffRouteGoesQuiet: a vehicle that stops reporting while off
// route shows as quiet instead, since nothing says where it is now.
func TestAlerts_OffRouteGoesQuiet(t *testing.T) {
	w := newJoinedWatcher(ridertest.PlainFixtureIndex(t))
	trips := []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}
	firstOff := alertingtest.AlertT0.Add(time.Minute)
	raised := firstOff.Add(alertingtest.OffRouteSettings.OffRouteAfter + 5*time.Second)
	driveT1(w, firstOff, raised, 50, 200, nil)
	require.Len(t, w.Alerts(trips, raised), 1)

	got := w.Alerts(trips, raised.Add(alertingtest.OffRouteSettings.QuietAfter+time.Second))
	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertQuiet, got[0].Kind)
	assert.Equal(t, raised, got[0].Since)
}

// TestAlerts_OffRouteOutranksNotMoving: a vehicle standing still away from
// its route is shown as off route, so its alert does not change kind when it
// has stood there long enough to be not moving as well.
func TestAlerts_OffRouteOutranksNotMoving(t *testing.T) {
	w := newJoinedWatcher(ridertest.PlainFixtureIndex(t))
	trips := []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}
	firstOff := alertingtest.AlertT0.Add(time.Minute)
	parked := ridertest.AlongT1(500, 200)
	last := firstOff.Add(alertingtest.OffRouteSettings.StoppedAfter + time.Minute)
	for at := firstOff; !at.After(last); at = at.Add(5 * time.Second) {
		w.Report(alertingtest.RouteFix("T1", parked, nil), at)
	}

	got := w.Alerts(trips, last)
	require.Len(t, got, 1)
	assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
	assert.Equal(t, firstOff, got[0].Since)
}

// TestAlerts_OffRouteNeedsAShape: only a trip whose shape the schedule gives
// can be off route. Headway trips have one like any other.
func TestAlerts_OffRouteNeedsAShape(t *testing.T) {
	plain := ridertest.PlainFixtureIndex(t)
	headway := ridertest.FrequencyFixtureIndex(t)
	require.True(t, ridertest.MustTrip(t, headway, "T1").FrequencyBased)
	require.True(t, ridertest.MustTrip(t, plain, "T4").ShapeFromStops)

	tests := []struct {
		name   string
		ix     *rider.Index
		tripID string
		want   bool
	}{
		{"timetabled trip", plain, "T1", true},
		{"headway trip", headway, "T1", true},
		{"shape drawn through its stops", plain, "T4", false},
		{"route-only trip", plain, "", false},
		{"trip not in the schedule", plain, "T9", false},
		{"no schedule loaded", nil, "T1", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newRouteWatcher(tc.ix)
			trip := alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)
			trip.GtfsTripID = tc.tripID
			w.Report(alertingtest.RouteFix(tc.tripID, ridertest.AlongT1(10, 3), nil), alertingtest.AlertT0.Add(30*time.Second))
			firstOff := alertingtest.AlertT0.Add(time.Minute)
			lastOff := firstOff.Add(alertingtest.OffRouteSettings.OffRouteAfter + time.Minute)
			for at, north := firstOff, 50.0; !at.After(lastOff); at, north = at.Add(5*time.Second), north+2 {
				w.Report(alertingtest.RouteFix(tc.tripID, ridertest.AlongT1(north, 200), nil), at)
			}

			got := w.Alerts([]model.TripSummary{trip}, lastOff)

			if !tc.want {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
		})
	}

	t.Run("watcher never given a schedule", func(t *testing.T) {
		w := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
		w.SetWatchingSince(alertingtest.AlertT0.Add(-time.Hour))
		firstOff := alertingtest.AlertT0.Add(time.Minute)
		lastOff := firstOff.Add(alertingtest.OffRouteSettings.OffRouteAfter + time.Minute)
		driveT1(w, firstOff, lastOff, 50, 200, nil)
		assert.Empty(t, w.Alerts([]model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}, lastOff))
	})
}

// TestAlerts_OffRoutePoorAccuracy: a fix counts only when its accuracy circle
// lies wholly on one side of the distance, so a poor one neither raises the
// alert nor clears it.
func TestAlerts_OffRoutePoorAccuracy(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	trips := []model.TripSummary{alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)}
	firstOff := alertingtest.AlertT0.Add(time.Minute)
	lastOff := firstOff.Add(alertingtest.OffRouteSettings.OffRouteAfter + time.Minute)

	t.Run("does not raise it", func(t *testing.T) {
		w := newJoinedWatcher(ix)
		driveT1(w, firstOff, lastOff, 50, 200, metres(150))
		assert.Empty(t, w.Alerts(trips, lastOff), "200 m out, but within 60 m plus its 150 m")
	})

	t.Run("the same fixes, accurate enough, raise it", func(t *testing.T) {
		w := newJoinedWatcher(ix)
		driveT1(w, firstOff, lastOff, 50, 200, metres(130))
		got := w.Alerts(trips, lastOff)
		require.Len(t, got, 1)
		assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
	})

	t.Run("does not clear it", func(t *testing.T) {
		w := newJoinedWatcher(ix)
		north := driveT1(w, firstOff, lastOff, 50, 200, nil)
		require.Len(t, w.Alerts(trips, lastOff), 1)

		poor := lastOff.Add(5 * time.Second)
		w.Report(alertingtest.RouteFix("T1", ridertest.AlongT1(north, 5), metres(100)), poor)
		got := w.Alerts(trips, poor)
		require.Len(t, got, 1, "5 m from the shape, but 100 m either way")
		assert.Equal(t, alerting.AlertOffRoute, got[0].Kind)
		assert.Equal(t, firstOff, got[0].Since)
	})
}

// TestAlerts_OffRouteConcurrent runs reports and lists side by side, for the
// race detector.
func TestAlerts_OffRouteConcurrent(t *testing.T) {
	w := newRouteWatcher(ridertest.PlainFixtureIndex(t))
	var trips []model.TripSummary
	for i := range 4 {
		trips = append(trips, alertingtest.AlertTrip("bus-"+strconv.Itoa(i), alertingtest.AlertT0))
	}

	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range 200 {
				east := 200.0
				if n%10 == 0 {
					east = 5
				}
				// A new run of the trip every 50 reports.
				run := alertingtest.AlertT0.Add(time.Duration(n/50) * time.Hour)
				pos := ridertest.AlongT1(float64(n), east)
				w.Report(&model.LocationReport{VehicleID: "bus-" + strconv.Itoa(i), TripID: "T1", Latitude: pos.Lat, Longitude: pos.Lon, TripStartedAt: run},
					alertingtest.AlertT0.Add(time.Duration(n)*5*time.Second))
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := range 200 {
			w.Alerts(trips, alertingtest.AlertT0.Add(time.Duration(n)*5*time.Second))
		}
	}()
	wg.Wait()
}
