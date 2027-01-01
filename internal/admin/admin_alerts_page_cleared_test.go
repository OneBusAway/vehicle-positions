package admin

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

// fakeClearedAlerts is a ClearedAlertLister that returns alerts as they are
// and records what it was asked for.
type fakeClearedAlerts struct {
	mu      sync.Mutex
	alerts  []alerting.ClearedAlert
	err     error
	kind    string
	routeID string
	q       string
	limit   int
	offset  int
	calls   int
}

func (f *fakeClearedAlerts) ListClearedAlerts(_ context.Context, kind, routeID, q string, limit, offset int) ([]alerting.ClearedAlert, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.kind, f.routeID, f.q, f.limit, f.offset = kind, routeID, q, limit, offset
	return f.alerts, f.err
}

// newClearedAlertsMux serves the admin UI with no open alert and cleared as
// the cleared ones.
func newClearedAlertsMux(t *testing.T, cleared alerting.ClearedAlertLister) *http.ServeMux {
	t.Helper()
	ui := newTestAdminUI(t)
	ui.clearedAlerts = cleared
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	return mux
}

// clearedAt is a cleared alert of kind on vehicleID's trip 7 on route R1,
// raised at raised and lasting lasted.
func clearedAt(kind, vehicleID string, raised time.Time, lasted time.Duration) alerting.ClearedAlert {
	return alerting.ClearedAlert{
		Kind:         kind,
		VehicleID:    vehicleID,
		VehicleLabel: "Bus " + strings.TrimPrefix(vehicleID, "bus-"),
		TripID:       7,
		GtfsTripID:   "T1",
		RouteID:      "R1",
		RaisedAt:     raised,
		ClearedAt:    raised.Add(lasted),
	}
}

// clearedRowPattern matches a cleared alert's row and captures its vehicle
// and kind. The vehicle is the row's link to its trip, as in the other lists.
var clearedRowPattern = regexp.MustCompile(`<td class="c-main strong nowrap" title="([^"]+)"><a class="row-link" href="/admin/trips/\d+">[^<]*</a></td>\s*<td class="c-side"><span class="pill plain">([^<]+)</span>`)

// clearedRows are the cleared alerts' rows on a page, in order: vehicle and
// kind.
func clearedRows(body string) [][2]string {
	var rows [][2]string
	for _, m := range clearedRowPattern.FindAllStringSubmatch(body, -1) {
		rows = append(rows, [2]string{m[1], m[2]})
	}
	return rows
}

func TestAlertsPage_ListsClearedAlerts(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	cleared := &fakeClearedAlerts{alerts: []alerting.ClearedAlert{
		clearedAt(alerting.AlertOffRoute, "bus-12", today.Add(9*time.Hour+2*time.Minute), 18*time.Minute),
		clearedAt(alerting.AlertNotStarted, "bus-4", today.Add(8*time.Hour+30*time.Minute), 95*time.Minute),
	}}
	mux := newClearedAlertsMux(t, cleared)

	body := getAdminPage(t, mux, "/admin/alerts")

	assert.Equal(t, "", cleared.kind, "every kind")
	assert.Equal(t, adminPageSize+1, cleared.limit, "one row past the page, to know there is a next")
	assert.Equal(t, 0, cleared.offset)
	assert.Contains(t, body, `<section class="card" id="cleared"`)
	assert.Contains(t, body, "Newest first. Times are UTC time.")
	assert.Equal(t, [][2]string{{"bus-12", "Off route"}, {"bus-4", "Not started"}}, clearedRows(body), "in the store's order")
	assert.Contains(t, body, `<a class="row-link" href="/admin/trips/7">Bus 12</a></td>`)
	assert.Contains(t, body, `<span class="route">R1</span>`)
	assert.Contains(t, body, "trip T1")
	assert.Contains(t, body, `data-label="Raised">09:02<span class="sub">`+today.Format("2 Jan")+`</span>`)
	assert.Contains(t, body, `data-label="Cleared">09:20</td>`)
	assert.Contains(t, body, `data-label="Lasted">18 min</td>`)
	assert.Contains(t, body, `data-label="Lasted">1 h 35 min</td>`)
	assert.Contains(t, body, `href="/admin/trips/7" aria-label="Open trip 7"`)
	assert.Contains(t, body, `<a class="chip" href="/admin/alerts#cleared" aria-current="true">All</a>`)
	assert.Contains(t, body, `<a class="chip" href="/admin/alerts?kind=off_route#cleared">Off route</a>`)
	assert.Contains(t, body, "2 cleared alerts shown, page 1")
	assert.NotContains(t, body, "Next")
	assert.NotContains(t, body, `data-kind="off_route"`, "the open alerts' chips must not hide cleared rows")
}

