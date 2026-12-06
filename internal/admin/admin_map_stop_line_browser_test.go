package admin

import (
	"fmt"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
)

// TestLiveMap_TheCardNamesTheStop: a vehicle's card on the live map names the
// stop its latest report names, with when it is due on the agency's clock.
// map.js finds the stop in the vehicle's trip (stopIn) and words its time
// (due): by the stop's id, and by its sequence where a loop calls at the same
// stop twice; leaving the stop, or reaching it when it is the last; and the
// name alone for a trip frequencies.txt runs, whose stop times are only the
// pattern of its runs, or a zone the browser does not know.
//
// It runs only with VP_BROWSER_TESTS=1 (see admintest.OpenBrowser).
func TestLiveMap_TheCardNamesTheStop(t *testing.T) {
	// 08:00 in Nairobi, three hours ahead of UTC all year.
	nairobi := time.FixedZone("EAT", 3*3600)
	at := func(h, m int) string { return time.Date(2026, 12, 7, h, m, 0, 0, nairobi).UTC().Format(time.RFC3339) }
	stop := func(id, name string, seq, h, m int) map[string]any {
		// Each stop is left a minute after it is reached, so the two can be told apart.
		return map[string]any{"id": id, "name": name, "sequence": seq, "lat": -1.29, "lon": 36.82, "along_shape_m": float64(seq * 100),
			"arrival_at": at(h, m), "departure_at": at(h, m+1)}
	}
	trip := func(id, timezone string, fromFrequencies bool, stops ...map[string]any) map[string]any {
		return map[string]any{"id": id, "route_id": "R1", "headsign": "Town", "service_date": "20261207", "timezone": timezone,
			"from_frequencies": fromFrequencies, "stops": stops, "route": map[string]any{"short_name": "1"},
			"shape": map[string]any{"length_m": 300.0, "points": [][2]float64{{-1.29, 36.82}, {-1.28, 36.83}}}}
	}
	line := []map[string]any{stop("S1", "Kencom", 1, 8, 0), stop("S2", "Museum Hill", 2, 8, 5), stop("S3", "Thika", 3, 8, 10)}
	fleet := &layoutFleet{trips: map[string]map[string]any{
		"T1":   trip("T1", "Africa/Nairobi", false, line...),
		"LOOP": trip("LOOP", "Africa/Nairobi", false, stop("H", "Hub", 1, 9, 0), stop("M", "Market", 2, 9, 10), stop("H", "Hub", 3, 9, 20)),
		"FREQ": trip("FREQ", "Africa/Nairobi", true, line...),
		"ZONE": trip("ZONE", "Nowhere/Unknown", false, line...),
	}}

	cases := []struct {
		name, trip, stopID string
		sequence           int
		want               string
	}{
		{"the next stop, as it is left", "T1", "S2", 2, "Museum Hill · 08:06"},
		{"the last stop, as it is reached", "T1", "S3", 3, "Thika · 08:10"},
		{"a loop's first call at a stop it calls at twice", "LOOP", "H", 1, "Hub · 09:01"},
		{"a loop's second call, told apart by its sequence", "LOOP", "H", 3, "Hub · 09:20"},
		{"a loop call whose sequence matches neither is not guessed at", "LOOP", "H", 9, "Not known"},
		{"a stop the trip does not call at", "T1", "S9", 9, "Not known"},
		{"a trip frequencies.txt runs, by name alone", "FREQ", "S2", 2, "Museum Hill"},
		{"a zone the browser does not know, by name alone", "ZONE", "S2", 2, "Museum Hill"},
	}
	for i, c := range cases {
		v := layoutVehicle(i, "R1")
		v["vehicle_id"], v["gtfs_trip_id"], v["stop_id"], v["stop_sequence"] = fmt.Sprintf("case-%d", i), c.trip, c.stopID, c.sequence
		fleet.vehicles = append(fleet.vehicles, v)
	}

	b := admintest.OpenBrowser(t)
	b.Open(layoutSite(t, fleet), "/admin/map", "")
	b.Until("the vehicles are listed", fmt.Sprintf(`document.querySelectorAll("#fleet-list .list-row").length === %d`, len(cases)))
	// The card's stop line: its <dd>, under "Next stop" or "At stop".
	const stopLine = `[...document.querySelectorAll("#map-detail dl > div")].find((w) => / stop$/.test(w.querySelector("dt").textContent)).querySelector("dd").textContent`
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := b.In(t)
			b.Eval(fmt.Sprintf(`document.querySelector('#fleet-list .list-row[data-key="case-%d"]').click()`, i), nil)
			// The card is this vehicle's, and its trip has come.
			b.Until("the card has its trip", fmt.Sprintf(`document.querySelector("#map-detail").textContent.includes("KCA %03d") && `, i)+stopLine+` !== ""`)
			var got string
			b.Eval(stopLine, &got)
			assert.Equal(t, c.want, got)
		})
	}
}
