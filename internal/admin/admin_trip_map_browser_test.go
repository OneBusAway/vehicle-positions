package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// growingTrail is one running trip whose reports the test adds while its
// page is open.
type growingTrail struct {
	mu     sync.Mutex
	trip   model.TripSummary
	points []model.LocationPoint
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
	return append([]model.LocationPoint(nil), g.points...), nil
}

// report adds n reports a few seconds apart, going north-east from the last.
func (g *growingTrail) report(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for range n {
		i := len(g.points)
		g.points = append(g.points, model.LocationPoint{Latitude: -1.2921 + float64(i)*0.0008, Longitude: 36.8219 + float64(i)*0.0006,
			Timestamp: time.Now().Unix() - 60 + int64(i)*5, ReceivedAt: time.Now()})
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
