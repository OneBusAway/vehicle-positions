package admin

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// TestListPages_ARefusedFilterKeepsThePage checks a filter a list refuses
// leaves the admin on the page, with the menu, what they typed and the error,
// without querying the list or saying it is empty.
func TestListPages_ARefusedFilterKeepsThePage(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	ui := newTestAdminUI(t)
	ui.SetNotices(notices.NewBoard(nil, func() *rider.Index { return ix }))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	long := strings.Repeat("a", httpx.MaxFieldLength+1)
	longRoute := strings.Repeat("a", model.MaxTripFieldLength+1)
	const (
		tooLong = "Search must be at most 255 characters"
		invalid = ` aria-invalid="true" aria-describedby="filter-error"`
	)
	tests := []struct {
		name string
		path string
		want string
		// kept is the fields as the page shows them again.
		kept []string
		// empty is what the page says of a list with nothing in it.
		empty string
	}{
		{"vehicles search", "/admin/vehicles?agency_tag=north&q=" + long, tooLong,
			[]string{`value="` + long + `" aria-label="Search vehicles"` + invalid, `name="agency_tag" placeholder="Agency tag" value="north"`}, "No vehicle matches"},
		{"users search", "/admin/users?role=driver&q=" + long, tooLong,
			[]string{`value="` + long + `" aria-label="Search users"` + invalid, `name="role" value="driver"`}, "No account matches"},
		{"trips search", "/admin/trips?status=active&q=" + long, tooLong,
			[]string{`value="` + long + `" aria-label="Search trips"` + invalid, `name="status" value="active"`}, "Nothing fits"},
		{"trips route", "/admin/trips?route_id=" + longRoute, fmt.Sprintf("Route ID must be at most %d characters", model.MaxTripFieldLength),
			[]string{`value="` + longRoute + `" aria-label="Route ID"` + invalid}, "No trip matches"},
		{"trips dates", "/admin/trips?q=dana&from=2026-12-30&through=2026-12-01", "Through must be on or after From",
			[]string{`value="dana" aria-label="Search trips" style=`, `name="from" type="date" value="2026-12-30">`, `name="through" type="date" value="2026-12-01"` + invalid}, "Nothing fits"},
		{"audit actor with date", "/admin/audit?actor=abc&from=2026-01-01", "actor must be a user id",
			[]string{`name="from" value="2026-01-01">`, `name="through" value="">`}, "No entries match"},
		{"audit dates", "/admin/audit?type=vehicle&from=2026-12-30&through=2026-12-01", "from must be on or before through",
			[]string{`name="type" value="vehicle"`, `name="from" value="2026-12-30">`, `name="through" value="2026-12-01"` + invalid}, "No entries match"},
		{"audit invalid from", "/admin/audit?from=12026-01-01&through=2026-01-10", "from must be a date in YYYY-MM-DD form",
			[]string{`name="from" value="12026-01-01"` + invalid, `name="through" value="2026-01-10">`}, "No entries match"},
		{"audit invalid through", "/admin/audit?from=2026-01-01&through=bad", "through must be a date in YYYY-MM-DD form",
			[]string{`name="from" value="2026-01-01">`, `name="through" value="bad"` + invalid}, "No entries match"},
		{"notices search", "/admin/notices?q=" + long, tooLong,
			[]string{`value="` + long + `" placeholder="Search title or description"` + invalid}, "No ended notices match"},
		{"alerts search", "/admin/alerts?kind=quiet&q=" + long, tooLong,
			[]string{`name="kind" value="quiet"`, `value="` + long + `"` + invalid}, "alerts match"},
		{"rider route", "/admin/rider?status=ended&end_reason=arrived&route_id=" + long, "Route ID must be at most 255 characters",
			[]string{`name="status" value="ended"`, `value="` + long + `" placeholder="Route ID"` + invalid, `<option value="arrived" selected>`}, "No rides match"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vehicles := newFakeVehicleStore(seedVehicles(3)...)
			users := newFakeUserStore(seedUsers(3)...)
			trips := &apitest.FakeTripLister{}
			log := &apitest.FakeAuditLog{}
			cleared := &fakeClearedAlerts{}
			ended := &fakeNoticeStore{}
			rides := &recordingRideLister{}
			wireFakeVehicleStore(ui, vehicles)
			wireFakeUserStore(ui, users, newFakeAssignmentStore())
			ui.trips, ui.auditLog = trips, log
			ui.clearedAlerts, ui.noticeStore = cleared, ended
			ui.rider, ui.rides, ui.rideHistory = fakeRiderPageSource{status: enabledRiderStatus()}, rides, rides

			// On a later page, which has a pager even with no rows.
			w := requestAdminPage(t, mux, tt.path+"&page=2")
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Zero(t, vehicles.pageCalls, "ListVehiclesPage")
			assert.Zero(t, users.pageCalls, "ListUsersPage")
			assert.Zero(t, trips.Calls, "ListTrips")
			assert.Empty(t, log.Asked, "ListAuditEntries")
			assert.Zero(t, cleared.calls, "ListClearedAlerts")
			assert.Zero(t, ended.searchCalls, "SearchEndedNotices")
			assert.Empty(t, rides.calls, "ListRides or SearchRideHistory")

			body := w.Body.String()
			assert.Contains(t, body, `href="/admin/trips"`, "the menu is there")
			assert.Equal(t, 1, strings.Count(body, `id="filter-error"`))
			assert.Contains(t, body, "<div>"+tt.want+"</div>")
			for _, kept := range tt.kept {
				assert.Contains(t, body, kept)
			}
			assert.NotContains(t, body, tt.empty)
			assert.NotContains(t, body, "shown, page 2")
			assert.NotContains(t, body, `data-filter="all"`, "no count of open alerts of a kind")
		})
	}
}

func TestClearedAlertsExport_QueryTooLong(t *testing.T) {
	cleared := &fakeClearedAlerts{}
	mux := newClearedAlertsMux(t, cleared)

	w := requestAdminPage(t, mux, "/admin/alerts/cleared.csv?q="+strings.Repeat("a", httpx.MaxFieldLength+1))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Zero(t, cleared.limit)
}
