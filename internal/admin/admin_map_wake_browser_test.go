package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
)

// wakingFleet is the live map's answer, which the test moves on and slows
// down while the page is open.
type wakingFleet struct {
	mu       sync.Mutex
	north    float64
	answerIn time.Duration
}

func (f *wakingFleet) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	north, wait := f.north, f.answerIn
	f.mu.Unlock()
	time.Sleep(wait)
	now := time.Now()
	vehicles := make([]map[string]any, 0, 3)
	for i := range 3 {
		vehicles = append(vehicles, map[string]any{
			"vehicle_id": fmt.Sprintf("v-%d", i), "label": fmt.Sprintf("KCA %03d", i),
			"latitude": -1.29 + float64(i)*0.002 + north, "longitude": 36.82 + float64(i)*0.003,
			"bearing": 90.0, "speed": 8.0, "gtfs_trip_id": "", "driver_name": "Asha",
			"reported_at": now.Unix(), "updated_at": now.UTC().Format(time.RFC3339),
		})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"count": len(vehicles), "vehicles": vehicles})
}

// TestLiveMap_WakingPutsTheVehiclesWhereTheyAre: between two answers 10
// seconds apart the vehicles glide, but a tab shown again after a while has
// positions minutes old. The first answer after it puts each vehicle where it
// is now at once, however long that answer takes, as the page's first answer
// does; after that they glide again.
func TestLiveMap_WakingPutsTheVehiclesWhereTheyAre(t *testing.T) {
	for _, answerIn := range []time.Duration{0, 1500 * time.Millisecond} {
		t.Run("an answer in "+answerIn.String(), func(t *testing.T) {
			b := admintest.OpenBrowser(t)
			fleet := &wakingFleet{}
			ui := newTestAdminUI(t)
			mux := http.NewServeMux()
			mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
			RegisterAdminUI(mux, ui)
			mux.Handle("GET /api/v1/admin/vehicles/live", fleet)
			for _, path := range []string{"/api/v1/admin/alerts", "/api/v1/gtfs/routes"} {
				mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.Write([]byte(`{"count": 0, "alerts": [], "routes": []}`))
				})
			}
			site := httptest.NewServer(mux)
			defer site.Close()

			// The test hides and shows the tab: document.hidden is what map.js reads.
			b.Open(site, "/admin/map", admintest.MapProbe+`Object.defineProperty(Document.prototype, "hidden", { configurable: true, get() { return !!window.tabHidden; } });`)
			b.Until("the vehicles are on the map", `document.querySelectorAll("#fleet-list .list-row").length === 3 && !document.querySelector(".leaflet-container.no-glide")`)

			b.Eval(`window.tabHidden = true; document.dispatchEvent(new Event("visibilitychange"))`, nil)
			fleet.mu.Lock()
			fleet.north, fleet.answerIn = 0.005, answerIn
			fleet.mu.Unlock()
			b.Eval(`window.tabHidden = false; document.dispatchEvent(new Event("visibilitychange"))`, nil)
			b.Until("the new positions have come", `Object.values(maps[0]._layers).filter((l) => l instanceof L.Marker && l.getElement().classList.contains("veh-icon")).every((m) => m.getLatLng().lat > -1.29 + 0.0045)`)

			// A quarter of a second on, a vehicle that jumped is where its
			// report puts it; one gliding for 10 s has barely moved.
			var short []float64
			b.Eval(`new Promise((done) => setTimeout(() => done([...document.querySelectorAll(".leaflet-marker-icon.veh-icon")].map((icon) => {
				const to = new DOMMatrix(icon.style.transform), at = new DOMMatrix(getComputedStyle(icon).transform);
				return Math.round(Math.hypot(to.m41 - at.m41, to.m42 - at.m42));
			})), 250))`, &short)
			assert.Len(t, short, 3)
			for _, px := range short {
				assert.Less(t, px, 5.0, "pixels a vehicle is short of where its report puts it")
			}
			b.Until("the vehicles glide again", `!document.querySelector(".leaflet-container.no-glide")`)
		})
	}
}
