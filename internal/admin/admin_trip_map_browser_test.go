package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// growingTrail is one running trip whose reports the test adds while its
// page is open.
type growingTrail struct {
	mu                          sync.Mutex
	trip                        model.TripSummary
	points                      []model.LocationPoint
	failNextContinuationRequest bool
}

func (g *growingTrail) GetTripSummary(_ context.Context, _ int64) (*model.TripSummary, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	trip := g.trip
	return &trip, nil
}

func (g *growingTrail) ListTripLocations(_ context.Context, _ int64) ([]model.LocationPoint, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]model.LocationPoint(nil), g.eligiblePointsLocked()...), nil
}

func (g *growingTrail) eligiblePointsLocked() []model.LocationPoint {
	points := make([]model.LocationPoint, 0, len(g.points))
	for _, point := range g.points {
		if g.trip.EndTime != nil && point.Timestamp > g.trip.EndTime.Unix() {
			continue
		}
		points = append(points, point)
	}
	return points
}

func (g *growingTrail) endAt(end time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.trip.EndTime = &end
	g.trip.Status = "completed"
}

func (g *growingTrail) ListTripLocationPage(_ context.Context, _ int64, after *store.TripLocationCursor, limit int) (store.TripLocationPage, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if after != nil && g.failNextContinuationRequest {
		g.failNextContinuationRequest = false
		return store.TripLocationPage{}, errors.New("temporary continuation-page failure")
	}
	eligible := g.eligiblePointsLocked()
	start := 0
	if after != nil {
		for i, point := range eligible {
			if point.ID == after.ID && point.Timestamp == after.Timestamp && point.ReceivedAt.Equal(after.ReceivedAt) {
				start = i + 1
				break
			}
		}
	}
	end := min(start+limit, len(eligible))
	points := append([]model.LocationPoint(nil), eligible[start:end]...)
	page := store.TripLocationPage{Points: points, HasMore: end < len(eligible)}
	if page.HasMore && len(points) > 0 {
		last := points[len(points)-1]
		page.NextCursor = &store.TripLocationCursor{Timestamp: last.Timestamp, ReceivedAt: last.ReceivedAt, ID: last.ID}
	}
	return page, nil
}

func (g *growingTrail) ListTripLocationExport(_ context.Context, _, _, _ int64, _ int) ([]model.LocationPoint, error) {
	return nil, nil
}

func (g *growingTrail) ListTripLocationTimestampCounts(_ context.Context, _ int64) ([]store.TripTimestampCount, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	eligible := g.eligiblePointsLocked()
	counts := make([]store.TripTimestampCount, 0)
	for _, p := range eligible {
		if n := len(counts); n > 0 && counts[n-1].Timestamp == p.Timestamp {
			counts[n-1].Count++
		} else {
			counts = append(counts, store.TripTimestampCount{Timestamp: p.Timestamp, Count: 1})
		}
	}
	return counts, nil
}

func (g *growingTrail) ListTripLocationUpdates(_ context.Context, _ int64, afterID int64, _ time.Time, limit int) (store.TripLocationPage, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	updates := make([]model.LocationPoint, 0)
	for _, point := range g.eligiblePointsLocked() {
		if point.ID > afterID {
			updates = append(updates, point)
		}
	}
	end := min(limit+1, len(updates))
	hasMore := end > limit
	if hasMore {
		end = limit
	}
	points := append([]model.LocationPoint(nil), updates[:end]...)
	page := store.TripLocationPage{Points: points, HasMore: hasMore}
	if len(points) > 0 {
		last := points[len(points)-1]
		page.NextCursor = &store.TripLocationCursor{Timestamp: last.Timestamp, ReceivedAt: last.ReceivedAt, ID: last.ID}
	}
	return page, nil
}

// report adds n reports a few seconds apart, going north-east from the last.
func (g *growingTrail) report(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	nextTimestamp := time.Now().Unix() - int64(n*5) - 60
	if len(g.points) > 0 && nextTimestamp <= g.points[len(g.points)-1].Timestamp {
		nextTimestamp = g.points[len(g.points)-1].Timestamp + 5
	}
	for range n {
		i := len(g.points)
		g.points = append(g.points, model.LocationPoint{ID: int64(i + 1), Latitude: -1.2921 + float64(i)*0.00008, Longitude: 36.8219 + float64(i)*0.00006,
			Timestamp: nextTimestamp, ReceivedAt: time.Now()})
		nextTimestamp += 5
	}
}

