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
	})()`, nil)
	type selection struct {
		Index string
		Clock string
		Meta  string
	}
	read := func() selection {
		var out selection
		b.Eval(`({
			index: document.getElementById("trip-slider").value,
			clock: document.getElementById("trip-time").textContent,
			meta: document.getElementById("trip-meta").textContent,
		})`, &out)
		return out
	}
	before := read()
	assert.Equal(t, "1", before.Index)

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
	assert.Contains(t, after.Meta, "report 3 of 4")
}
