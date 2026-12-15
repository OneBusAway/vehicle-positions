package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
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
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// adminRoutes is every /api/v1/admin/* route newMux registers. Both admin
// route tests below run off this one table, so a new admin route only needs
// adding here.
var adminRoutes = []struct {
	method string
	path   string
}{
	{"GET", "/api/v1/admin/status"},
	{"GET", "/api/v1/admin/vehicles"},
	{"GET", "/api/v1/admin/vehicles/live"},
	{"GET", "/api/v1/admin/vehicles/bus-1"},
	{"POST", "/api/v1/admin/vehicles"},
	{"DELETE", "/api/v1/admin/vehicles/bus-1"},
	{"GET", "/api/v1/admin/vehicles/bus-1/locations"},
	{"GET", "/api/v1/admin/trips"},
	{"GET", "/api/v1/admin/trips/1"},
	{"GET", "/api/v1/admin/trips/1/locations"},
	{"POST", "/api/v1/admin/trips/1/end"},
	{"GET", "/api/v1/admin/alerts"},
	{"GET", "/api/v1/admin/reports/service"},
	{"GET", "/api/v1/admin/reports/drivers"},
	{"GET", "/api/v1/admin/health"},
	{"GET", "/api/v1/admin/users"},
	{"GET", "/api/v1/admin/users/1"},
	{"POST", "/api/v1/admin/users"},
	{"PUT", "/api/v1/admin/users/1"},
	{"DELETE", "/api/v1/admin/users/1"},
	{"POST", "/api/v1/admin/assignments"},
	{"DELETE", "/api/v1/admin/users/1/vehicles/bus-1"},
	{"GET", "/api/v1/admin/users/1/vehicles"},
	{"GET", "/api/v1/admin/vehicles/bus-1/users"},
	{"GET", "/api/v1/admin/rider/status"},
	{"GET", "/api/v1/admin/rider/rides"},
	{"GET", "/api/v1/admin/api-keys"},
	{"POST", "/api/v1/admin/api-keys"},
	{"DELETE", "/api/v1/admin/api-keys/1"},
	{"GET", "/api/v1/admin/audit"},
	{"GET", "/api/v1/admin/notices"},
	{"GET", "/api/v1/admin/notices/1"},
	{"POST", "/api/v1/admin/notices"},
	{"PUT", "/api/v1/admin/notices/1"},
	{"POST", "/api/v1/admin/notices/1/end"},
}

// emptyBoard is a board of rider notices with none on it, over the fixture
// schedule.
func emptyBoard(t *testing.T) *notices.Board {
	t.Helper()
	ix := ridertest.PlainFixtureIndex(t)
	return notices.NewBoard(nil, func() *rider.Index { return ix })
}

// TestAdminRoutes_DriverTokenRejected verifies that every /api/v1/admin/* route
// is wrapped with adminMiddleware. A valid driver-role JWT must receive 403 on
// all admin routes — not 200, 401, or 404 — proving the middleware is wired.
func TestAdminRoutes_DriverTokenRejected(t *testing.T) {
	driverToken, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	// nil tracker and rateLimiter are safe: adminMiddleware rejects driver
	// tokens before any handler body runs, so neither is dereferenced.
	mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

	for _, tc := range adminRoutes {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set("Authorization", "Bearer "+driverToken)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, http.StatusForbidden, w.Code, "route %s %s must require admin role", tc.method, tc.path)

			var resp map[string]string
			err := json.NewDecoder(w.Body).Decode(&resp)
			require.NoError(t, err)
			assert.Equal(t, "admin access required", resp["error"])
		})
	}
}

// existingRecordsStore is a admintest.NoopStore whose vehicle, trip and notice
// lookups succeed, so no admin handler answers 404 for a missing record and a 404 can only
// come from the mux.
type existingRecordsStore struct{ admintest.NoopStore }

func (s *existingRecordsStore) VehicleExists(_ context.Context, _ string) (bool, error) {
	return true, nil
}

func (s *existingRecordsStore) GetTripSummary(_ context.Context, id int64) (*model.TripSummary, error) {
	return &model.TripSummary{ID: id}, nil
}

func (s *existingRecordsStore) EndTripByID(_ context.Context, id int64) (*model.TripSummary, error) {
	return &model.TripSummary{ID: id}, nil
}