func TestAlertsPage_ClearedOfOneKind(t *testing.T) {
	cleared := &fakeClearedAlerts{}
	mux := newClearedAlertsMux(t, cleared)

	body := getAdminPage(t, mux, "/admin/alerts?kind=off_route")

	assert.Equal(t, alerting.AlertOffRoute, cleared.kind)
	assert.Contains(t, body, `<a class="chip" href="/admin/alerts?kind=off_route#cleared" aria-current="true">Off route</a>`)
	assert.Contains(t, body, `<a class="chip" href="/admin/alerts#cleared">All</a>`)
	assert.Contains(t, body, "No cleared alerts here")
}

func TestAlertsPage_ClearedPages(t *testing.T) {
	alerts := make([]alerting.ClearedAlert, adminPageSize+1)
	for i := range alerts {
		alerts[i] = clearedAt(alerting.AlertQuiet, "bus-7", alertingtest.AlertT0, time.Minute)
	}
	cleared := &fakeClearedAlerts{alerts: alerts}
	mux := newClearedAlertsMux(t, cleared)

	body := getAdminPage(t, mux, "/admin/alerts?kind=quiet&page=2")

	assert.Equal(t, alerting.AlertQuiet, cleared.kind)
	assert.Equal(t, adminPageSize, cleared.offset)
	assert.Len(t, clearedRows(body), adminPageSize, "the row past the page only says there is a next")
	assert.Contains(t, body, "50 cleared alerts shown, page 2")
	assert.Contains(t, body, `href="/admin/alerts?kind=quiet#cleared">`, "back to page 1, the filter kept")
	assert.Contains(t, body, `href="/admin/alerts?kind=quiet&amp;page=3#cleared">Next`)
}

func TestAlertsPage_NoClearedAlert(t *testing.T) {
	mux := newClearedAlertsMux(t, &fakeClearedAlerts{})

	body := getAdminPage(t, mux, "/admin/alerts")

	assert.Contains(t, body, "No alert has cleared yet")
	assert.NotContains(t, body, "cleared alerts shown")
}

func TestAlertsPage_UnknownKind(t *testing.T) {
	cleared := &fakeClearedAlerts{}
	mux := newClearedAlertsMux(t, cleared)

	w := requestAdminPage(t, mux, "/admin/alerts?kind=late")

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "kind must be quiet, not_moving, off_route, not_started or bunched")
	assert.Zero(t, cleared.limit, "nothing is read for a kind there is not")
}

func TestAlertsPage_ClearedListError(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	mux := newClearedAlertsMux(t, &fakeClearedAlerts{err: errors.New("database down")})

	w := requestAdminPage(t, mux, "/admin/alerts")

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "30; url=/admin/alerts", w.Header().Get("Refresh"), "a page left open keeps reloading through the outage")
}

