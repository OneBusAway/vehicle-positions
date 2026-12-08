package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
)

// TestPrint_InABrowser_OnlySetupSheetsPrintOnA5: Driver setup prints its
// sheet alone on A5. Any other admin page prints on the printer's paper, A4
// here, with its heading.
func TestPrint_InABrowser_OnlySetupSheetsPrintOnA5(t *testing.T) {
	b := admintest.OpenBrowser(t)
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	mux.Handle("GET /static/", ui.Static())
	RegisterAdminUI(mux, ui)
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)

	for _, page := range []struct {
		path, paper, heading string
	}{
		{"/admin/driver-setup", "148x210", "none"},
		{"/admin/vehicles", "210x297", "block"},
	} {
		b.Open(site, page.path, "")
		b.Eval(`document.fonts.ready.then(() => true)`, nil)
		assert.Equal(t, []string{page.paper}, b.PrintedPages(210/25.4, 297/25.4), page.path)
		b.Call("Emulation.setEmulatedMedia", map[string]any{"media": "print"}, nil)
		var heading string
		b.Eval(`getComputedStyle(document.querySelector("h2.h1")).display`, &heading)
		b.Call("Emulation.setEmulatedMedia", map[string]any{"media": ""}, nil)
		assert.Equal(t, page.heading, heading, page.path)
	}
}
