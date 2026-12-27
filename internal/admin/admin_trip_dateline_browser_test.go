package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTripPage_ReplaysAcrossTheAntimeridian(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		switch name {
		case "shapes.txt":
			return []byte("shape_id,shape_pt_lat,shape_pt_lon,shape_pt_sequence\nS1,47.6,179.99,1\nS1,47.6,-179.99,2\nS2,47.6,-179.98,1\nS2,47.6,-179.96,2\n")
		case "stops.txt":
			return []byte("stop_id,stop_name,stop_lat,stop_lon\nST1,West station,47.6,179.99\nST2,Border,47.6,180\nST3,East station,47.6,-179.99\nLP1,Loop one,47.6,-179.98\nLP2,Loop two,47.6,-179.97\nLP3,Loop three,47.6,-179.96\n")
		default:
			return body
		}
	})
	day, err := rider.ServiceDayStart("20260902", ix.Timezone())
	require.NoError(t, err)
	start := day.Add(8 * time.Hour)
	end := start.Add(10 * time.Minute)
	trail := &growingTrail{
		trip: model.TripSummary{ID: 1, VehicleID: "v-1", RouteID: "R1", GtfsTripID: "T1", StartTime: start, EndTime: &end, Status: "completed"},
		points: []model.LocationPoint{
			{ID: 1, Latitude: 47.6, Longitude: 179.995, Timestamp: start.Add(time.Minute).Unix(), ReceivedAt: start.Add(time.Minute)},
			{ID: 2, Latitude: 47.6, Longitude: -179.995, Timestamp: start.Add(time.Minute + 20*time.Second).Unix(), ReceivedAt: start.Add(time.Minute + 20*time.Second)},
		},
	}
	ui := newTestAdminUI(t)
	ui.reports = reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return ix }, reportertest.Settings)
	ui.tripTrails = trail
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	mux.Handle("GET /api/v1/admin/trips/{id}/locations", api.HandleTripLocations(trail))
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)

	b.Open(site, "/admin/trips/1", admintest.MapProbe)
	b.Until("the replay has loaded both fixes", `document.getElementById("trip-slider").max === "1"`)
	var view struct {
		Center  float64
		Zoom    int
		Widths  []float64
		Stops   []float64
		Vehicle float64
		Heading string
	}
	b.Eval(`(() => {
		const map = maps[0], widths = [], stops = [];
		let vehicle, heading;
		map.eachLayer(layer => {
			if (layer instanceof L.Polyline) {
				const bounds = layer.getBounds();
				widths.push(bounds.getEast() - bounds.getWest());
			}
			if (layer instanceof L.Marker) {
				const el = layer.getElement();
				if (el?.querySelector(".stop-marker")) stops.push(layer.getLatLng().lng);
				if (el?.querySelector(".veh-marker")) {
					vehicle = layer.getLatLng().lng;
					heading = el.querySelector("svg").style.transform;
				}
			}
		});
		return {center: map.getCenter().lng, zoom: map.getZoom(), widths, stops, vehicle, heading};
	})()`, &view)
	assert.InDelta(t, 180, view.Center, 0.05)
	assert.Greater(t, view.Zoom, 10)
	require.Len(t, view.Widths, 3, "scheduled shape and both trail strokes")
	for _, width := range view.Widths {
		assert.Less(t, width, 0.03)
	}
	require.Len(t, view.Stops, 3)
	assert.InDelta(t, 180.01, view.Stops[2], 0.00001)
	assert.InDelta(t, 180.005, view.Vehicle, 0.00001)
	assert.Equal(t, "rotate(90deg)", view.Heading)

	var between float64
	b.Eval(`new Promise(resolve => {
		let marker;
		maps[0].eachLayer(layer => {
			if (layer instanceof L.Marker && layer.getElement()?.querySelector(".veh-marker")) marker = layer;
		});
		const end = marker.getLatLng().lng;
		const slider = document.getElementById("trip-slider");
		slider.value = "0";
		slider.dispatchEvent(new Event("input"));
		const start = marker.getLatLng().lng;
		document.querySelector('button[data-speed="1"]').click();
		const timer = setTimeout(() => resolve(0), 3000);
		marker.on("move", function onMove(event) {
			const lng = event.latlng.lng;
			if (lng === start || lng === end) return;
			clearTimeout(timer);
			marker.off("move", onMove);
			resolve(lng);
		});
		document.getElementById("trip-play").click();
	})`, &between)
	assert.Greater(t, between, 179.995)
	assert.Less(t, between, 180.005)
}
