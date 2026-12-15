package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
)

type rotatingFleet struct {
	mu      sync.Mutex
	bearing float64
}

func (f *rotatingFleet) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	bearing := f.bearing
	f.mu.Unlock()
	now := time.Now()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"count": 1,
		"vehicles": []map[string]any{{
			"vehicle_id":   "v-0",
			"label":        "Bus 0",
			"latitude":     -1.29,
			"longitude":    36.82,
			"bearing":      bearing,
			"speed":        8.0,
			"gtfs_trip_id": "",
			"driver_name":  "Asha",
			"reported_at":  now.Unix(),
			"updated_at":   now.UTC().Format(time.RFC3339),
		}},
	})
}

// TestLiveMap_MarkerRotatesShortestWayAfterMultipleTurns verifies that a
// vehicle rotating clockwise past 540 accumulated degrees keeps turning by the
// shortest angular step instead of wrapping backward via a negative JS remainder.
func TestLiveMap_MarkerRotatesShortestWayAfterMultipleTurns(t *testing.T) {
	b := admintest.OpenBrowser(t)
	fleet := &rotatingFleet{bearing: 350}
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

	b.Open(site, "/admin/map", admintest.MapProbe+`Object.defineProperty(Document.prototype, "hidden", { configurable: true, get() { return !!window.tabHidden; } });`)
	b.Until("marker rendered at initial bearing", `document.querySelector(".veh-marker svg")?.style.transform === "rotate(350deg)"`)

	steps := []struct {
		bearing float64
		want    string
	}{
		{10, "rotate(370deg)"},
		{120, "rotate(480deg)"},
		{240, "rotate(600deg)"},
		{350, "rotate(710deg)"},
		{10, "rotate(730deg)"},
	}
	for _, step := range steps {
		fleet.mu.Lock()
		fleet.bearing = step.bearing
		fleet.mu.Unlock()
		b.Eval(`window.tabHidden = true; document.dispatchEvent(new Event("visibilitychange")); window.tabHidden = false; document.dispatchEvent(new Event("visibilitychange"))`, nil)
		b.Until("marker rotated to "+step.want, `document.querySelector(".veh-marker svg")?.style.transform === "`+step.want+`"`)
	}
	var transform string
	b.Eval(`document.querySelector(".veh-marker svg").style.transform`, &transform)
	assert.Equal(t, "rotate(730deg)", transform)
}
