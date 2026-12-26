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

// openAlertsWithTicks opens an Alerts page whose 30-second reload check the
// test fires itself, as window.reloadChecks[0](), and gives the count of times
// the page has been asked for.
func openAlertsWithTicks(t *testing.T, b *admintest.Browser, path string) *atomic.Int64 {
	t.Helper()
	ui, mux := newOverviewMux(t, 14, 5)
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	asked := new(atomic.Int64)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/alerts" {
			asked.Add(1)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(site.Close)

	// Capture the 30-second auto-refresh interval so the test can fire ticks
	// deterministically without waiting 30 seconds per assertion.
	captureTimers := `
		window.reloadChecks = [];
		const realSetInterval = window.setInterval;
		window.setInterval = function (fn, delay, ...args) {
			if (delay === 30000) {
				window.reloadChecks.push(() => fn.apply(this, args));
				return window.reloadChecks.length;
			}
			return realSetInterval.call(this, fn, delay, ...args);
		};
	`
	b.Open(site, path, captureTimers)
	b.Eval(`window.loadedBefore = true`, nil)

	var pending int
	b.Eval(`window.reloadChecks.length`, &pending)
	require.Equal(t, 1, pending, "auto-refresh registers a repeating check")
	return asked
}

// TestAlertsPage_AutoRefreshDefersWhileSearching verifies that auto-refresh
// skips reloading while #alerts-q is focused or holds an unsubmitted draft, and
// resumes once the field is blurred and clean.
func TestAlertsPage_AutoRefreshDefersWhileSearching(t *testing.T) {
	b := admintest.OpenBrowser(t)
	asked := openAlertsWithTicks(t, b, "/admin/alerts")
	before := asked.Load()

	// A reload takes effect a moment after location.reload(), so the page is
	// watched for a while rather than looked at once.
	staysPut := func(why string) {
		t.Helper()
		require.Never(t, func() bool { return asked.Load() > before }, 500*time.Millisecond, 20*time.Millisecond, why)
		var stillHere bool
		b.Eval(`!!window.loadedBefore`, &stillHere)
		require.True(t, stillHere, why)
	}

	// 1. Focused clean input defers reload.
	b.Eval(`document.getElementById("alerts-q").focus(); window.reloadChecks[0](); true`, nil)
	staysPut("focused search input defers reload")

	// 2. Blurred input with unsubmitted draft defers reload and keeps the draft.
	b.Eval(`(() => {
		const el = document.getElementById("alerts-q");
		el.value = "bus-42";
		el.blur();
		window.reloadChecks[0]();
		return el.value;
	})()`, nil)
	staysPut("unsubmitted draft defers reload even after blur")
	var draft string
	b.Eval(`document.getElementById("alerts-q").value`, &draft)
	assert.Equal(t, "bus-42", draft, "unsubmitted draft text is preserved")

	// 3. Blurred clean input resumes auto-refresh.
	b.Eval(`(() => {
		const el = document.getElementById("alerts-q");
		el.value = "";
		el.blur();
		window.reloadChecks[0]();
		return true;
	})()`, nil)
	require.Eventually(t, func() bool { return asked.Load() > before }, 10*time.Second, 50*time.Millisecond,
		"clean, blurred search input resumes auto-refresh")
	b.Until("the page has reloaded", `document.readyState === "complete" && !window.loadedBefore`)
}

// TestAlertsPage_AutoRefreshesWithALineBreakInTheSearch: a browser takes line
// breaks out of an input's value but not its defaultValue, so a q holding one
// looked like an unsubmitted draft for good, and the page never reloaded.
func TestAlertsPage_AutoRefreshesWithALineBreakInTheSearch(t *testing.T) {
	b := admintest.OpenBrowser(t)
	asked := openAlertsWithTicks(t, b, "/admin/alerts?q=bus%0A42")
	before := asked.Load()

	b.Eval(`window.reloadChecks[0](); true`, nil)

	require.Eventually(t, func() bool { return asked.Load() > before }, 10*time.Second, 50*time.Millisecond,
		"a search nobody is editing does not hold the reload back")
}