func (s *existingRecordsStore) GetNotice(_ context.Context, id int64) (*notices.Notice, error) {
	return &notices.Notice{ID: id}, nil
}

func (s *existingRecordsStore) EndNotice(_ context.Context, id int64, now time.Time) (*notices.Notice, error) {
	return &notices.Notice{ID: id, EndedAt: &now}, nil
}

// TestAdminRoutes_AdminTokenAllowed verifies that every admin route is
// registered and lets an admin token through both middleware layers. The mux
// answers an unregistered path with 404 and a registered path with the wrong
// method with 405, so either code means the route is missing from newMux.
func TestAdminRoutes_AdminTokenAllowed(t *testing.T) {
	adminToken, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	// With no schedule the reports handler answers 503, which is enough to
	// show the route reached it.
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	mux := newMux(&existingRecordsStore{}, tracker, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), emptyBoard(t))

	for _, tc := range adminRoutes {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set("Authorization", "Bearer "+adminToken)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.NotEqual(t, http.StatusForbidden, w.Code, "admin token must not be blocked by adminMiddleware on %s %s", tc.method, tc.path)
			assert.NotEqual(t, http.StatusUnauthorized, w.Code, "admin token must not be rejected by authMiddleware on %s %s", tc.method, tc.path)
			assert.NotEqual(t, http.StatusNotFound, w.Code, "%s %s must be registered", tc.method, tc.path)
			assert.NotEqual(t, http.StatusMethodNotAllowed, w.Code, "%s %s must be registered for %s", tc.method, tc.path, tc.method)
		})
	}
}

// TestLiveVehiclesRoute_DoesNotHitGetVehicle verifies that Go's 1.22+ mux
// routes GET /api/v1/admin/vehicles/live to api.HandleLiveVehicles rather than
// treating "live" as the {id} path parameter of GET
// /api/v1/admin/vehicles/{id} (api.HandleGetVehicle). A admintest.NoopStore GetVehicle
// stub returns (nil, nil), which api.HandleGetVehicle would serialize as a
// literal JSON "null" body with 200 OK; api.HandleLiveVehicles always returns
// an object with "count" and "vehicles" keys, so decoding into that shape is
// enough to distinguish the two handlers.
func TestLiveVehiclesRoute_DoesNotHitGetVehicle(t *testing.T) {
	adminToken, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	mux := newMux(&admintest.NoopStore{}, tracker, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/vehicles/live", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var resp map[string]json.RawMessage
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	_, hasCount := resp["count"]
	_, hasVehicles := resp["vehicles"]
	assert.True(t, hasCount, "response must have a \"count\" key, proving api.HandleLiveVehicles served the request, not api.HandleGetVehicle")
	assert.True(t, hasVehicles, "response must have a \"vehicles\" key, proving api.HandleLiveVehicles served the request, not api.HandleGetVehicle")
}

// endedTripStore is a admintest.NoopStore whose trips have all ended already.
type endedTripStore struct{ admintest.NoopStore }

func (e *endedTripStore) EndTripByID(_ context.Context, _ int64) (*model.TripSummary, error) {
	return nil, store.ErrTripNotActive
}

// TestAdminEndTripRoute_Registered verifies POST /api/v1/admin/trips/{id}/end
// reaches api.HandleAdminEndTrip through the real mux. AdminTokenAllowed proves
// the route is registered, not which handler it reaches. The JSON 404 proves a
// handler answered; the 409 proves it is this one, because api.HandleGetTrip
// writes the same "trip not found" body.
func TestAdminEndTripRoute_Registered(t *testing.T) {
	adminToken, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	tests := []struct {
		name       string
		store      appStore
		wantStatus int
		wantError  string
	}{
		{"no such trip", &admintest.NoopStore{}, http.StatusNotFound, "trip not found"},
		{"already ended", &endedTripStore{}, http.StatusConflict, "trip is not active"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mux := newMux(tc.store, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

			req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/trips/1/end", nil)
			req.Header.Set("Authorization", "Bearer "+adminToken)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			require.Equal(t, tc.wantStatus, w.Code)
			var resp map[string]string
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp), "body must be the handler's JSON, not the mux's 404 page")
			assert.Equal(t, tc.wantError, resp["error"])
		})
	}
}

