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
