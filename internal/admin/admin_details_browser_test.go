package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestShell_ATableOpenedStaysOpenAcrossTheReload: Feed health reloads itself
// every minute and Alerts every 30 seconds. A table someone opened there, to
// find when a problem started, has to be open again after the reload, and one
// they shut has to stay shut.
func TestShell_ATableOpenedStaysOpenAcrossTheReload(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ui, mux := newOverviewMux(t, 14, 5)
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	site := httptest.NewServer(mux)
	defer site.Close()

	for _, tc := range []struct{ page, summary string }{
		{"/admin/health", "Show the last hour minute by minute"},
		{"/admin/alerts", "What raises an alert"},
	} {
		t.Run(tc.page, func(t *testing.T) {
			b := b.In(t)
			details := `[...document.querySelectorAll("details")].find((d) => d.querySelector("summary").textContent.trim() === ` + admintest.JSString(tc.summary) + `)`
			isOpen := func() bool {
				var open bool
				b.Eval(details+`.open`, &open)
				return open
			}
			// What the page does every 30 or 60 seconds, done now.
			reload := func() {
				b.Eval(`window.before = true; location.reload()`, nil)
				b.Until("the page has reloaded", `!window.before && document.readyState === "complete"`)
			}

			b.Open(site, tc.page, "")
			require.False(t, isOpen(), "the table starts shut")
			b.Eval(details+`.querySelector("summary").click()`, nil)
			require.True(t, isOpen())
			reload()
			assert.True(t, isOpen(), "the table opened before the reload is open after it")

			b.Eval(details+`.querySelector("summary").click()`, nil)
			require.False(t, isOpen())
			reload()
			assert.False(t, isOpen(), "and one shut before it stays shut")
		})
	}
}