// TestAdminPageRoutes_Wiring verifies every protected /admin/* page and POST
// route registered by admin.RegisterAdminUI (Tasks 8, 15, 16, 17) enforces
// requireAdminPage: an unauthenticated visitor and a driver-role session
// cookie are both redirected (303) to /admin/login rather than reaching the
// handler. This is the page-route counterpart to
// TestAdminRoutes_DriverTokenRejected/AdminTokenAllowed above, which cover
// the JSON /api/v1/admin/* routes. Add new admin page/POST routes to this
// table so it catches future wiring gaps. (/admin/login, /admin/logout, and
// /admin, /admin/{$} are intentionally excluded — they're unprotected by
// design: the login page/submit must be reachable without a session, and
// logout must work even for an expired one.)
func TestAdminPageRoutes_Wiring(t *testing.T) {
	h := newTestHandler(t, true)

	tests := []struct {
		method string
		path   string
	}{
		{"GET", "/admin/dashboard"},
		{"GET", "/admin/more"},
		{"GET", "/admin/map"},
		{"GET", "/admin/alerts"},
		{"GET", "/admin/vehicles"},
		{"GET", "/admin/vehicles/new"},
		{"POST", "/admin/vehicles"},
		{"GET", "/admin/vehicles/bus-1/edit"},
		{"POST", "/admin/vehicles/bus-1"},
		{"POST", "/admin/vehicles/bus-1/deactivate"},
		{"POST", "/admin/vehicles/bus-1/activate"},
		{"GET", "/admin/users"},
		{"GET", "/admin/users/new"},
		{"POST", "/admin/users"},
		{"GET", "/admin/users/1/edit"},
		{"POST", "/admin/users/1"},
		{"POST", "/admin/users/1/deactivate"},
		{"POST", "/admin/users/1/activate"},
		{"POST", "/admin/users/1/vehicles"},
		{"POST", "/admin/users/1/vehicles/bus-1/remove"},
		{"GET", "/admin/driver-setup"},
		{"GET", "/admin/import/vehicles"},
		{"GET", "/admin/import/drivers/template.csv"},
		{"POST", "/admin/import/vehicles"},
		{"POST", "/admin/import/drivers/confirm"},
		{"GET", "/admin/trips"},
		{"GET", "/admin/trips/1"},
		{"POST", "/admin/trips/1/end"},
		{"GET", "/admin/reports"},
		{"GET", "/admin/reports/drivers"},
		{"GET", "/admin/reports/drivers/1"},
		{"GET", "/admin/health"},
		{"GET", "/admin/rider"},
		{"GET", "/admin/api-keys"},
		{"POST", "/admin/api-keys"},
		{"POST", "/admin/api-keys/1/deactivate"},
		{"GET", "/admin/audit"},
		{"GET", "/admin/notices/1/print"},
	}

	for _, tc := range tests {
		t.Run("unauthenticated "+tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			assert.Equal(t, http.StatusSeeOther, w.Code, "unauthenticated request to %s %s must redirect", tc.method, tc.path)
			assert.Equal(t, admintest.LoginLocation(tc.method, tc.path), w.Header().Get("Location"), "%s %s", tc.method, tc.path)
		})

		t.Run("driver session "+tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.AddCookie(admintest.CookieFor(t, "driver"))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			assert.Equal(t, http.StatusSeeOther, w.Code, "driver session on %s %s must redirect, not reach the handler", tc.method, tc.path)
			assert.Equal(t, admintest.LoginLocation(tc.method, tc.path), w.Header().Get("Location"), "%s %s", tc.method, tc.path)
		})
	}
}

// TestLogoutRoute_Wiring verifies POST /api/v1/auth/logout is authenticated
// but not admin-gated: any logged-in user must be able to log themselves out,
// and an unauthenticated caller must not reach the handler.
func TestLogoutRoute_Wiring(t *testing.T) {
	driverToken, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

	tests := []struct {
		name       string
		authHeader string
		wantStatus int
	}{
		{"no token", "", http.StatusUnauthorized},
		{"driver token", "Bearer " + driverToken, http.StatusNoContent},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, tc.wantStatus, w.Code)
		})
	}
}

