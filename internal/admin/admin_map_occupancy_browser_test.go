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

func TestLiveMap_ShowsAndClearsDriverOccupancy(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ui := newTestAdminUI(t)
	now := time.Now().Unix()
	report := func(ts int64, status *string) {
		ui.tracker.Update(&model.LocationReport{
			VehicleID: "bus-1", TripID: "run-1", Latitude: -1.29, Longitude: 36.82, Timestamp: ts, OccupancyStatus: status,
		})
	}
	full := "FULL"
	report(now, &full)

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

	b.Open(site, "/admin/map", admintest.MapProbe+`Object.defineProperty(Document.prototype, "hidden", { configurable: true, get() { return !!window.tabHidden; } });`)
	b.Until("vehicle row shown as Full", `document.querySelector("#fleet-list [data-key='bus-1']")?.innerText.includes("Full") === true`)
	b.Eval(`document.querySelector("#fleet-list [data-key='bus-1']").click()`, nil)
	b.Until("driver reports a full vehicle", `[...document.querySelectorAll("#map-detail dl div")].some(row => !row.hidden && row.innerText.includes("Occupancy") && row.innerText.includes("Full"))`)

	report(now+1, nil)
	b.Eval(`window.tabHidden = true; document.dispatchEvent(new Event("visibilitychange")); window.tabHidden = false; document.dispatchEvent(new Event("visibilitychange"))`, nil)
	b.Until("next report clears the occupancy row", `[...document.querySelectorAll("#map-detail dl div")].some(row => row.hidden && row.querySelector("dt")?.textContent === "Occupancy")`)
	b.Until("next report clears Full in the list", `document.querySelector("#fleet-list [data-key='bus-1']")?.innerText.includes("Full") === false`)
}