// TestTripPage_TheMapGoesToTheFirstReports: a running trip's page opened
// before its first report has nothing to show the map, which starts on the
// whole world. A trip with no shape on the page, such as one known only by
// its route, has nothing else to show either. When the first reports come,
// the map has to go to them, as it does to a trail there when the page opens,
// and after that leave the view to the person looking.
func TestTripPage_TheMapGoesToTheFirstReports(t *testing.T) {
	b := admintest.OpenBrowser(t)
	trail := &growingTrail{trip: model.TripSummary{ID: 1, VehicleID: "v-1", VehicleLabel: "KCA 001", DriverName: "Asha", RouteID: "46",
		StartTime: time.Now().Add(-2 * time.Minute), Status: "active"}}
	ui := newTestAdminUI(t)
	ui.tripTrails = trail
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	mux.Handle("GET /api/v1/admin/trips/{id}/locations", api.HandleTripLocations(trail))
	site := httptest.NewServer(mux)
	defer site.Close()

	type view struct {
		Zoom     float64
		AllShown bool
	}
	look := func() view {
		var v view
		b.Eval(`(() => { const m = maps[0], shown = m.getBounds();
			return { Zoom: m.getZoom(), AllShown: window.trailNow.every((p) => shown.contains(p)) }; })()`, &v)
		return v
	}
	// What the page does every 10 seconds, done now; it is up to date once
	// its slider reaches the newest report.
	refresh := func(reports int) {
		b.Eval(`document.dispatchEvent(new Event("visibilitychange"))`, nil)
		b.Until("the page has the reports", `document.getElementById("trip-empty").hidden && document.getElementById("trip-slider").max === `+admintest.JSString(strconv.Itoa(reports-1)))
	}

	b.Open(site, "/admin/trips/1", admintest.MapProbe)
	b.Until("the page says it has no reports yet", `!document.getElementById("trip-empty").hidden && maps[0]`)
	var zoom float64
	b.Eval(`maps[0].getZoom()`, &zoom)
	require.Less(t, zoom, 5.0, "with nothing to show, the map starts far out")

	trail.report(5)
	refresh(5)
	b.Eval(`window.trailNow = `+trailJS(trail)+`; true`, nil)
	got := look()
	assert.GreaterOrEqual(t, got.Zoom, 14.0, "the map has gone to the reports")
	assert.True(t, got.AllShown, "and shows them all")

	// Someone zooms in on the newest report; the next reports leave the view
	// as they have made it.
	b.Eval(`(() => { const p = window.trailNow[window.trailNow.length - 1]; maps[0].setView(p, 18, { animate: false }); return true; })()`, nil)
	trail.report(1)
	refresh(6)
	b.Eval(`maps[0].getZoom()`, &zoom)
	assert.Equal(t, 18.0, zoom, "a later report does not take the view back out")
}

// TestTripPageLoadsMoreThan10000Reports verifies that the browser follows
// the API cursor until the complete trip is available to the replay controls.
func TestTripPageLoadsMoreThan10000Reports(t *testing.T) {
	b := admintest.OpenBrowser(t)
	end := time.Now()
	trail := &growingTrail{trip: model.TripSummary{ID: 1, VehicleID: "v-1", VehicleLabel: "KCA 001", DriverName: "Asha", RouteID: "46",
		StartTime: end.Add(-15 * time.Hour), EndTime: &end, Status: "completed"}}
	trail.report(10005)
	ui := newTestAdminUI(t)
	ui.tripTrails = trail
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	mux.Handle("GET /api/v1/admin/trips/{id}/locations", api.HandleTripLocations(trail))
	site := httptest.NewServer(mux)
	defer site.Close()

	b.Open(site, "/admin/trips/1", admintest.MapProbe)
	b.Until("the replay has loaded every report", `document.getElementById("trip-slider").max === "10004"`)
	var meta string
	b.Eval(`document.getElementById("trip-meta").textContent`, &meta)
	assert.Contains(t, meta, "report 10005 of 10005")
}

