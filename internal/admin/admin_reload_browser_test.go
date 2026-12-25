package admin

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAlertsPage_ReloadsAtCleared: the Cleared chips and pager, and Analytics'
// link to the Alerts page, all end in #cleared. There a Refresh header only
// scrolled to the card, so the page went on unchanged. It must still be asked
// for again within its 30 seconds, and come back at the same address.
func TestAlertsPage_ReloadsAtCleared(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ui, mux := newOverviewMux(t, 14, 5)
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	var asked atomic.Int64
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/alerts" {
			asked.Add(1)
		}
		mux.ServeHTTP(w, r)
	}))
	defer site.Close()

	session := admintest.CookieFor(t, "admin")
	b.Call("Network.setCookie", map[string]any{"name": session.Name, "value": session.Value, "url": site.URL}, nil)
	b.Call("Page.navigate", map[string]any{"url": site.URL + "/admin/alerts?kind=off_route#cleared"}, nil)
	b.Until("the page has loaded", `document.readyState === "complete" && location.pathname === "/admin/alerts"`)
	before := asked.Load()
	b.Eval(`(() => { window.loadedBefore = true; return true; })()`, nil)

	require.Eventually(t, func() bool { return asked.Load() > before }, 40*time.Second, 100*time.Millisecond,
		"the page is asked for again at #cleared")
	b.Until("the page has come back", `document.readyState === "complete" && !window.loadedBefore`)
	var address string
	b.Eval(`location.search + location.hash`, &address)
	assert.Equal(t, "?kind=off_route#cleared", address, "it comes back at the address it was at")
}

// TestAlertsPage_AutoRefreshDefersWhileSearching verifies that auto-refresh
// skips reloading while #alerts-q is focused or holds an unsubmitted draft, and
// resumes once the field is blurred and clean.
func TestAlertsPage_AutoRefreshDefersWhileSearching(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ui, mux := newOverviewMux(t, 14, 5)
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	var asked atomic.Int64
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/alerts" {
			asked.Add(1)
		}
		mux.ServeHTTP(w, r)
	}))
	defer site.Close()

	// Capture the 30-second auto-refresh checks so the test can fire them
	// deterministically without waiting 30 seconds per assertion.
	captureTimers := `
		window.reloadChecks = [];
		const realSetTimeout = window.setTimeout;
		window.setTimeout = function (fn, delay, ...args) {
			if (delay === 30000) {
				window.reloadChecks.push(() => fn.apply(this, args));
				return window.reloadChecks.length;
			}
			return realSetTimeout.call(this, fn, delay, ...args);
		};
	`
	b.Open(site, "/admin/alerts", captureTimers)
	b.Eval(`window.loadedBefore = true`, nil)
	before := asked.Load()

	var pending int
	b.Eval(`window.reloadChecks.length`, &pending)
	require.Equal(t, 1, pending, "auto-refresh schedules an initial check")

	// 1. Focused clean input defers reload and schedules another check.
	b.Eval(`document.getElementById("alerts-q").focus(); window.reloadChecks.shift()(); true`, nil)
	var stillHere bool
	b.Eval(`!!window.loadedBefore`, &stillHere)
	assert.True(t, stillHere, "focused search input defers reload")
	b.Eval(`window.reloadChecks.length`, &pending)
	assert.Equal(t, 1, pending, "deferred reload schedules another check")

	// 2. Blurred input with unsubmitted draft defers reload and keeps the draft.
	b.Eval(`(() => {
		const el = document.getElementById("alerts-q");
		el.value = "bus-42";
		el.blur();
		window.reloadChecks.shift()();
		return el.value;
	})()`, nil)
	b.Eval(`!!window.loadedBefore`, &stillHere)
	assert.True(t, stillHere, "unsubmitted draft defers reload even after blur")
	var draft string
	b.Eval(`document.getElementById("alerts-q").value`, &draft)
	assert.Equal(t, "bus-42", draft, "unsubmitted draft text is preserved")
	b.Eval(`window.reloadChecks.length`, &pending)
	assert.Equal(t, 1, pending, "deferred reload schedules another check")
	assert.Equal(t, before, asked.Load(), "server was not asked to reload while searching")

	// 3. Blurred clean input resumes auto-refresh.
	b.Eval(`(() => {
		const el = document.getElementById("alerts-q");
		el.value = "";
		el.blur();
		window.reloadChecks.shift()();
		return true;
	})()`, nil)
	require.Eventually(t, func() bool { return asked.Load() > before }, 10*time.Second, 50*time.Millisecond,
		"clean, blurred search input resumes auto-refresh")
	b.Until("the page has reloaded", `document.readyState === "complete" && !window.loadedBefore`)
}
