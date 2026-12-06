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

// layoutFleet answers the live map's questions as the test sets them. A trip
// not in trips is one the catalog does not know.
type layoutFleet struct {
	mu       sync.Mutex
	vehicles []map[string]any
	routes   []map[string]any
	trips    map[string]map[string]any
	failing  bool
}

// layoutVehicle is a vehicle reporting now on route, on a trip in the
// timetable: its card names its next stop and how late it is.
func layoutVehicle(i int, route string) map[string]any {
	now := time.Now()
	return map[string]any{
		"vehicle_id": fmt.Sprintf("v-%03d", i), "label": fmt.Sprintf("KCA %03d", i), "route_id": route,
		"latitude": -1.29 + float64(i)*0.002, "longitude": 36.82 + float64(i%7)*0.003, "bearing": 90.0, "speed": 8.0,
		"gtfs_trip_id": "T1", "trip_db_id": 7, "stop_id": "S1", "stop_sequence": 1, "current_status": "IN_TRANSIT_TO",
		"schedule_deviation_s": 130, "driver_name": "Asha", "reported_at": now.Unix(), "updated_at": now.UTC().Format(time.RFC3339),
	}
}

func layoutSite(t *testing.T, fleet *layoutFleet) *httptest.Server {
	t.Helper()
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	answer := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body)
	}
	mux.HandleFunc("GET /api/v1/admin/vehicles/live", func(w http.ResponseWriter, _ *http.Request) {
		fleet.mu.Lock()
		defer fleet.mu.Unlock()
		if fleet.failing {
			answer(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		answer(w, http.StatusOK, map[string]any{"count": len(fleet.vehicles), "vehicles": fleet.vehicles})
	})
	mux.HandleFunc("GET /api/v1/gtfs/routes", func(w http.ResponseWriter, _ *http.Request) {
		fleet.mu.Lock()
		defer fleet.mu.Unlock()
		routes := fleet.routes
		if routes == nil {
			routes = []map[string]any{}
		}
		answer(w, http.StatusOK, map[string]any{"routes": routes})
	})
	mux.HandleFunc("GET /api/v1/admin/alerts", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, map[string]any{"count": 0, "alerts": []any{}})
	})
	mux.HandleFunc("GET /api/v1/gtfs/routes/{route_id}/trips", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, map[string]any{"trips": []any{}})
	})
	mux.HandleFunc("GET /api/v1/gtfs/trips/{trip_id}", func(w http.ResponseWriter, r *http.Request) {
		fleet.mu.Lock()
		defer fleet.mu.Unlock()
		if trip, ok := fleet.trips[r.PathValue("trip_id")]; ok {
			answer(w, http.StatusOK, trip)
			return
		}
		answer(w, http.StatusNotFound, map[string]string{"error": "unknown trip"})
	})
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)
	return site
}

// pressedOn is what a press at the middle of the element sel names would land
// on: the id or data-key of the nearest element that has one.
const pressedOn = `((sel) => { const r = document.querySelector(sel).getBoundingClientRect();
	const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2), own = hit && hit.closest("[id], [data-key]");
	return own ? own.id || "data-key=" + own.dataset.key : String(hit); })`

// TestLiveMap_OnAPhoneAnOpenSheetCanBeShut: on a phone the vehicle list and a
// vehicle's card are sheets from the bottom of the map, and the map's buttons
// a column at its top right. On a short screen a sheet reaches up past the
// buttons, where its Close button is. A press there has to shut the sheet,
// not zoom the map: on a phone the X is the only way to shut the list.
func TestLiveMap_OnAPhoneAnOpenSheetCanBeShut(t *testing.T) {
	for _, height := range []int{664, 740} {
		t.Run(fmt.Sprintf("390x%d", height), func(t *testing.T) {
			b := admintest.OpenBrowser(t)
			b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": height, "deviceScaleFactor": 2, "mobile": true}, nil)
			fleet := &layoutFleet{routes: []map[string]any{{"id": "R1", "short_name": "1", "long_name": "Thika Road", "color": "1565C0"}}}
			for i := range 15 {
				fleet.vehicles = append(fleet.vehicles, layoutVehicle(i, "R1"))
			}
			b.Open(layoutSite(t, fleet), "/admin/map", "")
			b.Until("the vehicles are listed", `document.querySelectorAll("#fleet-list .list-row").length === 15`)

			b.Eval(`document.getElementById("map-list-open").click()`, nil)
			b.Settled("the list is open", "#map-list")
			var under string
			b.Eval(pressedOn+`("#map-list-close")`, &under)
			assert.Equal(t, "map-list-close", under, "a press on the list's Close button shuts the list")

			b.Eval(`document.querySelector("#fleet-list .list-row").click()`, nil)
			b.Settled("the card is open", "#map-detail")
			b.Eval(pressedOn+`("#map-detail [data-key=close]")`, &under)
			assert.Equal(t, "data-key=close", under, "a press on the card's Close button shuts the card")
		})
	}
}

