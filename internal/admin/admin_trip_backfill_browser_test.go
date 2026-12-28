package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
)

func TestTripPage_PreservesPausedReportWhenAnEarlierPointArrives(t *testing.T) {
	b := admintest.OpenBrowser(t)
	trail := &growingTrail{trip: model.TripSummary{
		ID: 1, VehicleID: "v-1", RouteID: "46", StartTime: time.Now().Add(-3 * time.Minute), Status: "active",
	}}
	trail.report(3)
	ui := newTestAdminUI(t)
	ui.tripTrails = trail
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	mux.Handle("GET /api/v1/admin/trips/{id}/locations", api.HandleTripLocations(trail))
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)

	b.Open(site, "/admin/trips/1", admintest.MapProbe)
	b.Until("the three original reports are available", `document.getElementById("trip-slider").max === "2"`)
	b.Eval(`(() => {
		const slider = document.getElementById("trip-slider");
		slider.value = "1";
		slider.dispatchEvent(new Event("input"));
		// Pause two seconds into the five-second segment after report two.
		const requestFrame = window.requestAnimationFrame;
		let nextFrame;
		window.requestAnimationFrame = callback => { nextFrame = callback; };
		try {
			probe.press('[data-speed="1"]');
			probe.press("#trip-play");
			nextFrame(performance.now() + 2000);
			probe.press("#trip-play");
		} finally {
			window.requestAnimationFrame = requestFrame;
		}
		const map = maps[0];
		map.setView([0, 0], map.getZoom(), {animate: false});
		window.movesAfterPan = probe.heard("movestart");
	})()`, nil)
	type selection struct {
		Index  string
		Clock  string
		Meta   string
		Thumb  float64
		Center [2]float64
		Marker [2]float64
		Moves  int
	}
	read := func() selection {
		var out selection
		b.Eval(`(() => {
			const map = maps[0];
			const center = map.getCenter();
			let marker;
			map.eachLayer(layer => {
				if (layer instanceof L.Marker && layer.getElement()?.classList.contains("veh-icon")) marker = layer;
			});
			const markerPosition = marker.getLatLng();
			return {
				index: document.getElementById("trip-slider").value,
				clock: document.getElementById("trip-time").textContent,
				meta: document.getElementById("trip-meta").textContent,
				thumb: parseFloat(document.getElementById("trip-thumb").style.left),
				center: [center.lat, center.lng],
				marker: [markerPosition.lat, markerPosition.lng],
				moves: window.movesAfterPan(),
			};
		})()`, &out)
		return out
	}
	before := read()
	assert.Equal(t, "1", before.Index)
	assert.InDelta(t, 70, before.Thumb, 1)

	trail.mu.Lock()
	late := trail.points[0]
	late.ID = 4
	late.Timestamp += 2
	late.ReceivedAt = time.Now()
	trail.points = append(trail.points, late)
	trail.mu.Unlock()
	b.Until("the delayed report has joined the trail", `(() => {
		document.dispatchEvent(new Event("visibilitychange"));
		return document.getElementById("trip-slider").max === "3";
	})()`)
	after := read()
	assert.Equal(t, "2", after.Index)
	assert.Equal(t, before.Clock, after.Clock)
	assert.Equal(t, before.Thumb, after.Thumb)
	assert.Equal(t, before.Center, after.Center)
	assert.Equal(t, before.Marker, after.Marker)
	assert.Zero(t, after.Moves)
	assert.Contains(t, after.Meta, "report 3 of 4")
}
