package app

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// searchTripStore is a store with two trips for the search box to find: one
// on a vehicle saved with no label, one on a vehicle with a label.
type searchTripStore struct{ admintest.NoopStore }

func (*searchTripStore) ListTrips(_ context.Context, _ model.TripFilter) ([]model.TripSummary, error) {
	start := time.Now().Add(-20 * time.Minute)
	return []model.TripSummary{
		{ID: 41, VehicleID: "bus-9", GtfsTripID: "t-41", StartTime: start, Status: "active"},
		{ID: 42, VehicleID: "bus-10", VehicleLabel: "Bus Ten", GtfsTripID: "t-42", StartTime: start, Status: "completed"},
	}, nil
}

// searchResult is one result of the search box, as the page shows it.
type searchResult struct {
	Text string `json:"text"`
	Sub  string `json:"sub"`
	Href string `json:"href"`
}

// TestSearch_InABrowser: the search box finds trips as a term is typed, and
// names each by its vehicle. A vehicle saved without a label goes by its id,
// as it does on the rest of the site, not by an empty name (#829).
//
// It runs only with VP_BROWSER_TESTS=1 (see admintest.OpenBrowser).
func TestSearch_InABrowser(t *testing.T) {
	b := admintest.OpenBrowser(t)
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	limiter := auth.NewLoginRateLimiter()
	t.Cleanup(limiter.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(&searchTripStore{}, tracker, nil, limiter, limiter, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, &api.DriverAppConfig{},
		alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)
	site := httptest.NewServer(h)
	defer site.Close()

	b.Open(site, "/admin/trips", "")
	b.Until("the page has its search box", `document.querySelector("[data-palette-open]") && document.querySelector("#palette-q")`)
	// Typed as a person types: the box asks the server a moment after the
	// last key.
	b.Eval(`(() => {
		document.querySelector("[data-palette-open]").click();
		const q = document.querySelector("#palette-q");
		q.value = "t-4";
		q.dispatchEvent(new Event("input", { bubbles: true }));
	})()`, nil)
	b.Until("the trips are found", `document.querySelectorAll('#palette-list a[href^="/admin/trips/"]').length === 2`)

	var results []searchResult
	b.Eval(`[...document.querySelectorAll('#palette-list a[href^="/admin/trips/"]')].map((a) => {
		const sub = a.querySelector(".sub");
		return { text: a.textContent.slice(0, a.textContent.length - sub.textContent.length), sub: sub.textContent, href: a.getAttribute("href") };
	})`, &results)
	assert.Equal(t, []searchResult{
		{Text: "Trip 41, t-41", Sub: "bus-9, running", Href: "/admin/trips/41"},
		{Text: "Trip 42, t-42", Sub: "Bus Ten, ended", Href: "/admin/trips/42"},
	}, results)
}