// TestDriverVehiclesRoute_Wiring verifies GET /api/v1/vehicles requires
// authentication (401 with no token) and accepts any authenticated driver
// (200 with a driver-role token) — no admin role required, unlike the
// /api/v1/admin/* routes above.
func TestDriverVehiclesRoute_Wiring(t *testing.T) {
	driverToken, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

	tests := []struct {
		name       string
		authHeader string
		wantStatus int
	}{
		{"no token", "", http.StatusUnauthorized},
		{"driver token", "Bearer " + driverToken, http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles", nil)
			if tc.authHeader != "" {
				req.Header.Set("Authorization", tc.authHeader)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			assert.Equal(t, tc.wantStatus, w.Code)
		})
	}
}

// apiKeyStubStore is a admintest.NoopStore that recognizes exactly one API key, so the
// wired feed route can be exercised with a key that actually validates, and
// one deactivated key, which it knows but refuses.
type apiKeyStubStore struct {
	admintest.NoopStore
	rawKey string
}

const deactivatedFeedKey = "deactivated-feed-key"

func (s *apiKeyStubStore) GetAPIKeyByHash(_ context.Context, keyHash string) (*model.APIKey, error) {
	switch keyHash {
	case store.HashOpaqueToken(s.rawKey):
		return &model.APIKey{ID: 1, Name: "feed consumer", KeyHash: keyHash, Active: true}, nil
	case store.HashOpaqueToken(deactivatedFeedKey):
		return &model.APIKey{ID: 2, Name: "old consumer", KeyHash: keyHash, Active: false}, nil
	}
	return nil, store.ErrAPIKeyNotFound
}

// TestFeedRoute_Wiring verifies that FEED_AUTH_ENABLED actually gates both
// wired GTFS-RT routes, the same way. Middleware unit tests cannot catch a
// refactor that drops the auth.RequireAPIKey wrapper from newMux — the feed would
// silently go public again and every other test would still pass — so for
// this security control the wiring is the thing worth pinning. It also pins
// the other direction: with feed auth off the routes stay open, which is what
// every existing deployment upgrades into. And each route that answers 200
// answers with its own feed, which the status alone would not show.
func TestFeedRoute_Wiring(t *testing.T) {
	const rawKey = "wired-feed-key"

	tests := []struct {
		name            string
		feedAuthEnabled bool
		apiKey          string
		wantStatus      int
	}{
		{"auth disabled, no key", false, "", http.StatusOK},
		{"auth enabled, no key", true, "", http.StatusUnauthorized},
		{"auth enabled, wrong key", true, "not-the-key", http.StatusUnauthorized},
		{"auth enabled, deactivated key", true, deactivatedFeedKey, http.StatusUnauthorized},
		{"auth enabled, valid key", true, rawKey, http.StatusOK},
		{"auth enabled, valid key, JSON", true, rawKey, http.StatusOK},
	}

	// A route-only vehicle is in the positions feed and, with no delay to
	// measure, never in the trip updates feed. The one notice on the board is
	// the one alert.
	wantEntities := map[string]int{"/gtfs-rt/vehicle-positions": 1, "/gtfs-rt/trip-updates": 0, "/gtfs-rt/service-alerts": 1}
	ix := ridertest.PlainFixtureIndex(t)
	board := notices.NewBoard([]notices.Notice{{ID: 1, Draft: notices.Draft{
		Effect: "DETOUR", Cause: notices.UnknownCause, Header: "Route 1: diverted", Description: "Board at Stop ST1.",
		StartsAt: time.Now(), Targets: []notices.Target{{RouteID: "R1"}},
	}}}, func() *rider.Index { return ix })

	for _, path := range []string{"/gtfs-rt/vehicle-positions", "/gtfs-rt/trip-updates", "/gtfs-rt/service-alerts"} {
		for _, tc := range tests {
			t.Run(path+" "+tc.name, func(t *testing.T) {
				tracker := tracking.NewTracker(5 * time.Minute)
				defer tracker.Stop()
				tracker.Update(&model.LocationReport{VehicleID: "bus-1", RouteID: "R1", Latitude: 47.6, Longitude: -122.33, Timestamp: time.Now().Unix()})

				mux := newMux(&apiKeyStubStore{rawKey: rawKey}, tracker, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, tc.feedAuthEnabled, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), board)

				asJSON := strings.HasSuffix(tc.name, "JSON")
				url := path
				if asJSON {
					url += "?format=json"
				}
				req := httptest.NewRequest(http.MethodGet, url, nil)
				if tc.apiKey != "" {
					req.Header.Set("X-API-Key", tc.apiKey)
				}
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)

				assert.Equal(t, tc.wantStatus, w.Code)
				if tc.wantStatus == http.StatusUnauthorized {
					assert.Contains(t, apitest.DecodeError(t, w), "API key")
				}
				if tc.wantStatus == http.StatusOK {
					var feed gtfsrt.FeedMessage
					if asJSON {
						require.NoError(t, protojson.Unmarshal(w.Body.Bytes(), &feed))
					} else {
						require.NoError(t, proto.Unmarshal(w.Body.Bytes(), &feed))
					}
					assert.Len(t, feed.GetEntity(), wantEntities[path], "the route must serve its own feed")
				}
			})
		}
	}
}