// TestLiveMap_TheBannerLeavesTheCardFree: when the server stops answering, a
// banner over the map says so and since when, and stays until it answers. On
// a phone it has to leave an open card's buttons free, and the map's buttons
// too; on a wide screen it stays where it was, centred at the foot of the map.
func TestLiveMap_TheBannerLeavesTheCardFree(t *testing.T) {
	for _, width := range []int{390, 1280} {
		t.Run(fmt.Sprintf("%d wide", width), func(t *testing.T) {
			b := admintest.OpenBrowser(t)
			b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 844, "deviceScaleFactor": 2, "mobile": width < 768}, nil)
			fleet := &layoutFleet{}
			for i := range 5 {
				fleet.vehicles = append(fleet.vehicles, layoutVehicle(i, "R1"))
			}
			b.Open(layoutSite(t, fleet), "/admin/map", "")
			b.Until("the vehicles are listed", `document.querySelectorAll("#fleet-list .list-row").length === 5`)
			b.Eval(`document.querySelector("#fleet-list .list-row").click()`, nil)
			b.Settled("the card is open", "#map-detail")

			fleet.mu.Lock()
			fleet.failing = true
			fleet.mu.Unlock()
			// The page asks again at once when it is shown.
			b.Eval(`document.dispatchEvent(new Event("visibilitychange"))`, nil)
			b.Until("the page says the server does not answer", `!document.getElementById("map-stale").hidden`)

			var under map[string]string
			b.Eval(`Object.fromEntries(["follow", "trip", "vehicle", "close"].map((k) => [k, `+pressedOn+`("#map-detail [data-key=" + k + "]")]))`, &under)
			for key, got := range under {
				assert.Equal(t, "data-key="+key, got, "a press on the card's %s button reaches it", key)
			}
			var banner struct {
				OverButtons, Centred, AtFoot bool
			}
			b.Eval(`(() => { const s = document.getElementById("map-stale").getBoundingClientRect(), c = document.querySelector(".map-ctl").getBoundingClientRect(),
				m = document.querySelector(".page-map").getBoundingClientRect();
				return { OverButtons: s.right > c.left && s.left < c.right && s.bottom > c.top && s.top < c.bottom,
					Centred: Math.abs((s.left + s.right) / 2 - (m.left + m.right) / 2) < 2, AtFoot: m.bottom - s.bottom < 60 }; })()`, &banner)
			assert.False(t, banner.OverButtons, "the banner leaves the map's buttons free")
			if width >= 768 {
				assert.True(t, banner.Centred && banner.AtFoot, "on a wide screen the banner is centred at the foot of the map: %+v", banner)
			}
		})
	}
}

// TestLiveMap_ARouteHeadingKeepsToItsRow: in the vehicle list each route has
// a heading one row high. With over 40 vehicles every route is folded, and a
// folded route says how many of its vehicles need attention. A long route name
// beside that has to be cut short on that one row, not run into the headings
// above and below it, and the count of those needing attention has to show
// whole.
func TestLiveMap_ARouteHeadingKeepsToItsRow(t *testing.T) {
	b := admintest.OpenBrowser(t)
	fleet := &layoutFleet{routes: []map[string]any{
		{"id": "R1", "short_name": "46", "long_name": "Kawangware – Kencom – Embakasi", "color": "1565C0"},
		{"id": "R2", "short_name": "48", "long_name": "Downtown Seattle – University District – Northgate", "color": "C62828"},
		{"id": "R3", "short_name": "111", "long_name": "Ngong Road – Karen – Kencom", "color": "2E7D32"},
	}}
	quiet := time.Now().Add(-200 * time.Second)
	for i := range 45 {
		v := layoutVehicle(i, []string{"R1", "R2", "R3"}[i%3])
		if i < 6 {
			v["reported_at"], v["updated_at"] = quiet.Unix(), quiet.UTC().Format(time.RFC3339)
		}
		fleet.vehicles = append(fleet.vehicles, v)
	}
	b.Open(layoutSite(t, fleet), "/admin/map", "")
	b.Until("every route is folded, under its name", `document.querySelectorAll("#fleet-list button.list-group").length === 3 && document.querySelector("#fleet-list").textContent.includes("Northgate")`)

	var heads []struct {
		Text                 string
		WithinRow, Attention bool
	}
	b.Eval(`[...document.querySelectorAll("#fleet-list .list-group")].map((g) => { const row = g.getBoundingClientRect();
		const inRow = [...g.children].every((c) => { const r = c.getBoundingClientRect(); return r.top >= row.top - 1 && r.bottom <= row.bottom + 1; });
		const att = [...g.children].find((c) => / need/.test(c.textContent));
		return { Text: g.textContent, WithinRow: inRow, Attention: !!att && att.scrollWidth <= att.clientWidth && att.getClientRects().length === 1 }; })`, &heads)
	assert.Len(t, heads, 3)
	for _, h := range heads {
		assert.True(t, h.WithinRow, "%s: the heading's text stays on its row", h.Text)
		assert.True(t, h.Attention, "%s: how many need attention shows whole on one line", h.Text)
	}
}
