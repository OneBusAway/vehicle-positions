package app

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newViewerTestHandler is the whole server, the JSON API and the admin
// pages, over admintest.ViewerPagesStore, with the GTFS catalog registered.
func newViewerTestHandler(t *testing.T) http.Handler {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	ix, err := rider.LoadIndex(context.Background(), "../rider/testdata/fixture.zip", nil, time.Now())
	require.NoError(t, err)
	catalog := api.NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds())
	catalog.SetClock(func() time.Time { return ridertest.CatalogNow })
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	store := &admintest.ViewerPagesStore{}
	h, err := newHandler(store, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, catalog, nil,
		alerting.NewAlertWatcher(store, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now),
		notices.NewBoard(nil, func() *rider.Index { return ix }))
	require.NoError(t, err)
	return h
}

// routeSamples are the values the route table puts in each wildcard. A
// route with a wildcard not named here fails the test until one is added.
var routeSamples = map[string]string{
	"{id}": "1", "{userID}": "1", "{vehicleID}": "bus-1", "{kind}": "vehicles",
	"{route_id}": "R1", "{trip_id}": "T1", "{$}": "",
}

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

func samplePath(t *testing.T, pattern string) string {
	t.Helper()
	path := wildcard.ReplaceAllStringFunc(pattern, func(w string) string {
		v, ok := routeSamples[w]
		require.Truef(t, ok, "route %s has a wildcard %s with no sample value in routeSamples", pattern, w)
		return v
	})
	// A pattern ending in a slash is a subtree: ask for a page in it that
	// no other route serves.
	if strings.HasSuffix(path, "/") {
		path += "no-such-page"
	}
	return path
}

// publicPages are the admin routes outside requireAdminPage: signing in,
// signing out and the bare /admin redirect must work without a session.
var publicPages = map[string]struct{}{
	"GET /admin": {}, "GET /admin/{$}": {}, "GET /admin/login": {}, "POST /admin/login": {},
	"POST /admin/logout": {}, "GET /static/": {},
}

// viewerStaffRoutes are the routes behind auth.RequireAuth alone, which a viewer
// may use: signing out, and the GTFS catalog the admin's map and search read.
// A new route behind auth.RequireAuth alone fails TestViewer_EveryRoute until it
// is put behind auth.RequireDriverAPI or added here.
var viewerStaffRoutes = map[string]struct{}{
	"POST /api/v1/auth/logout":                 {},
	"GET /api/v1/gtfs/routes":                  {},
	"GET /api/v1/gtfs/routes/{route_id}/trips": {},
	"GET /api/v1/gtfs/trips/{trip_id}":         {},
}

// TestViewer_EveryRoute walks every route the server's source registers and
// sends it through the real handler as a viewer, so a route added later is
// held to the rule without anyone adding it to a table:
//   - behind auth.RequireAdmin, a read answers the viewer exactly as it
//     answers an admin, and every other method is refused with
//     auth.RequireAdmin's 403;
//   - behind auth.RequireDriverAPI, the viewer is refused at the door;
//   - behind auth.RequireAuth alone, only the routes in viewerStaffRoutes, each
//     answering the viewer as it answers an admin;
//   - an admin page answers a viewer's GET as it answers an admin's, and
//     refuses its form post with the page that says why.
func TestViewer_EveryRoute(t *testing.T) {
	h := newViewerTestHandler(t)
	checked := map[string]int{}

	for _, route := range extractRegisteredRoutes(t) {
		_, isUI := htmlUIRoutes[route.String()]
		_, isPublic := publicPages[route.String()]
		read := route.method == http.MethodGet || route.method == http.MethodHead

		var kind string
		switch {
		case route.admin:
			kind = "admin API"
		case route.driverAPI:
			kind = "driver API"
		case route.auth:
			kind = "staff API"
		case isUI && !isPublic:
			kind = "admin page"
		default:
			continue // no staff role reaches it: public, the feed's key, rider or metrics
		}
		path := samplePath(t, route.path)
		checked[kind]++

		t.Run(kind+" "+route.String(), func(t *testing.T) {
			if kind == "staff API" {
				_, ok := viewerStaffRoutes[route.String()]
				require.Truef(t, ok, "%s is behind auth.RequireAuth alone, so a viewer can use it: put it behind auth.RequireDriverAPI, or add it to viewerStaffRoutes", route)
			}
			viewer := admintest.ServeAs(t, h, model.RoleViewer, route.method, path)
			switch {
			case kind == "driver API":
				assert.Equal(t, http.StatusForbidden, viewer.Code)
				assert.Equal(t, "forbidden", apitest.DecodeError(t, viewer))
			case kind == "admin page" && !read:
				assert.Equal(t, http.StatusForbidden, viewer.Code)
				assert.Contains(t, viewer.Body.String(), "Your account can look but not change")
			case kind == "admin API" && !read:
				assert.Equal(t, http.StatusForbidden, viewer.Code)
				assert.Equal(t, "admin access required", apitest.DecodeError(t, viewer))
			default:
				// A read, or sign-out: the viewer gets what an admin gets.
				admin := admintest.ServeAs(t, h, model.RoleAdmin, route.method, path)
				assert.Equal(t, admin.Code, viewer.Code, "a viewer's %s must be answered as an admin's", route)
				assert.NotContains(t, []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed}, viewer.Code)
				if kind == "admin page" {
					assert.NotEqual(t, http.StatusSeeOther, viewer.Code, "a viewer is not sent to sign in")
				}
			}
		})
	}

	// The walk found each kind of route, so an AST change that hid them
	// cannot pass this test by checking nothing.
	assert.GreaterOrEqual(t, checked["admin API"], 28)
	assert.GreaterOrEqual(t, checked["driver API"], 6)
	assert.Equal(t, len(viewerStaffRoutes), checked["staff API"])
	assert.GreaterOrEqual(t, checked["admin page"], 36)
}