func TestGTFSRoutes_RegisteredOnlyWithACatalog(t *testing.T) {
	without := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	rec := httptest.NewRecorder()
	without.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/gtfs/routes", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)

	ix, err := rider.LoadIndex(context.Background(), "../rider/testdata/fixture.zip", nil, time.Now())
	require.NoError(t, err)
	catalog := api.NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds())
	// T1 is weekday-only in the fixture calendar: pin the clock so this test
	// never depends on the day of the week it happens to run on.
	catalog.SetClock(func() time.Time { return ridertest.CatalogNow })
	with := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, catalog, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

	driverTok, _ := authtest.GenerateJWT(&model.User{ID: 1, Email: "d@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	riderTok, _ := auth.GenerateRiderJWT("rider-1", authtest.TestSecret, time.Hour)
	cases := []struct {
		name  string
		token string
		want  int
	}{
		{"driver", driverTok, http.StatusOK},
		{"rider token is refused", riderTok, http.StatusForbidden},
		{"no token", "", http.StatusUnauthorized},
	}
	for _, path := range []string{"/api/v1/gtfs/routes", "/api/v1/gtfs/routes/R1/trips?date=20260902", "/api/v1/gtfs/trips/T1?date=20260902"} {
		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			rec := httptest.NewRecorder()
			with.ServeHTTP(rec, req)
			assert.Equal(t, tc.want, rec.Code, "%s %s", tc.name, path)
		}
	}
}

