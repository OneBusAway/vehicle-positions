package admin

import (
	"fmt"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
)

const jsErrorProbe = `(() => {
  window.__jsErrors = [];
  window.addEventListener("error", (e) => {
    window.__jsErrors.push(e.message || String(e.error || "error"));
  });
  window.addEventListener("unhandledrejection", (e) => {
    window.__jsErrors.push(String(e.reason));
  });
})();`

func protoTestTrip(id, routeID, headsign string) map[string]any {
	now := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	at := func(m int) string { return now.Add(time.Duration(m) * time.Minute).Format(time.RFC3339) }
	return map[string]any{
		"id":               id,
		"route_id":         routeID,
		"headsign":         headsign,
		"service_date":     "20261207",
		"timezone":         "UTC",
		"from_frequencies": false,
		"stops": []map[string]any{
			{"id": "S1", "name": "Kencom", "sequence": 1, "lat": -1.29, "lon": 36.82, "along_shape_m": 100.0, "arrival_at": at(0), "departure_at": at(1)},
			{"id": "S2", "name": "Museum Hill", "sequence": 2, "lat": -1.28, "lon": 36.83, "along_shape_m": 200.0, "arrival_at": at(5), "departure_at": at(6)},
		},
		"route": map[string]any{"short_name": "1"},
		"shape": map[string]any{"length_m": 200.0, "points": [][2]float64{{-1.29, 36.82}, {-1.28, 36.83}}},
	}
}

func assertNoJSErrors(t *testing.T, b *admintest.Browser) {
	t.Helper()
	var errs []string
	b.Eval(`window.__jsErrors`, &errs)
	assert.Empty(t, errs, "unexpected uncaught JavaScript errors or unhandled promise rejections")
}