func TestClearedAlertsURL(t *testing.T) {
	assert.Equal(t, "/admin/alerts#cleared", clearedAlertsURL("", "", "", 1))
	assert.Equal(t, "/admin/alerts#cleared", clearedAlertsURL("", "", "", 0), "page 0 is page 1")
	assert.Equal(t, "/admin/alerts?page=2#cleared", clearedAlertsURL("", "", "", 2))
	assert.Equal(t, "/admin/alerts?kind=not_moving&page=3#cleared", clearedAlertsURL(alerting.AlertNotMoving, "", "", 3))
	assert.Equal(t, "/admin/alerts?kind=quiet&page=2&q=bus+7#cleared", clearedAlertsURL(alerting.AlertQuiet, "", "bus 7", 2))
	assert.Equal(t, "/admin/alerts?q=R1#cleared", clearedAlertsURL("", "", "R1", 1))
	assert.Equal(t, "/admin/alerts?kind=quiet&route_id=R1#cleared", clearedAlertsURL(alerting.AlertQuiet, "R1", "", 1))
}

func TestAlertsPage_SearchOpenAlerts(t *testing.T) {
	now := time.Now()
	ix := reportingtest.ReportFixtureIndex(t)
	start := now.Add(-time.Hour)
	trips := &apitest.FakeTripLister{}
	w := alerting.NewAlertWatcher(trips, alertingtest.Settings)
	w.SetWatchingSince(start)
	alertingtest.ReportAt(w, "bus-quiet", alertingtest.AlertStop, now.Add(-5*time.Minute))
	alertingtest.ReportEvery(w, "bus-still", alertingtest.AlertStop, now.Add(-12*time.Minute), now, 5*time.Second)

	quiet := alertingtest.AlertTrip("bus-quiet", start)
	quiet.ID = 101
	quiet.VehicleLabel = "Harbor Express"
	quiet.RouteID = "R1" // fixture: Name "1", LongName "Straight"
	quiet.GtfsTripID = "T1"
	still := alertingtest.AlertTrip("bus-still", start)
	still.ID = 202
	still.VehicleLabel = "Meadow Flyer"
	still.RouteID = "R2"
	still.GtfsTripID = "T2"
	trips.Trips = []model.TripSummary{quiet, still}

	ui := newTestAdminUI(t)
	ui.alerts = w
	ui.reports = reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return ix }, reportertest.Settings)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	// Each supported open-alert field matches case-insensitively and ignores outer whitespace.
	for _, tc := range []struct {
		name      string
		query     string
		wantShown string
		wantGone  string
	}{
		{"vehicle ID", "  BUS-QUIET ", "Harbor Express", "Meadow Flyer"},
		{"vehicle label", "harbor", "Harbor Express", "Meadow Flyer"},
		{"trip ID", "101", "Harbor Express", "Meadow Flyer"},
		{"GTFS trip ID", "t1", "Harbor Express", "Meadow Flyer"},
		{"route ID", "r1", "Harbor Express", "Meadow Flyer"},
		{"route long name", "straight", "Harbor Express", "Meadow Flyer"},
		{"other trip by label", "meadow", "Meadow Flyer", "Harbor Express"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := getAdminPage(t, mux, "/admin/alerts?q="+strings.ReplaceAll(tc.query, " ", "%20"))
			assert.Contains(t, body, tc.wantShown)
			assert.NotContains(t, body, tc.wantGone)
			assert.Contains(t, body, `<h2 class="h1">2 alerts are open</h2>`, "headline still reports total open alerts")
			badge := alertBadge.FindStringSubmatch(body)
			require.NotNil(t, badge)
			assert.Equal(t, "2", badge[1], "sidebar badge still reports total open alerts")
		})
	}

	t.Run("no match empty state and clear link", func(t *testing.T) {
		body := getAdminPage(t, mux, "/admin/alerts?q=nonexistent")
		assert.Contains(t, body, `No open alerts match "nonexistent"`)
		assert.Contains(t, body, `No cleared alerts match "nonexistent"`)
		assert.Contains(t, body, `href="/admin/alerts">Clear search</a>`)
		assert.NotContains(t, body, "All clear")
	})
}

