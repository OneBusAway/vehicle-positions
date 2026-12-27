package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

func TestLiveMap_VehicleLinkWaitsForThatVehicle(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ui := newTestAdminUI(t)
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
	site := httptest.NewServer(mux)
	defer site.Close()

	now := time.Now().Unix()
	report := func(id string) {
		ui.tracker.Update(&model.LocationReport{
			VehicleID: id, Latitude: -1.29, Longitude: 36.82, Timestamp: now,
		})
	}
	report("bus-other")
	b.Open(site, "/admin/map?vehicle_id=bus-link", admintest.MapProbe+`Object.defineProperty(Document.prototype, "hidden", { configurable: true, get() { return !!window.tabHidden; } });`)
	b.Until("notice for the bus that has not reported", `!document.querySelector("#map-target-missing")?.hidden && document.querySelector("#map-target-missing")?.innerText.includes("bus-link")`)
	b.Until("other vehicle stays visible", `document.querySelector("#fleet-list [data-key='bus-other']") !== null`)

	report("bus-link")
	b.Eval(`window.tabHidden = true; document.dispatchEvent(new Event("visibilitychange")); window.tabHidden = false; document.dispatchEvent(new Event("visibilitychange"))`, nil)
	b.Until("selected bus opens when it reports", `document.querySelector("#map-detail .veh-name")?.textContent === "bus-link" && document.querySelector("#map-target-missing").hidden`)

	b.Eval(`document.querySelector("#map-detail [aria-label='Close']").click()`, nil)
	b.Until("closing the bus returns to the fleet URL", `!new URLSearchParams(location.search).has("vehicle_id") && document.querySelector("#map-detail").hidden`)

	b.Eval(`document.querySelector("#fleet-list [data-key='bus-other']").click()`, nil)
	b.Until("choosing another bus sets its shareable link", `new URLSearchParams(location.search).get("vehicle_id") === "bus-other"`)
}
