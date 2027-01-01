package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
)

// vehicleLinkSite serves the live map with bus-link, labelled "KCA 123A", on
// the roster but not reporting. report has a vehicle report now.
func vehicleLinkSite(t *testing.T) (site *httptest.Server, report func(id string)) {
	t.Helper()
	ui := newTestAdminUI(t)
	ui.vehicles = &fakeVehicleStore{vehicles: map[string]*store.VehicleResponse{"bus-link": {ID: "bus-link", Label: "KCA 123A", Active: true}}}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	st := &admintest.NoopStore{}
	mux.Handle("GET /api/v1/admin/vehicles/live", api.HandleLiveVehicles(ui.tracker, st, st))
	for _, path := range []string{"/api/v1/admin/alerts", "/api/v1/gtfs/routes"} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"count": 0, "alerts": [], "routes": []}`))
		})
	}
	site = httptest.NewServer(mux)
	t.Cleanup(site.Close)
	now := time.Now().Unix()
	return site, func(id string) {
		ui.tracker.Update(&model.LocationReport{
			VehicleID: id, Latitude: -1.29, Longitude: 36.82, Timestamp: now,
		})
	}
}

const (
	// tabProbe lets askAgain hide the tab and show it, which has the page ask
	// for the live answer at once.
	tabProbe = `Object.defineProperty(Document.prototype, "hidden", { configurable: true, get() { return !!window.tabHidden; } });`
	askAgain = `window.tabHidden = true; document.dispatchEvent(new Event("visibilitychange")); window.tabHidden = false; document.dispatchEvent(new Event("visibilitychange"))`
	// waitingFor is whether the panel is up and names the linked vehicle by
	// its label.
	waitingFor = `!!document.querySelector("#map-target-missing")?.checkVisibility() && document.querySelector("#map-target-missing").innerText.includes("Waiting for KCA 123A to report.")`
)

func TestLiveMap_VehicleLinkWaitsForThatVehicle(t *testing.T) {
	t.Run("computer", func(t *testing.T) {
		b := admintest.OpenBrowser(t)
		site, report := vehicleLinkSite(t)
		report("bus-other")
		b.Open(site, "/admin/map?vehicle_id=bus-link", admintest.MapProbe+tabProbe)
		b.Until("notice for the bus that has not reported", waitingFor)
		b.Until("other vehicle stays visible", `document.querySelector("#fleet-list [data-key='bus-other']") !== null`)
		var beside bool
		b.Eval(`!document.querySelector("#map-list").hidden && `+waitingFor, &beside)
		assert.True(t, beside, "on a computer the notice stays up beside the open list")

		report("bus-link")
		b.Eval(askAgain, nil)
		b.Until("selected bus opens when it reports", `document.querySelector("#map-detail .veh-name")?.textContent === "bus-link" && document.querySelector("#map-target-missing").hidden`)

		b.Eval(`document.querySelector("#map-detail [aria-label='Close']").click()`, nil)
		b.Until("closing the bus returns to the fleet URL", `!new URLSearchParams(location.search).has("vehicle_id") && document.querySelector("#map-detail").hidden`)

		b.Eval(`document.querySelector("#fleet-list [data-key='bus-other']").click()`, nil)
		b.Until("choosing another bus sets its shareable link", `new URLSearchParams(location.search).get("vehicle_id") === "bus-other"`)
	})

	// On a phone the list is a sheet in the same place as the notice, so the
	// notice makes way for it, and the link goes on waiting.
	t.Run("phone", func(t *testing.T) {
		b := admintest.OpenBrowser(t)
		b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": true}, nil)
		site, report := vehicleLinkSite(t)
		report("bus-1")
		report("bus-2")
		b.Open(site, "/admin/map?vehicle_id=bus-link", admintest.MapProbe+tabProbe)
		b.Until("notice for the bus that has not reported", waitingFor)

		listIsFree := func(when, last string) {
			t.Helper()
			b.Settled("the list is open "+when, "#map-list")
			var shown bool
			b.Eval(`document.querySelector("#map-target-missing").checkVisibility()`, &shown)
			assert.False(t, shown, "the notice is away %s", when)
			var under string
			b.Eval(pressedOn+`("#fleet-list [data-key='`+last+`']")`, &under)
			assert.Equal(t, "data-key="+last, under, "a press on the list's last row %s", when)
		}
		b.Eval(`document.querySelector("#map-list-open").click()`, nil)
		listIsFree("when it is opened", "bus-2")

		report("bus-3")
		b.Eval(askAgain, nil)
		b.Until("the next answer is drawn", `document.querySelector("#fleet-list [data-key='bus-3']") !== null`)
		listIsFree("after the next answer", "bus-3")

		var back bool
		b.Eval(`document.querySelector("#map-list-close").click(); `+waitingFor, &back)
		assert.True(t, back, "the notice is back as soon as the list is shut, not at the next answer")

		report("bus-link")
		b.Eval(askAgain, nil)
		b.Until("the bus opens when it reports", `document.querySelector("#map-detail .veh-name")?.textContent === "bus-link" && document.querySelector("#map-target-missing").hidden`)
	})
}

// A link to a vehicle that is reporting flies to it as soon as the first view
// is up. The vehicle has to be drawn where it is as the map lands: it used to
// glide there over the ten seconds after.
func TestLiveMap_VehicleLinkDrawsTheVehicleInPlace(t *testing.T) {
	b := admintest.OpenBrowser(t)
	site, report := vehicleLinkSite(t)
	report("bus-link")
	b.Open(site, "/admin/map?vehicle_id=bus-link", admintest.MapProbe)
	b.Until("the map has flown to the bus", `window.maps && maps[0].getZoom() === 15 && !probe.marked()`)

	var off float64
	b.Eval(`(() => {
		const map = maps[0], at = map.latLngToContainerPoint([-1.29, 36.82]);
		const box = map.getContainer().getBoundingClientRect(), marker = document.querySelector(".veh-icon").getBoundingClientRect();
		return Math.hypot(marker.left + marker.width / 2 - box.left - at.x, marker.top + marker.height / 2 - box.top - at.y);
	})()`, &off)
	assert.Less(t, off, 5.0, "pixels between the marker and the bus")
}