// TestRefreshRoute_Wiring verifies POST /api/v1/auth/refresh is registered and
// reachable WITHOUT an Authorization header — a client needs it precisely
// when its access token has expired. The assertion is on the body, not just
// the status: auth.RequireAuth and the handler both answer 401, and only the
// handler's message proves the request reached it.
func TestRefreshRoute_Wiring(t *testing.T) {
	mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh",
		strings.NewReader(`{"refresh_token":"nosuchtoken"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusUnauthorized, w.Code)

	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, "invalid or expired refresh token", resp["error"],
		"the route must reach auth.HandleRefreshToken rather than being gated by auth.RequireAuth")
}

// TestServiceReportRoute_Wiring drives the real mux with an admin token and a
// date only the reports handler refuses in its own words, so the route is
// registered, wrapped and wired to that handler.
func TestServiceReportRoute_Wiring(t *testing.T) {
	adminToken, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return reportingtest.ReportFixtureIndex(t) }, reportertest.Settings)
	mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/reports/service?date=tomorrow", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, "date must be YYYY-MM-DD", resp["error"])
}

// TestDriverReportRoute_Wiring is TestServiceReportRoute_Wiring for the
// driver report, with a number of days only its handler refuses.
func TestDriverReportRoute_Wiring(t *testing.T) {
	adminToken, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return reportingtest.ReportFixtureIndex(t) }, reportertest.Settings)
	mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/reports/drivers?days=3", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Equal(t, "days must be 1, 7 or 28", resp["error"])
}

// TestFeedHealthRoutes_Wiring drives the real mux to pin which routes are
// counted. The requests are all ones the auth middleware refuses, so only a
// counter wrapped outside it can have seen them, and the counts are read back
// through GET /api/v1/admin/health.
func TestFeedHealthRoutes_Wiring(t *testing.T) {
	const rawKey = "wired-feed-key"
	adminToken, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	serve := func(mux http.Handler, method, path, apiKey string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("X-API-Key", apiKey)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}
	healthOf := func(mux http.Handler) feedhealth.FeedHealthResponse {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/health", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body feedhealth.FeedHealthResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		return body
	}

	for _, feedAuthEnabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("feed auth %t", feedAuthEnabled), func(t *testing.T) {
			tracker := tracking.NewTracker(5 * time.Minute)
			defer tracker.Stop()
			board := emptyBoard(t)
			mux := newMux(&apiKeyStubStore{rawKey: rawKey}, tracker, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, feedAuthEnabled, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), board)

			require.Equal(t, http.StatusUnauthorized, serve(mux, http.MethodPost, "/api/v1/locations", ""))
			require.Equal(t, http.StatusUnauthorized, serve(mux, http.MethodPost, "/api/v1/locations/history", ""))
			require.Equal(t, http.StatusOK, serve(mux, http.MethodGet, "/gtfs-rt/vehicle-positions", rawKey))
			require.Equal(t, http.StatusOK, serve(mux, http.MethodGet, "/gtfs-rt/vehicle-positions?format=json", rawKey))
			require.Equal(t, http.StatusOK, serve(mux, http.MethodGet, "/gtfs-rt/trip-updates", rawKey))
			require.Equal(t, http.StatusOK, serve(mux, http.MethodGet, "/gtfs-rt/service-alerts", rawKey))
			// Not a report or a feed fetch, so not counted.
			require.Equal(t, http.StatusUnauthorized, serve(mux, http.MethodPost, "/api/v1/trips/start", ""))

			want := feedhealth.HealthPeriod{
				Reports: feedhealth.ReportOutcomes{Unauthorized: 2},
				Feed:    feedhealth.FeedOutcomes{Served: 4},
			}
			if feedAuthEnabled {
				require.Equal(t, http.StatusUnauthorized, serve(mux, http.MethodGet, "/gtfs-rt/vehicle-positions", ""))
				require.Equal(t, http.StatusUnauthorized, serve(mux, http.MethodGet, "/gtfs-rt/trip-updates", ""))
				require.Equal(t, http.StatusUnauthorized, serve(mux, http.MethodGet, "/gtfs-rt/service-alerts", ""))
				want.Feed.Refused = 3
			}

			got := healthOf(mux)
			assert.Equal(t, want, got.LastHour)
			assert.Equal(t, want, got.Total)
		})
	}
}

// TestFeedHealthRoutes_AnIgnoredReportIsNotAccepted drives a coarse fix and a
// good one through the real mux and handler. The handler's 200 for the coarse
// one must reach Feed health as ignored: not an accepted report, and not a
// vehicle reporting, which is what Alerts and the feed say of it too.
func TestFeedHealthRoutes_AnIgnoredReportIsNotAccepted(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	limiter := auth.NewKeyedRateLimiter(time.Millisecond, 5, false)
	defer limiter.Stop()
	mux := newMux(&startedAtT0Store{}, tracker, limiter, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	driverToken, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	adminToken, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	post := func(accuracy float64) int {
		body := fmt.Sprintf(`{"vehicle_id":"bus-7","latitude":47.6,"longitude":-122.33,"accuracy":%g,"timestamp":%d}`, accuracy, time.Now().Unix())
		req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+driverToken)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}
	health := func() (feedhealth.ReportOutcomes, int) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/health", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body feedhealth.FeedHealthResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		vehicles := 0
		for _, m := range body.Minutes {
			vehicles += m.Vehicles
		}
		return body.LastHour.Reports, vehicles
	}

	require.Equal(t, http.StatusOK, post(model.MaxAccuracy+500))
	reports, vehicles := health()
	assert.Equal(t, feedhealth.ReportOutcomes{Ignored: 1}, reports)
	assert.Zero(t, vehicles, "a vehicle whose only report was ignored is not one reporting")
	assert.Empty(t, tracker.ActiveVehicles())

	require.Equal(t, http.StatusCreated, post(8))
	reports, vehicles = health()
	assert.Equal(t, feedhealth.ReportOutcomes{Accepted: 1, Ignored: 1}, reports)
	assert.Equal(t, 1, vehicles)
}