// TestLiveMap_PrototypeSafeIdentifiers verifies that inherited Object.prototype
// property names used as GTFS or vehicle identifiers do not collide with
// internal lookup dictionaries on the live map.
func TestLiveMap_PrototypeSafeIdentifiers(t *testing.T) {
	protoNames := []string{"R1", "constructor", "__proto__", "toString", "hasOwnProperty"}

	t.Run("route_id", func(t *testing.T) {
		b := admintest.OpenBrowser(t)
		fleet := &layoutFleet{
			trips: map[string]map[string]any{
				"T1": protoTestTrip("T1", "R1", "Town"),
			},
		}
		for i, id := range protoNames {
			fleet.routes = append(fleet.routes, map[string]any{
				"id":         id,
				"short_name": fmt.Sprintf("%d", i+1),
				"long_name":  "Route " + id,
				"color":      "1565C0",
			})
			v := layoutVehicle(i, id)
			v["vehicle_id"] = fmt.Sprintf("veh-r-%d", i)
			fleet.vehicles = append(fleet.vehicles, v)
		}

		b.Open(layoutSite(t, fleet), "/admin/map", jsErrorProbe)
		b.Until("all 5 vehicle rows render", `document.querySelectorAll("#fleet-list .list-row").length === 5`)

		var chipCounts []string
		b.Eval(`[...document.querySelectorAll("#map-chips .chip .n")].map((n) => n.textContent)`, &chipCounts)
		assert.Equal(t, []string{"5", "1", "1", "1", "1", "1"}, chipCounts, "route chip counts must remain numbers")

		var groupCounts []string
		b.Eval(`[...document.querySelectorAll("#fleet-list .list-group .muted")].map((n) => n.textContent)`, &groupCounts)
		assert.Equal(t, []string{"1", "1", "1", "1", "1"}, groupCounts, "route group counts must remain numbers")

		for i, id := range protoNames {
			vehID := fmt.Sprintf("veh-r-%d", i)
			b.Eval(fmt.Sprintf(`document.querySelector('#fleet-list .list-row[data-key=%s]').click()`, admintest.JSString(vehID)), nil)
			b.Until("card loads trip details for route "+id, fmt.Sprintf(`document.querySelector("#map-detail").textContent.includes(%s) && document.querySelector("#map-detail").textContent.includes("Kencom")`, admintest.JSString(fmt.Sprintf("KCA %03d", i))))
		}

		assertNoJSErrors(t, b)
	})

	t.Run("gtfs_trip_id", func(t *testing.T) {
		tripIDs := []string{"T1", "constructor", "__proto__", "toString", "hasOwnProperty"}
		b := admintest.OpenBrowser(t)
		fleet := &layoutFleet{
			routes: []map[string]any{{"id": "R1", "short_name": "1", "long_name": "Straight", "color": "1565C0"}},
			trips:  map[string]map[string]any{},
		}
		for i, tid := range tripIDs {
			fleet.trips[tid] = protoTestTrip(tid, "R1", "Head "+tid)
			v := layoutVehicle(i, "R1")
			v["vehicle_id"] = fmt.Sprintf("veh-t-%d", i)
			v["gtfs_trip_id"] = tid
			fleet.vehicles = append(fleet.vehicles, v)
		}

		b.Open(layoutSite(t, fleet), "/admin/map", jsErrorProbe)
		b.Until("all 5 vehicle rows render", `document.querySelectorAll("#fleet-list .list-row").length === 5`)

		for i, tid := range tripIDs {
			vehID := fmt.Sprintf("veh-t-%d", i)
			b.Eval(fmt.Sprintf(`document.querySelector('#fleet-list .list-row[data-key=%s]').click()`, admintest.JSString(vehID)), nil)
			b.Until("card loads trip details for trip "+tid, fmt.Sprintf(`document.querySelector("#map-detail").textContent.includes(%s) && document.querySelector("#map-detail").textContent.includes("Kencom")`, admintest.JSString(tid)))
		}

		assertNoJSErrors(t, b)
	})

	t.Run("vehicle_id", func(t *testing.T) {
		vehIDs := []string{"v-ctrl", "constructor", "__proto__", "toString", "hasOwnProperty"}
		b := admintest.OpenBrowser(t)
		fleet := &layoutFleet{
			routes: []map[string]any{{"id": "R1", "short_name": "1", "long_name": "Straight", "color": "1565C0"}},
			trips:  map[string]map[string]any{"T1": protoTestTrip("T1", "R1", "Town")},
		}
		for i, vid := range vehIDs {
			v := layoutVehicle(i, "R1")
			v["vehicle_id"] = vid
			fleet.vehicles = append(fleet.vehicles, v)
		}

		b.Open(layoutSite(t, fleet), "/admin/map", jsErrorProbe)
		b.Until("all 5 vehicle rows render", `document.querySelectorAll("#fleet-list .list-row").length === 5`)

		for i, vid := range vehIDs {
			b.Eval(fmt.Sprintf(`document.querySelector('#fleet-list .list-row[data-key=%s]').click()`, admintest.JSString(vid)), nil)
			b.Until("card loads trip details for vehicle "+vid, fmt.Sprintf(`document.querySelector("#map-detail").textContent.includes(%s) && document.querySelector("#map-detail").textContent.includes("Kencom")`, admintest.JSString(fmt.Sprintf("KCA %03d", i))))
		}

		assertNoJSErrors(t, b)
	})

	t.Run("folded_route_groups_over_40_vehicles", func(t *testing.T) {
		b := admintest.OpenBrowser(t)
		fleet := &layoutFleet{
			trips: map[string]map[string]any{"T1": protoTestTrip("T1", "R1", "Town")},
		}
		for i, id := range protoNames {
			fleet.routes = append(fleet.routes, map[string]any{
				"id":         id,
				"short_name": fmt.Sprintf("%d", i+1),
				"long_name":  "Route " + id,
				"color":      "1565C0",
			})
		}
		for i := range 45 {
			routeID := protoNames[i%len(protoNames)]
			v := layoutVehicle(i, routeID)
			fleet.vehicles = append(fleet.vehicles, v)
		}

		b.Open(layoutSite(t, fleet), "/admin/map", jsErrorProbe)
		b.Until("all 5 folded route groups render", `document.querySelectorAll("#fleet-list button.list-group").length === 5`)

		var groupCounts []string
		b.Eval(`[...document.querySelectorAll("#fleet-list button.list-group .muted")].map((n) => n.textContent)`, &groupCounts)
		assert.Equal(t, []string{"9", "9", "9", "9", "9"}, groupCounts, "folded route group counts must be 9 each")

		for _, id := range []string{"constructor", "__proto__", "R1"} {
			groupKey := "route:" + id
			b.Eval(fmt.Sprintf(`document.querySelector('#fleet-list button.list-group[data-key=%s]').click()`, admintest.JSString(groupKey)), nil)
			b.Until("folded group "+id+" expands", `document.querySelectorAll("#fleet-list .list-row").length === 9`)
			b.Eval(`document.querySelector("#fleet-list .list-row").click()`, nil)
			b.Until("card loads trip details from expanded group "+id, `document.querySelector("#map-detail").textContent.includes("Kencom")`)
			b.Eval(fmt.Sprintf(`document.querySelector('#fleet-list button.list-group[data-key=%s]').click()`, admintest.JSString(groupKey)), nil)
			b.Until("folded group "+id+" collapses", `document.querySelectorAll("#fleet-list .list-row").length === 0`)
		}

		assertNoJSErrors(t, b)
	})
}
