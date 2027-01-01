package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
)

func TestLiveMap_FiltersMarkersAndRoutesByAgencyTag(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	mux.HandleFunc("GET /api/v1/admin/vehicles/live", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		vehicles := []map[string]any{
			{"vehicle_id": "north-1", "label": "North One", "agency_tag": "north", "route_id": "R1"},
			{"vehicle_id": "north-2", "label": "North Two", "agency_tag": "north", "route_id": "R2"},
			{"vehicle_id": "other", "label": "Other Bus", "agency_tag": "all", "route_id": "R1"},
			{"vehicle_id": "untagged", "label": "Untagged Bus", "agency_tag": "", "route_id": "R2"},
		}
		for i, v := range vehicles {
			v["latitude"], v["longitude"] = -1.29+float64(i)*0.001, 36.82
			v["reported_at"], v["updated_at"] = now.Unix(), now.UTC().Format(time.RFC3339)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"count": len(vehicles), "vehicles": vehicles})
	})
	mux.HandleFunc("GET /api/v1/admin/alerts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"count":0,"alerts":[]}`))
	})
	mux.HandleFunc("GET /api/v1/gtfs/routes", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"count":0,"routes":[]}`))
	})
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)

	b.Open(site, "/admin/map", admintest.MapProbe)
	b.Until("the fleet is mapped", `document.querySelectorAll(".veh-icon").length === 4 && document.getElementById("map-agency").options.length === 4`)
	selectTag := func(tag string) {
		b.Eval(`(() => {
			const control = document.getElementById("map-agency");
			control.value = `+admintest.JSString(tag)+`;
			control.dispatchEvent(new Event("change"));
		})()`, nil)
	}
	names := func() []string {
		var shown []string
		b.Eval(`[...document.querySelectorAll(".veh-icon")].filter(n => n.style.display !== "none").map(n => n.querySelector(".veh-tag").textContent)`, &shown)
		return shown
	}

	selectTag("tag:north")
	assert.ElementsMatch(t, []string{"North One", "North Two"}, names())
	var count string
	b.Eval(`document.getElementById("map-count").textContent`, &count)
	assert.Equal(t, "2", count)

	b.Eval(`document.querySelector('#map-chips button[data-key="R2"]').click()`, nil)
	assert.Equal(t, []string{"North Two"}, names(), "route and agency filters combine")

	selectTag("tag:all")
	assert.Equal(t, []string{"Other Bus"}, names(), "a real tag called all has its own scope")
	selectTag("tag:")
	assert.Equal(t, []string{"Untagged Bus"}, names())
	selectTag("")
	assert.ElementsMatch(t, []string{"North One", "North Two", "Other Bus", "Untagged Bus"}, names())
}