var (
	postForm   = regexp.MustCompile(`<form\b[^>]*\bmethod="post"[^>]*>`)
	writeLinks = regexp.MustCompile(`href="(/admin/(?:vehicles|users|notices)/new(?:\?[^"]*)?|/admin/import/(?:vehicles|drivers))"`)
)

// writeControls lists what a page offers to change something: each form it
// posts, except signing out, and each link to a page for adding or
// importing.
func writeControls(body string) []string {
	found := make([]string, 0)
	for _, form := range postForm.FindAllString(body, -1) {
		if !strings.Contains(form, `action="/admin/logout"`) {
			found = append(found, form)
		}
	}
	for _, link := range writeLinks.FindAllStringSubmatch(body, -1) {
		found = append(found, link[1])
	}
	return found
}

// TestViewer_PagesHaveNoWriteControls renders every admin page a GET
// reaches, as an admin and as a viewer. The viewer's has no form that
// changes anything and no link to add or import, and says it is a viewer's.
// The pages that have controls show them to the admin, so the fixture is
// one that draws them.
func TestViewer_PagesHaveNoWriteControls(t *testing.T) {
	h := newViewerTestHandler(t)

	paths := []string{"/admin/vehicles?include_inactive=1", "/admin/import/drivers", "/admin/audit?type=vehicle&id=bus-1"}
	for _, route := range extractRegisteredRoutes(t) {
		_, isUI := htmlUIRoutes[route.String()]
		_, isPublic := publicPages[route.String()]
		if isUI && !isPublic && route.method == http.MethodGet && !strings.HasSuffix(route.path, ".csv") && !strings.HasSuffix(route.path, "/") {
			paths = append(paths, samplePath(t, route.path))
		}
	}
	require.GreaterOrEqual(t, len(paths), 20)

	withControls := []string{
		"/admin/vehicles", "/admin/vehicles?include_inactive=1", "/admin/vehicles/new", "/admin/vehicles/1/edit",
		"/admin/users", "/admin/users/new", "/admin/users/1/edit", "/admin/import/vehicles", "/admin/import/drivers",
		"/admin/trips", "/admin/trips/1", "/admin/api-keys",
		"/admin/notices", "/admin/notices/new", "/admin/notices/1/edit",
	}
	for _, p := range withControls {
		require.Contains(t, paths, p)
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			admin := admintest.ServeAs(t, h, model.RoleAdmin, http.MethodGet, path)
			viewer := admintest.ServeAs(t, h, model.RoleViewer, http.MethodGet, path)
			// Analytics answers 503 with no schedule loaded, to both alike.
			require.Contains(t, []int{http.StatusOK, http.StatusServiceUnavailable}, admin.Code, admin.Body.String())
			require.Equal(t, admin.Code, viewer.Code, viewer.Body.String())

			if slices.Contains(withControls, path) {
				assert.NotEmpty(t, writeControls(admin.Body.String()), "the admin's page has its controls")
			}
			body := viewer.Body.String()
			assert.Empty(t, writeControls(body), "a viewer's page offers no change")
			assert.Contains(t, body, `title="This account can look at every page but not change anything">Viewer</span>`)
			assert.Contains(t, body, "Viewer: can look at every page, can't change anything")
			assert.NotContains(t, admin.Body.String(), "This account can look at every page", "an admin's top bar says nothing of viewers")
		})
	}
}

