package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHeadScript_ASamePageChangeLeavesNoUncaughtError: a form that returns
// to its own page, or a page that refreshes itself, comes back to the same
// page, so the head script skips the page change. Skipping one rejects the
// change's ready promise, and a rejection nothing catches is an error in the
// console of every such page.
//
// It runs only with VP_BROWSER_TESTS=1 (see admintest.OpenBrowser).
func TestHeadScript_ASamePageChangeLeavesNoUncaughtError(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ui, mux := newOverviewMux(t, 14, 5)
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	site := httptest.NewServer(mux)
	defer site.Close()

	// Runs before the page's own scripts on every page this tab opens. It
	// keeps the change it is shown with, but waits only on finished, so it
	// catches nothing for the head script.
	b.Open(site, "/admin/more", `
		window.uncaught = [];
		addEventListener("unhandledrejection", (e) => window.uncaught.push(String(e.reason)));
		addEventListener("pagereveal", (e) => { window.change = e.viewTransition; });`)
	b.Eval(`(() => { window.leftBehind = true; setTimeout(() => location.assign(location.href)); return true; })()`, nil)
	b.Until("the page has come back to itself", `!window.leftBehind && document.readyState === "complete"`)

	var got struct {
		Changed  bool     `json:"changed"`
		Uncaught []string `json:"uncaught"`
	}
	b.Eval(`(async () => {
		const changed = !!window.change;
		if (changed) await window.change.finished;
		await new Promise((done) => setTimeout(done, 100));
		return { changed, uncaught: window.uncaught };
	})()`, &got)
	require.True(t, got.Changed, "the browser offered a page change to skip")
	assert.Empty(t, got.Uncaught)
}
