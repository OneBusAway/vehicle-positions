package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
)

// TestUsersPage_InABrowser_RowActionsStayOnScreen: on a laptop the accounts
// table fits its card, so Deactivate is not left out of sight to the side.
func TestUsersPage_InABrowser_RowActionsStayOnScreen(t *testing.T) {
	b := admintest.OpenBrowser(t)
	users := seedUsers(2)
	seen := time.Date(2026, 11, 19, 7, 5, 0, 0, time.UTC)
	for i := range users {
		users[i].Role, users[i].Active, users[i].LastSeenAt = "driver", true, &seen
		users[i].Email = "a-driver-with-a-very-long-address@transit.example.org"
	}
	ui := newTestAdminUI(t)
	wireFakeUserStore(ui, newFakeUserStore(users...), newFakeAssignmentStore())
	mux := http.NewServeMux()
	mux.Handle("GET /static/", ui.Static())
	RegisterAdminUI(mux, ui)
	site := httptest.NewServer(mux)
	t.Cleanup(site.Close)
	b.Open(site, "/admin/users", "")

	for _, width := range []int{900, 1024, 1200, 1280, 1366, 1440} {
		b.Call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 768, "deviceScaleFactor": 1, "mobile": false}, nil)
		b.Eval(`document.fonts.ready.then(() => true)`, nil)
		var over int
		b.Eval(`(() => { const w = document.querySelector(".table-wrap"); return w.scrollWidth - w.clientWidth })()`, &over)
		assert.Zero(t, over, "table wider than its card at %dpx", width)
	}
}
