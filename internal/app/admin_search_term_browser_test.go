package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// termTrips is a store with three trips that its search finds by their GTFS
// trip id or their driver's name, as the real store's does.
type termTrips struct{ noopStore }

func (*termTrips) ListTrips(_ context.Context, f model.TripFilter) ([]model.TripSummary, error) {
	start := time.Now().Add(-20 * time.Minute)
	out := make([]model.TripSummary, 0, 2)
	for _, t := range []model.TripSummary{
		{ID: 41, VehicleID: "v-41", VehicleLabel: "Forty-one", GtfsTripID: "t-41", StartTime: start, Status: "active"},
		{ID: 42, VehicleID: "v-42", VehicleLabel: "Forty-two", GtfsTripID: "t-42", StartTime: start, Status: "active"},
		{ID: 43, VehicleID: "v-43", VehicleLabel: "Forty-three", GtfsTripID: "x-43", StartTime: start, Status: "active"},
	} {
		driver := map[int64]string{43: "Wanjiru Kamau"}[t.ID]
		if strings.Contains(t.GtfsTripID, f.Q) || (driver != "" && strings.Contains(driver, f.Q)) {
			out = append(out, t)
		}
	}
	return out, nil
}

// searchSite is the admin's pages with the lists the search box asks, from
// termTrips. answer stands between the search box and those lists, so a test
// can hold an answer back or refuse it. opened gets the address of each trip's
// page asked for.
func searchSite(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, next http.Handler), opened chan<- string) *httptest.Server {
	t.Helper()
	store := &termTrips{}
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
	registerAdminUI(mux, ui)
	for path, list := range map[string]http.Handler{
		"/api/v1/admin/vehicles": handleListVehicles(store),
		"/api/v1/admin/users":    handleListUsers(store),
		"/api/v1/admin/trips":    handleListTrips(store),
	} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) { answer(w, r, list) })
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/admin/trips/") && r.Header.Get("Sec-Purpose") == "" && opened != nil {
			opened <- r.URL.Path
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(site.Close)
	return site
}

// searchFor opens the search box on a page of the site and types term into it.
func (b *browser) searchFor(term string) {
	b.t.Helper()
	b.eval(`document.querySelector("[data-palette-open]").click()`, nil)
	b.until("the search box is open", `document.querySelector("#palette[open]")`)
	b.call("Input.insertText", map[string]any{"text": term}, nil)
}

// TestSearch_EnterOpensAResultOfTheTermTyped: the search box asks the server
// a moment after the last key, so for a moment it holds what was found for the
// term before. Enter then must not open one of those that the term typed no
// longer matches.
func TestSearch_EnterOpensAResultOfTheTermTyped(t *testing.T) {
	b := openBrowser(t)
	// The answer for the longer term is slow, as on a busy server, so Enter
	// comes before it.
	var mu sync.Mutex
	slow := ""
	opened := make(chan string, 4)
	site := searchSite(t, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		mu.Lock()
		hold := slow != "" && r.URL.Query().Get("q") == slow
		mu.Unlock()
		if hold {
			time.Sleep(2 * time.Second)
		}
		next.ServeHTTP(w, r)
	}, opened)

	b.open(site, "/admin/trips", "")
	b.searchFor("t-4")
	b.until("both trips are found", `document.querySelectorAll('#palette-list a[href^="/admin/trips/4"]').length === 2`)

	mu.Lock()
	slow = "t-42"
	mu.Unlock()
	b.call("Input.insertText", map[string]any{"text": "2"}, nil)
	var listed []string
	b.eval(`[...document.querySelectorAll('#palette-list a[href^="/admin/trips/4"]')].map((a) => a.getAttribute("href"))`, &listed)
	assert.Equal(t, []string{"/admin/trips/42"}, listed, "before the server answers for t-42, only what still matches it is listed")

	for _, typ := range []string{"keyDown", "keyUp"} {
		key := map[string]any{"type": typ, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13}
		if typ == "keyDown" {
			key["text"] = "\r"
		}
		b.call("Input.dispatchKeyEvent", key, nil)
	}
	select {
	case path := <-opened:
		assert.Equal(t, "/admin/trips/42", path, "Enter on t-42 opens trip t-42")
	case <-time.After(5 * time.Second):
		assert.Fail(t, "Enter opened no trip's page")
	}
}

// TestSearch_KeepsATripFoundByWhatItDoesNotShow: the server finds a trip by
// its driver's name, which the search box does not show for it. Once the
// server has answered for the term typed, all it found is listed.
func TestSearch_KeepsATripFoundByWhatItDoesNotShow(t *testing.T) {
	b := openBrowser(t)
	site := searchSite(t, func(w http.ResponseWriter, r *http.Request, next http.Handler) { next.ServeHTTP(w, r) }, nil)

	b.open(site, "/admin/trips", "")
	b.searchFor("Wanjiru")
	b.until("the trip its driver drives is found", `document.querySelector('#palette-list a[href="/admin/trips/43"]')`)
}
