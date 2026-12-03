package admin

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// onTimeTile is how the Overview's On time today tile reads in the browser.
type onTimeTile struct {
	Value string `json:"value"`
	Muted bool   `json:"muted"`
	Note  string `json:"note"`
}

const readOnTimeTile = `(() => {
  const tile = document.querySelector('[data-count-key="on-time"]');
  const value = tile.querySelector(".tile-value");
  return { value: value.textContent.trim(), muted: value.classList.contains("muted"), note: tile.querySelector(".tile-note").textContent.trim() };
})()`

// TestOverview_InABrowser: the Overview brings itself up to date every 10
// seconds, and its On time today tile has two forms: "None yet" before the
// day's first stop is judged, and a share after. A page opened in one form has
// to change to the other when the day does: it is left open on a dispatcher's
// screen for hours, and across 03:00, when the share goes back to none.
//
// It runs only with VP_BROWSER_TESTS=1 (see admintest.OpenBrowser).
func TestOverview_InABrowser(t *testing.T) {
	b := admintest.OpenBrowser(t)

	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	store := &reportertest.Store{}
	reports := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	// From noon on the fixture's day, so that day is today. The Overview keeps
	// today's report for a minute by this clock, so each change below moves
	// it on two.
	var clock atomic.Int64
	clock.Store(reportingtest.ReportDayStart.Add(12 * time.Hour).UnixNano())
	reports.SetClock(func() time.Time { return time.Unix(0, clock.Load()) })
	ui, mux := newOverviewMux(t, 14, 5)
	ui.reports = reports
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	site := httptest.NewServer(mux)
	defer site.Close()

	judged := func(yes bool) {
		store.Mu.Lock()
		defer store.Mu.Unlock()
		store.Trips, store.Trails = nil, nil
		if yes {
			store.Trips, store.Trails = trips, trails
		}
		clock.Add(int64(2 * time.Minute))
	}
	// What the page does every 10 seconds, done now.
	refresh := func() { b.Eval(`document.dispatchEvent(new Event("visibilitychange"))`, nil) }

	b.Open(site, "/admin/dashboard", "")
	b.Until("the Overview has its tiles", `document.querySelector('[data-count-key="on-time"]')`)
	var tile onTimeTile
	b.Eval(readOnTimeTile, &tile)
	require.Equal(t, onTimeTile{Value: "None yet", Muted: true, Note: "No stop has been passed yet today"}, tile, "no stop has been judged when the page opens")

	judged(true)
	refresh()
	b.Until("the tile shows the day's share", `!document.querySelector('[data-count-key="on-time"] .tile-value').classList.contains("muted")`)
	b.Until("the share has counted up to its value", `document.querySelector('[data-live="on-time"]').textContent === document.querySelector('[data-live="on-time"]').dataset.count`)
	b.Eval(readOnTimeTile, &tile)
	assert.Regexp(t, `^\d+%$`, tile.Value, "the tile shows a share")
	assert.Regexp(t, `^\d+% early, \d+% late$`, tile.Note)

	var lede string
	b.Eval(`document.querySelector('[data-live="lede"]').textContent`, &lede)
	assert.Contains(t, lede, tile.Value+" of the stops passed today were on time", "the tile and the lede beside it agree")

	// As over 03:00, when a new day starts with no stop judged.
	judged(false)
	refresh()
	b.Until("the tile goes back to none", `document.querySelector('[data-count-key="on-time"] .tile-value').classList.contains("muted")`)
	b.Eval(readOnTimeTile, &tile)
	assert.Equal(t, onTimeTile{Value: "None yet", Muted: true, Note: "No stop has been passed yet today"}, tile)
}