// TestViewer_FormsAreReadOnly: the pages that are mostly a form show its
// fields to a viewer read-only, with no password field and nothing to save.
func TestViewer_FormsAreReadOnly(t *testing.T) {
	h := newViewerTestHandler(t)

	vehicle := admintest.ServeAs(t, h, model.RoleViewer, http.MethodGet, "/admin/vehicles/bus-1/edit").Body.String()
	for _, field := range []string{`id="id"`, `id="label"`, `id="agency_tag"`} {
		assert.Regexp(t, `<input [^>]*`+field+`[^>]* readonly`, vehicle)
	}
	assert.NotContains(t, vehicle, "Save changes")
	assert.Contains(t, vehicle, "<title>Vehicle · Vehicle Tracker</title>", "a viewer is not told it is editing")
	assert.Contains(t, vehicle, "You are signed in as a viewer, so you can look but not change anything.")
	assert.Contains(t, vehicle, `/api/v1/admin/vehicles/bus-1/locations?format=csv`, "the location download is a read, and stays")

	user := admintest.ServeAs(t, h, model.RoleViewer, http.MethodGet, "/admin/users/1/edit").Body.String()
	assert.Regexp(t, `<input [^>]*id="name"[^>]* readonly`, user)
	assert.Regexp(t, `<input [^>]*id="email"[^>]* readonly`, user)
	assert.Regexp(t, `<input [^>]*id="role"[^>]* readonly value="Driver"`, user)
	assert.NotContains(t, user, `name="password"`)
	assert.NotContains(t, user, "<select")
	assert.NotContains(t, user, "Save changes")
	assert.Contains(t, user, "<title>Account · Vehicle Tracker</title>")
	assert.Contains(t, user, "Bus 1", "the vehicles the driver may pick are listed")
	assert.Contains(t, user, "Setup sheet", "the setup sheet is a read, and stays")

	admin := admintest.ServeAs(t, h, model.RoleAdmin, http.MethodGet, "/admin/users/1/edit").Body.String()
	assert.Contains(t, admin, `name="password"`)
	assert.Contains(t, admin, `<option value="viewer">Viewer</option>`, "an admin can make an account a viewer")
	assert.NotContains(t, admin, "You are signed in as a viewer")
	assert.Contains(t, admin, "<title>Edit user · Vehicle Tracker</title>")
}

// TestViewer_AuditLogLeavesOutTheAddress: a viewer sees who made each change
// on the Audit log, but not the address it came from; an admin sees both.
func TestViewer_AuditLogLeavesOutTheAddress(t *testing.T) {
	h := newViewerTestHandler(t)
	admin := admintest.ServeAs(t, h, model.RoleAdmin, http.MethodGet, "/admin/audit").Body.String()
	viewer := admintest.ServeAs(t, h, model.RoleViewer, http.MethodGet, "/admin/audit").Body.String()

	assert.Contains(t, admin, admintest.ViewerPagesIP)
	assert.Contains(t, viewer, "ops@example.org")
	assert.Contains(t, viewer, "Bus One")
	assert.NotContains(t, viewer, admintest.ViewerPagesIP)
}

// TestViewerAccountPage_NoVehicles: a viewer can't drive, so its account page
// has no vehicles to pick and nothing to assign. One still holding a vehicle
// shows it, with Remove but no Assign, so it can be taken away.
func TestViewerAccountPage_NoVehicles(t *testing.T) {
	h := newViewerTestHandler(t)
	const section = "Vehicles this driver may pick"

	driver := admintest.ServeAs(t, h, model.RoleAdmin, http.MethodGet, "/admin/users/1/edit").Body.String()
	assert.Contains(t, driver, section)
	assert.Contains(t, driver, `action="/admin/users/1/vehicles"`)

	viewer := admintest.ServeAs(t, h, model.RoleAdmin, http.MethodGet, "/admin/users/2/edit")
	require.Equal(t, http.StatusOK, viewer.Code)
	assert.NotContains(t, viewer.Body.String(), section)
	assert.NotContains(t, viewer.Body.String(), `action="/admin/users/2/vehicles"`)
	assert.Contains(t, viewer.Body.String(), `action="/admin/users/2"`, "the account itself can still be edited")

	holding := admintest.ServeAs(t, h, model.RoleAdmin, http.MethodGet, "/admin/users/4/edit").Body.String()
	assert.Contains(t, holding, section)
	assert.Contains(t, holding, `action="/admin/users/4/vehicles/bus-1/remove"`)
	assert.NotContains(t, holding, `action="/admin/users/4/vehicles"`)
}