func TestTripPage_ShowsEachReportsGPSAccuracy(t *testing.T) {
	b := admintest.OpenBrowser(t)
	now := time.Now()
	fine, coarse := 8.0, 65.0
	received := now.Add(-time.Minute)
	trail := &growingTrail{trip: model.TripSummary{ID: 1, VehicleID: "v-1", VehicleLabel: "KCA 001", DriverName: "Asha", RouteID: "46",
		StartTime: now.Add(-2 * time.Minute), EndTime: &now, Status: "completed"}, points: []model.LocationPoint{
		{ID: 1, Latitude: -1.2921, Longitude: 36.8219, Accuracy: &fine, Timestamp: received.Unix() - 20, ReceivedAt: received},
		{ID: 2, Latitude: -1.2924, Longitude: 36.8220, Accuracy: &coarse, Timestamp: received.Unix() - 10, ReceivedAt: received},
		{ID: 3, Latitude: -1.2925, Longitude: 36.8221, Timestamp: received.Unix(), ReceivedAt: received},
	}}
	ui := newTestAdminUI(t)
	ui.tripTrails = trail
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	mux.Handle("GET /api/v1/admin/trips/{id}/locations", api.HandleTripLocations(trail))
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)

	b.Open(site, "/admin/trips/1", admintest.MapProbe)
	b.Until("the reports are loaded", `document.getElementById("trip-slider").max === "2"`)
	type accuracyCircle struct{ Radius, Lat, Lon float64 }
	read := func(i int) (string, []accuracyCircle) {
		t.Helper()
		script := `(() => {
			const slider = document.getElementById("trip-slider");
			slider.value = ` + strconv.Itoa(i) + `;
			slider.dispatchEvent(new Event("input"));
			const circles = [];
			maps[0].eachLayer(layer => {
				if (layer instanceof L.Circle) {
					const {lat, lng} = layer.getLatLng();
					circles.push({Radius: layer.getRadius(), Lat: lat, Lon: lng});
				}
			});
			return {Text: document.getElementById("trip-meta").textContent, Circles: circles};
		})()`
		var got struct {
			Text    string
			Circles []accuracyCircle
		}
		b.Eval(script, &got)
		return got.Text, got.Circles
	}

	text, circles := read(0)
	assert.Contains(t, text, "GPS accuracy ±8 m")
	assert.Equal(t, []accuracyCircle{{Radius: 8, Lat: -1.2921, Lon: 36.8219}}, circles)
	text, circles = read(1)
	assert.Contains(t, text, "GPS accuracy ±65 m")
	assert.Equal(t, []accuracyCircle{{Radius: 65, Lat: -1.2924, Lon: 36.8220}}, circles)
	text, circles = read(2)
	assert.Contains(t, text, "GPS accuracy unavailable")
	assert.Empty(t, circles)
}

func TestTripPageRetriesIncompleteInitialHistory(t *testing.T) {
	b := admintest.OpenBrowser(t)
	end := time.Now()
	trail := &growingTrail{trip: model.TripSummary{ID: 1, VehicleID: "v-1", VehicleLabel: "KCA 001", DriverName: "Asha", RouteID: "46",
		StartTime: end.Add(-15 * time.Hour), EndTime: &end, Status: "completed"}}
	trail.report(1005)
	trail.mu.Lock()
	trail.failNextContinuationRequest = true
	trail.mu.Unlock()
	ui := newTestAdminUI(t)
	ui.tripTrails = trail
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	mux.Handle("GET /api/v1/admin/trips/{id}/locations", api.HandleTripLocations(trail))
	site := httptest.NewServer(mux)
	defer site.Close()

	b.Open(site, "/admin/trips/1", admintest.MapProbe)
	b.Until("the first page is rendered", `document.getElementById("trip-slider").max === "999"`)
	b.Until("the retry loads the complete history", `(() => {
		document.dispatchEvent(new Event("visibilitychange"));
		return document.getElementById("trip-slider").max === "1004";
	})()`)
}

// TestTripPage_AGapWaitsForItsReports: the page lists every gap of a long trip
// before the replay has all of its reports. Showing one the replay had not got
// to went to the last report it had, so its button waits for them. The trail
// here has a gap in its first page of reports and one after it.
func TestTripPage_AGapWaitsForItsReports(t *testing.T) {
	b := admintest.OpenBrowser(t)
	end := time.Now()
	trail := &growingTrail{trip: model.TripSummary{ID: 1, VehicleID: "v-1", VehicleLabel: "KCA 001", DriverName: "Asha", RouteID: "46",
		StartTime: end.Add(-15 * time.Hour), EndTime: &end, Status: "completed"}, failNextContinuationRequest: true}
	trail.report(1005)
	for _, last := range []int{100, 1001} {
		for i := range last + 1 {
			trail.points[i].Timestamp -= 3600
		}
	}
	reports, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	store.Trails[1] = trail.points
	ui := newTestAdminUI(t)
	ui.reports = reports
	ui.tripTrails = trail
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	mux.Handle("GET /api/v1/admin/trips/{id}/locations", api.HandleTripLocations(trail))
	site := httptest.NewServer(mux)
	defer site.Close()

	b.Open(site, "/admin/trips/1", admintest.MapProbe)
	b.Until("the first page is rendered", `document.getElementById("trip-slider").max === "999"`)
	var waiting []bool
	b.Eval(`[100, 1001].map(i => document.querySelector("#trip-gaps button[data-gap='" + i + "']").disabled)`, &waiting)
	assert.Equal(t, []bool{false, true}, waiting, "only the gap in the reports loaded so far can be shown")
	b.Until("the gap can be shown once its reports are loaded", `(() => {
		document.dispatchEvent(new Event("visibilitychange"));
		return document.querySelector("#trip-gaps button[data-gap='1001']").disabled === false;
	})()`)
	b.Eval(`document.querySelector("#trip-gaps button[data-gap='1001']").click()`, nil)
	b.Until("the replay goes to the report before the gap", `document.getElementById("trip-slider").value === "1001"`)
}

