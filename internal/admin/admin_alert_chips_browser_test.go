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
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// TestAlertsPage_AChipPickedOnceStaysLeft: the Alerts page reloads itself
// every 30 seconds and keeps the chip picked for the tab. When the picked
// kind has no open alert left, the page goes back to All; a later alert of
// that kind must not pick its chip again by itself and hide every other alert.
func TestAlertsPage_AChipPickedOnceStaysLeft(t *testing.T) {
	b := admintest.OpenBrowser(t)
	now := time.Now()
	// Both: a vehicle gone quiet and one not moving. Quiet only: the not
	// moving one has cleared.
	quietOnly := func() *alerting.AlertWatcher {
		trips := &apitest.FakeTripLister{}
		w := alerting.NewAlertWatcher(trips, alertingtest.Settings)
		w.SetWatchingSince(now.Add(-time.Hour))
		alertingtest.ReportAt(w, "bus-quiet", alertingtest.AlertStop, now.Add(-5*time.Minute))
		trips.Trips = []model.TripSummary{alertingtest.AlertTrip("bus-quiet", now.Add(-time.Hour))}
		return w
	}
	pages := map[bool]http.Handler{}
	for both, alerts := range map[bool]*alerting.AlertWatcher{true: twoAlerts(now), false: quietOnly()} {
		ui := newTestAdminUI(t)
		ui.alerts = alerts
		mux := http.NewServeMux()
		mux.Handle("GET /static/", http.StripPrefix(staticPrefix, ui.static))
		RegisterAdminUI(mux, ui)
		pages[both] = mux
	}
	var both atomic.Bool
	both.Store(true)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { pages[both.Load()].ServeHTTP(w, r) }))
	defer site.Close()

	type view struct {
		Pressed string
		Shown   []string
	}
	look := func(what string) view {
		var v view
		b.Until(what, `document.readyState === "complete" && document.querySelector('[data-filter][aria-pressed="true"]')`)
		b.Eval(`({ Pressed: document.querySelector('[data-filter][aria-pressed="true"]').dataset.filter,
			Shown: [...document.querySelectorAll("article.alert-row")].filter((a) => !a.hidden).map((a) => a.dataset.kind).sort() })`, &v)
		return v
	}
	// What the page does every 30 seconds, done now.
	reload := func() {
		b.Eval(`window.before = true; location.reload()`, nil)
		b.Until("the page has reloaded", `!window.before`)
	}

	b.Open(site, "/admin/alerts", "")
	b.Eval(`document.querySelector('[data-filter="not_moving"]').click()`, nil)
	require.Equal(t, view{Pressed: "not_moving", Shown: []string{"not_moving"}}, look("Not moving is picked"))

	both.Store(false)
	reload()
	require.Equal(t, view{Pressed: "all", Shown: []string{"quiet"}}, look("the page with Not moving cleared"), "with no alert of its kind open, the page goes back to All")

	both.Store(true)
	reload()
	assert.Equal(t, view{Pressed: "all", Shown: []string{"not_moving", "quiet"}}, look("the page with a Not moving alert again"), "All stays picked and shows every alert")
}
