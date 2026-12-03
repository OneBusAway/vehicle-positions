package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
)

// TestAlertsPage_ACardOpensItsTrip: on a phone a list table is one card per
// row, and a press anywhere on the card opens the row's page, as on Trips and
// Analytics: the column of chevrons is not shown there. A cleared alert's
// card opens its trip.
func TestAlertsPage_ACardOpensItsTrip(t *testing.T) {
	b := admintest.OpenBrowser(t)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	ui := newTestAdminUI(t)
	ui.clearedAlerts = &fakeClearedAlerts{alerts: []alerting.ClearedAlert{clearedAt(alerting.AlertOffRoute, "v-12", today.Add(9*time.Hour), 18*time.Minute)}}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	RegisterAdminUI(mux, ui)
	site := httptest.NewServer(mux)
	defer site.Close()

	// What a press at the middle of the cleared alert's row lands on, and the
	// trips its row shows a link to.
	const pressed = `(() => { const row = document.querySelector("#cleared tbody tr"), r = row.getBoundingClientRect();
		const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2), a = hit && hit.closest("a[href]");
		return { Pressed: a ? a.getAttribute("href") : "", Shown: [...row.querySelectorAll("a[href]")].filter((a) => a.getBoundingClientRect().width > 0).map((a) => a.getAttribute("href")) }; })()`
	type row struct {
		Pressed string
		Shown   []string
	}
	for _, width := range []int{390, 1280} {
		b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 844, "deviceScaleFactor": 1, "mobile": width < 768}, nil)
		b.Open(site, "/admin/alerts", "")
		var got row
		b.Eval(pressed, &got)
		assert.Contains(t, got.Shown, "/admin/trips/7", "at %d px the row shows a link to its trip", width)
		if width < 768 {
			assert.Equal(t, "/admin/trips/7", got.Pressed, "at %d px a press on the card opens its trip", width)
		}
	}
}