func TestTripPageReconcilesHistoryWhenTripEnds(t *testing.T) {
	b := admintest.OpenBrowser(t)
	now := time.Now()
	keepTimestamp := now.Unix() - 120
	removeTimestamp := now.Unix() - 60
	trail := &growingTrail{trip: model.TripSummary{ID: 1, VehicleID: "v-1", VehicleLabel: "KCA 001", DriverName: "Asha", RouteID: "46",
		StartTime: now.Add(-10 * time.Minute), Status: "active"}, points: []model.LocationPoint{
		{ID: 1, Latitude: -1.2921, Longitude: 36.8219, Timestamp: keepTimestamp, ReceivedAt: now},
		{ID: 2, Latitude: -1.2919, Longitude: 36.8221, Timestamp: removeTimestamp, ReceivedAt: now},
	}}
	ui := newTestAdminUI(t)
	ui.tripTrails = trail
	ui.tripAlerts = &fakeTripAlerts{rows: []store.RaisedAlert{
		{Kind: alerting.AlertOffRoute, RaisedAt: now.Add(-3 * time.Minute)},
	}}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	mux.Handle("GET /api/v1/admin/trips/{id}/locations", api.HandleTripLocations(trail))
	site := httptest.NewServer(mux)
	defer site.Close()

	b.Open(site, "/admin/trips/1", admintest.MapProbe)
	b.Until("both reports are present while the trip is active", `document.getElementById("trip-slider").max === "1" && document.getElementById("trip-alerts").hidden`)
	trail.endAt(time.Unix(keepTimestamp+30, 0))
	b.Until("the ended trip is reconciled with its final eligible history", `(() => {
		document.dispatchEvent(new Event("visibilitychange"));
		return document.getElementById("trip-slider").max === "0" &&
			document.getElementById("trip-meta").textContent.includes("report 1 of 1") &&
			!document.getElementById("trip-alerts").hidden &&
			document.getElementById("trip-alerts").textContent.includes("Off route");
	})()`)
}

// trailJS is the trail's reports as [lat, lon] pairs, for the page.
func trailJS(g *growingTrail) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	pairs := make([][2]float64, len(g.points))
	for i, p := range g.points {
		pairs[i] = [2]float64{p.Latitude, p.Longitude}
	}
	raw, _ := json.Marshal(pairs)
	return string(raw)
}

func TestTripPage_ReplayJumpsToPassedStop(t *testing.T) {
	b := admintest.OpenBrowser(t)
	reports, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	end := trip.StartTime.Add(15 * time.Minute)
	trip.EndTime = &end

	trail := &growingTrail{trip: trip, points: points}
	ui := newTestAdminUI(t)
	ui.reports = reports
	ui.tripTrails = trail
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	mux.Handle("GET /api/v1/admin/trips/{id}/locations", api.HandleTripLocations(trail))
	site := httptest.NewServer(mux)
	defer site.Close()

	// The fixture passes Stop ST2 at 08:08:16. The nearest actual fix is 08:08:20.
	fixTime := reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 8, 20)).Unix()
	index := slices.IndexFunc(points, func(p model.LocationPoint) bool { return p.Timestamp == fixTime })
	require.GreaterOrEqual(t, index, 0)
	b.Open(site, "/admin/trips/1", admintest.MapProbe)
	const button = `#trip-stops button[data-replay-stop='2']`
	b.Until("the passed stop can be replayed", `document.querySelector(`+admintest.JSString(button)+`)?.disabled === false`)
	b.Eval(`document.querySelector("button[data-speed='1']").click(); document.getElementById("trip-play").click()`, nil)
	b.Until("playback is running", `document.querySelector("#trip-play span")?.textContent === "Pause"`)
	b.Eval(`document.querySelector(`+admintest.JSString(button)+`).click()`, nil)
	b.Until("the replay pauses on the nearest recorded fix",
		`document.querySelector("#trip-play span")?.textContent === "Play" &&
		document.getElementById("trip-time").textContent === "08:08:20" &&
		document.getElementById("trip-slider").value === `+admintest.JSString(strconv.Itoa(index))+` &&
		document.activeElement === document.getElementById("trip-slider")`)
}
