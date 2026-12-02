package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth/feedhealthtest"
)

// TestOverview_AChartDrawsOnce: a chart grows into place when the page is
// first shown, and not again: the Overview brings itself up to date every 10
// seconds, often on the first page a tab shows after signing in, and a chart
// it brings up to date changes where it stands.
func TestOverview_AChartDrawsOnce(t *testing.T) {
	b := openBrowser(t)
	ui, mux := newOverviewMux(t, 14, 5)
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	site := httptest.NewServer(mux)
	defer site.Close()
	feedhealthtest.Record(ui.health, feedhealth.HealthReports, http.StatusCreated)

	b.open(site, "/admin/dashboard", "")
	const bars = `[...document.querySelectorAll('[data-live="reports"] .grow-y > *')]`
	b.until("the reports chart has grown into place", bars+`.length && `+bars+`.every((b) => b.getAnimations().every((a) => a.playState === "finished"))`)
	var running int
	b.eval(bars+`.filter((b) => b.getAnimations().length).length`, &running)
	require.NotZero(t, running, "on a tab's first visit the chart grows into place")

	for range 4 {
		feedhealthtest.Record(ui.health, feedhealth.HealthReports, http.StatusCreated)
	}
	// What the page does every 10 seconds, done now.
	b.eval(`document.dispatchEvent(new Event("visibilitychange"))`, nil)
	b.until("the chart has the new reports", `document.querySelector('[data-live="reports"]').textContent.includes("5 accepted")`)
	b.eval(bars+`.filter((b) => b.getAnimations().some((a) => a.playState === "running")).length`, &running)
	assert.Zero(t, running, "brought up to date, the chart does not grow from nothing again")
}