func TestAlertsPage_SearchPreservedInLinksAndReload(t *testing.T) {
	alerts := make([]alerting.ClearedAlert, adminPageSize+1)
	for i := range alerts {
		alerts[i] = clearedAt(alerting.AlertQuiet, "bus-7", alertingtest.AlertT0, time.Minute)
	}
	cleared := &fakeClearedAlerts{alerts: alerts}
	mux := newClearedAlertsMux(t, cleared)

	body := getAdminPage(t, mux, "/admin/alerts?kind=quiet&page=2&q=%20bus+7%20")

	assert.Equal(t, alerting.AlertQuiet, cleared.kind)
	assert.Equal(t, "bus 7", cleared.q, "q is trimmed before calling the store")
	assert.Contains(t, body, `id="alerts-q" type="search" name="q"`)
	assert.Contains(t, body, `value="bus 7"`)
	assert.Contains(t, body, `<input type="hidden" name="kind" value="quiet">`)
	assert.Contains(t, body, `href="/admin/alerts?kind=quiet">Clear search</a>`)
	assert.Contains(t, body, `href="/admin/alerts?q=bus&#43;7#cleared">All</a>`)
	assert.Contains(t, body, `href="/admin/alerts?kind=quiet&amp;q=bus&#43;7#cleared" aria-current="true">Gone quiet</a>`)
	assert.Contains(t, body, `href="/admin/alerts?kind=quiet&amp;q=bus&#43;7#cleared">`, "prev preserves kind and q")
	assert.Contains(t, body, `href="/admin/alerts?kind=quiet&amp;page=3&amp;q=bus&#43;7#cleared">Next`)
	assert.Contains(t, body, `<noscript><meta http-equiv="refresh" content="30; url=/admin/alerts?kind=quiet&amp;page=2&amp;q=&#43;bus&#43;7&#43;"></noscript>`)
}

func TestAlertsPage_ClearedOnOneRoute(t *testing.T) {
	alerts := make([]alerting.ClearedAlert, adminPageSize+1)
	for i := range alerts {
		alerts[i] = clearedAt(alerting.AlertQuiet, "bus-7", alertingtest.AlertT0, time.Minute)
	}
	cleared := &fakeClearedAlerts{alerts: alerts}
	mux := newClearedAlertsMux(t, cleared)

	body := getAdminPage(t, mux, "/admin/alerts?kind=quiet&page=2&q=bus&route_id=R1")

	assert.Equal(t, "R1", cleared.routeID)
	assert.Equal(t, "bus", cleared.q)
	assert.Contains(t, body, `Cleared on route <span class="route">R1</span>`)
	assert.Contains(t, body, `<input type="hidden" name="route_id" value="R1">`, "a search keeps the route")
	assert.Contains(t, body, `href="/admin/alerts?kind=quiet&amp;route_id=R1">Clear search</a>`)
	assert.Contains(t, body, `href="/admin/alerts?q=bus&amp;route_id=R1#cleared">All</a>`)
	assert.Contains(t, body, `href="/admin/alerts?kind=off_route&amp;q=bus&amp;route_id=R1#cleared">Off route</a>`)
	assert.Contains(t, body, `href="/admin/alerts?kind=quiet&amp;page=3&amp;q=bus&amp;route_id=R1#cleared">Next`)
	assert.Contains(t, body, `href="/admin/alerts?kind=quiet&amp;q=bus#cleared">All routes</a>`)

	body = getAdminPage(t, mux, "/admin/alerts")
	assert.Empty(t, cleared.routeID)
	assert.NotContains(t, body, "All routes")

	cleared.alerts = nil
	body = getAdminPage(t, mux, "/admin/alerts?route_id=R1")
	assert.Contains(t, body, "No cleared alerts here")

	w := requestAdminPage(t, mux, "/admin/alerts?route_id="+strings.Repeat("a", 256))
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestAlertsPage_SearchDropsLineBreaks(t *testing.T) {
	cleared := &fakeClearedAlerts{}
	mux := newClearedAlertsMux(t, cleared)

	body := getAdminPage(t, mux, "/admin/alerts?q=%0Abus%0D%0A42%0A")

	assert.Equal(t, "bus42", cleared.q, "the search is the one the box shows")
	assert.Contains(t, body, `value="bus42"`)
}

func TestAlertsPage_ClearedRouteNameNotSearched(t *testing.T) {
	store := storetest.New(t)
	trip := storetest.StartAlertTrip(t, store)
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	id, err := store.RaiseAlert(context.Background(), alertingtest.Alert(alerting.AlertQuiet, at, trip, at))
	require.NoError(t, err)
	require.NoError(t, store.ClearAlert(context.Background(), id, at.Add(5*time.Minute)))

	ix := reportingtest.ReportFixtureIndex(t)
	ui := newTestAdminUI(t)
	ui.clearedAlerts = store
	ui.reports = reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return ix }, reportertest.Settings)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	// R1's displayed route long name in the fixture is "Straight".
	byRouteID := getAdminPage(t, mux, "/admin/alerts?q=R1")
	assert.Equal(t, [][2]string{{"bus-trip-1", "Gone quiet"}}, clearedRows(byRouteID))

	byTripID := getAdminPage(t, mux, "/admin/alerts?q="+strconv.FormatInt(trip.ID, 10))
	assert.Equal(t, [][2]string{{"bus-trip-1", "Gone quiet"}}, clearedRows(byTripID))

	byRouteName := getAdminPage(t, mux, "/admin/alerts?q=Straight")
	assert.Empty(t, clearedRows(byRouteName), "cleared-alert search must not match live route name")
	assert.Contains(t, byRouteName, `No cleared alerts match "Straight"`)
}

