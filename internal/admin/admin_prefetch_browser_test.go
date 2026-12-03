package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// changingFleet is a store of vehicles that a save, a create or a deactivate
// changes, as the real one does.
type changingFleet struct {
	admintest.NoopStore
	mu  sync.Mutex
	all []store.VehicleResponse
}

func (s *changingFleet) GetVehicle(_ context.Context, id string) (*store.VehicleResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.all {
		if v.ID == id {
			return &v, nil
		}
	}
	return nil, nil
}

func (s *changingFleet) UpdateVehicleInfo(_ context.Context, id, label, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.all {
		if s.all[i].ID == id {
			s.all[i].Label = label
		}
	}
	return nil
}

func (s *changingFleet) SetVehicleActive(_ context.Context, id string, active bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.all {
		if s.all[i].ID == id {
			s.all[i].Active = active
		}
	}
	return nil
}

func (s *changingFleet) ListVehiclesPage(_ context.Context, f store.VehicleFilter) ([]store.VehicleResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.VehicleResponse, 0, len(s.all))
	for _, v := range s.all {
		if v.Active || f.IncludeInactive {
			out = append(out, v)
		}
	}
	return out, nil
}

// pageRequests keeps the method, address and Sec-Purpose of each request for
// a page of the admin, in order.
type pageRequests struct {
	mu   sync.Mutex
	seen []string
}

func (l *pageRequests) has(request string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Contains(l.seen, request)
}

func (l *pageRequests) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.seen, ", ")
}

// TestShell_AChangeEndsOnAFreshList: the browser fetches a page of the admin
// ahead while the pointer rests on its link (app.js). A form that changes
// something often ends on the list a link beside its button goes to, Cancel
// or the menu's own item, and the page it ends on has to be one fetched after
// the change: with the change on it, and the message that says it was made.
func TestShell_AChangeEndsOnAFreshList(t *testing.T) {
	cases := []struct {
		name string
		// page is where the change is made, and link the link to the list the
		// pointer rests on there first.
		page, link string
		// change makes the change, in the page.
		change     string
		rows       []string
		toast      string
		viaConfirm bool
	}{
		{
			name: "Save changes, after the pointer rested on Cancel",
			page: "/admin/vehicles/v-1/edit", link: `.form-actions a[href="/admin/vehicles"]`,
			change: `document.querySelector("#label").value = "New label"; document.querySelector(".form-actions [type=submit]").click()`,
			rows:   []string{"New label"}, toast: "Vehicle updated.",
		},
		{
			// A confirm dialog's OK sends the form itself, with no submit event.
			name: "Deactivate on the list, after the pointer rested on its menu item",
			page: "/admin/vehicles", link: `.rail a[href="/admin/vehicles"]`,
			change: `document.querySelector('form[action$="/deactivate"] button').click()`,
			rows:   []string{}, toast: "Vehicle deactivated.",
			viaConfirm: true,
		},
	}
	b := admintest.OpenBrowser(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := b.In(t)
			fleet := &changingFleet{all: []store.VehicleResponse{{ID: "v-1", Label: "Old label", Active: true}}}
			ui := newTestAdminUI(t)
			ui.vehicles, ui.vehicleEditor, ui.vehiclePager = fleet, fleet, fleet
			requests := &pageRequests{}
			mux := http.NewServeMux()
			mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
			RegisterAdminUI(mux, ui)
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/admin") {
					requests.mu.Lock()
					requests.seen = append(requests.seen, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Sec-Purpose")))
					requests.mu.Unlock()
				}
				mux.ServeHTTP(w, r)
			}))
			defer site.Close()

			b.Open(site, tc.page, "")
			var at struct{ X, Y float64 }
			b.Eval(`(() => { const r = document.querySelector(`+admintest.JSString(tc.link)+`).getBoundingClientRect(); return { X: r.x + r.width / 2, Y: r.y + r.height / 2 }; })()`, &at)
			b.Call("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": at.X, "y": at.Y}, nil)
			require.Eventually(t, func() bool { return requests.has("GET /admin/vehicles prefetch") }, 5*time.Second, 20*time.Millisecond,
				"the browser never fetched the list ahead, so this test shows nothing: %s", requests)

			b.Eval(`window.before = true; `+tc.change, nil)
			if tc.viaConfirm {
				b.Until("the dialog is open", `document.querySelector("dialog.dialog[open]")`)
				b.Eval(`document.querySelector("dialog.dialog [data-yes]").click()`, nil)
			}
			b.Until("the list has come", `!window.before && location.pathname === "/admin/vehicles" && document.readyState === "complete"`)
			var shown struct {
				Rows  []string
				Toast string
			}
			b.Eval(`({ Rows: [...document.querySelectorAll("tbody .row-link")].map((a) => a.textContent),
				Toast: (document.querySelector("[data-toast] span") || {}).textContent || "" })`, &shown)
			assert.Equal(t, tc.rows, shown.Rows, "the list shows the change; requests: %s", requests)
			assert.Equal(t, tc.toast, shown.Toast, "and says it was made")
		})
	}
}