func TestAlertsPage_QueryTooLong(t *testing.T) {
	cleared := &fakeClearedAlerts{}
	mux := newClearedAlertsMux(t, cleared)

	w := requestAdminPage(t, mux, "/admin/alerts?q="+strings.Repeat("a", 257))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Zero(t, cleared.limit)
}

func TestNewClearedAlertRow_VehicleWithNoLabel(t *testing.T) {
	a := clearedAt(alerting.AlertQuiet, "bus-7", alertingtest.AlertT0, 3*time.Minute)
	a.VehicleLabel = ""

	row := newClearedAlertRow(a, nil, time.UTC, alertingtest.AlertT0)

	assert.Equal(t, "bus-7", row.VehicleLabel, "the id stands in for a vehicle with no label")
	assert.Equal(t, "Gone quiet", row.Title)
	assert.Equal(t, "3 min", row.Lasted)
}

func TestAlertsPage_ClearedFromTheStore(t *testing.T) {
	store := storetest.New(t)
	trip := storetest.StartAlertTrip(t, store)
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	for i, kind := range []string{alerting.AlertQuiet, alerting.AlertOffRoute, alerting.AlertNotMoving, alerting.AlertQuiet} {
		a := alertingtest.Alert(kind, at.Add(time.Duration(i)*time.Minute), trip, at)
		id, err := store.RaiseAlert(context.Background(), a)
		require.NoError(t, err)
		require.NoError(t, store.ClearAlert(context.Background(), id, at.Add(time.Duration(10+i)*time.Minute)))
	}
	ui := newTestAdminUI(t)
	ui.clearedAlerts = store
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	all := clearedRows(getAdminPage(t, mux, "/admin/alerts"))
	quiet := clearedRows(getAdminPage(t, mux, "/admin/alerts?kind=quiet"))

	assert.Equal(t, [][2]string{{"bus-trip-1", "Gone quiet"}, {"bus-trip-1", "Not moving"}, {"bus-trip-1", "Off route"}, {"bus-trip-1", "Gone quiet"}}, all, "newest cleared first")
	assert.Equal(t, [][2]string{{"bus-trip-1", "Gone quiet"}, {"bus-trip-1", "Gone quiet"}}, quiet)
}
