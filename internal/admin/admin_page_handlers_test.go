package admin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// fakeUserFetcher is a minimal UserFetcher backed by an in-memory map, used by
// both the login-flow tests here and anywhere else a UserFetcher double is
// needed (merge target for any future Task 2-style fake of the same shape).
type fakeUserFetcher struct {
	users   map[string]*model.User
	seen    []int64 // each last_seen_at stamp, by user id
	seenErr error
}

func (f *fakeUserFetcher) GetUserByEmail(_ context.Context, email string) (*model.User, error) {
	u, ok := f.users[email]
	if !ok {
		return nil, store.ErrUserNotFound
	}
	return u, nil
}

func (f *fakeUserFetcher) UpdateUserLastSeen(_ context.Context, id int64) error {
	f.seen = append(f.seen, id)
	return f.seenErr
}

// newTestAdminUI is the admin UI over a store with nothing in it and no
// schedule loaded, as on a server that has just started.
func newTestAdminUI(t *testing.T) *AdminUI {
	t.Helper()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	ui, err := NewAdminUI(&admintest.NoopStore{}, tracker, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), authtest.TestSecret, auth.NewLoginRateLimiter(), AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute})
	require.NoError(t, err)
	t.Cleanup(ui.loginLimiter.Stop)
	return ui
}

// fakeAdminStats is a configurable adminStatsStore double for dashboard tests
// that need specific counts, independent of the tracker's own vehicle count.
type fakeAdminStats struct {
	vehicles int
	drivers  int
	admins   int
	viewers  int
	trips    int
}

func (f *fakeAdminStats) CountActiveVehicles(_ context.Context) (int, error) { return f.vehicles, nil }

// CountActiveUsersByRole is role-aware so the last-admin guard tests only
// pass when the handler actually queries the "admin" role.
func (f *fakeAdminStats) CountActiveUsersByRole(_ context.Context, role string) (int, error) {
	switch role {
	case "admin":
		return f.admins, nil
	case "viewer":
		return f.viewers, nil
	}
	return f.drivers, nil
}
func (f *fakeAdminStats) CountActiveTrips(_ context.Context) (int, error) { return f.trips, nil }

func TestAdminLoginPageRenders(t *testing.T) {
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	req := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, `method="post"`)
	assert.Contains(t, body, `action="/admin/login"`)
	assert.NotContains(t, body, "signup")
	assert.Contains(t, body, "<title>Sign in · Vehicle Tracker</title>")
	assert.Contains(t, body, `<h1 class="h1">Sign in</h1>`)
	assert.Contains(t, body, `<div class="picture pic play" aria-hidden="true">`, "the apps' welcome picture, which says nothing a reader needs")
	assert.NotContains(t, body, `role="alert"`)
	assert.NotContains(t, body, `role="status"`, "nobody was sent here from another page")
	assert.NotContains(t, body, "Transit Tracker")

	// Sent here from a page, the visitor is told why and goes back after.
	req = httptest.NewRequest(http.MethodGet, "/admin/login?next=%2Fadmin%2Ftrips%3Fstatus%3Dactive", nil)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	body = w.Body.String()
	assert.Contains(t, body, `role="status"`)
	assert.Contains(t, body, "You are signed out. Sign in to carry on where you were.")
	assert.Contains(t, body, `<input type="hidden" name="next" value="/admin/trips?status=active">`)
}

func TestAdminLoginFlow(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("password123"), store.BcryptCost)
	admin := &model.User{ID: 1, Email: "boss@test.com", PasswordHash: string(hash), Role: "admin", Active: true}
	driver := &model.User{ID: 2, Email: "drv@test.com", PasswordHash: string(hash), Role: "driver", Active: true}
	ui := newTestAdminUI(t)
	ui.users = &fakeUserFetcher{users: map[string]*model.User{admin.Email: admin, driver.Email: driver}}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	post := func(email, pw string) *httptest.ResponseRecorder {
		form := url.Values{"email": {email}, "password": {pw}}
		req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	t.Run("success sets cookie and lands on the live map", func(t *testing.T) {
		ui.stats = &fakeAdminStats{vehicles: 3, drivers: 2}
		w := post(admin.Email, "password123")
		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/map", w.Header().Get("Location"))
		require.NotEmpty(t, w.Result().Cookies())
		assert.Equal(t, auth.SessionCookieName, w.Result().Cookies()[0].Name)
	})
	t.Run("wrong password re-renders 401", func(t *testing.T) {
		w := post(admin.Email, "nope")
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), "Invalid email or password")
		assert.Contains(t, w.Body.String(), `<div class="banner banner-error" role="alert">`)
		assert.Contains(t, w.Body.String(), `value="boss@test.com"`, "the email is kept, the password is not")
		assert.NotContains(t, w.Body.String(), "nope")
	})
	t.Run("unknown email re-renders 401 identically", func(t *testing.T) {
		w := post("ghost@test.com", "nope")
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), "Invalid email or password")
	})
	t.Run("deactivated user re-renders 401 identically", func(t *testing.T) {
		inactive := &model.User{ID: 3, Email: "inactive@test.com", PasswordHash: string(hash), Role: "admin", Active: false}
		ui.users = &fakeUserFetcher{users: map[string]*model.User{admin.Email: admin, driver.Email: driver, inactive.Email: inactive}}
		w := post(inactive.Email, "password123")
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), "Invalid email or password")
	})
	t.Run("driver role gets 403 admin-required", func(t *testing.T) {
		w := post(driver.Email, "password123")
		assert.Equal(t, http.StatusForbidden, w.Code)
		assert.Contains(t, w.Body.String(), "Admin access required")
	})
	t.Run("missing fields get 422", func(t *testing.T) {
		w := post("", "")
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	})
	t.Run("rate limited after repeated attempts", func(t *testing.T) {
		var last *httptest.ResponseRecorder
		for i := 0; i < 12; i++ {
			last = post("x@test.com", "nope")
		}
		assert.Equal(t, http.StatusTooManyRequests, last.Code)
		assert.Contains(t, last.Body.String(), "Too many attempts, try again shortly.")
		assert.Equal(t, "60", last.Header().Get("Retry-After"))
	})
}

func TestAdminLogout(t *testing.T) {
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	req := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/login", w.Header().Get("Location"))
	require.NotEmpty(t, w.Result().Cookies())
	assert.Equal(t, -1, w.Result().Cookies()[0].MaxAge)
}

// TestAdminLogoutRevokesSession verifies the admin UI's sign-out ends the
// token server-side, not just the browser's copy of it: after logging out,
// the same cookie value must no longer open an admin page.
func TestAdminLogoutRevokesSession(t *testing.T) {
	ui := newTestAdminUI(t)
	revocations := authtest.NewFakeRevocations()
	ui.tokenChecker = revocations
	ui.tokenRevoker = revocations
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	cookie := admintest.CookieFor(t, "admin")

	before := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
	before.AddCookie(cookie)
	beforeRec := httptest.NewRecorder()
	mux.ServeHTTP(beforeRec, before)
	require.Equal(t, http.StatusOK, beforeRec.Code, "the session must work before logout")

	logout := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
	logout.AddCookie(cookie)
	logoutRec := httptest.NewRecorder()
	mux.ServeHTTP(logoutRec, logout)
	require.Equal(t, http.StatusSeeOther, logoutRec.Code)
	assert.Contains(t, revocations.Revoked, authtest.JtiOf(t, cookie.Value), "sign-out must revoke the session token")

	after := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
	after.AddCookie(cookie)
	afterRec := httptest.NewRecorder()
	mux.ServeHTTP(afterRec, after)
	assert.Equal(t, http.StatusSeeOther, afterRec.Code, "a replayed cookie must no longer work")
	assert.Equal(t, admintest.LoginLocation(http.MethodGet, "/admin/dashboard"), afterRec.Header().Get("Location"))
}

// TestAdminLogoutKeepsSessionWhenRevocationFails: if the revocation can't be
// recorded the token is still live, so sign-out must not pretend otherwise.
// The cookie stays, the admin lands back in the UI, and the flash says why.
// Not safe for t.Parallel(); uses global logger.
func TestAdminLogoutKeepsSessionWhenRevocationFails(t *testing.T) {
	ui := newTestAdminUI(t)
	revocations := authtest.NewFakeRevocations()
	revocations.RevokeErr = errors.New("database unavailable")
	ui.tokenChecker = revocations
	ui.tokenRevoker = revocations
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(original) })

	cookie := admintest.CookieFor(t, "admin")
	logout := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
	logout.AddCookie(cookie)
	logoutRec := httptest.NewRecorder()
	mux.ServeHTTP(logoutRec, logout)

	require.Equal(t, http.StatusSeeOther, logoutRec.Code)
	assert.Equal(t, "/admin/dashboard", logoutRec.Header().Get("Location"))
	assert.Contains(t, logs.String(), "revocation failed")
	var flash *http.Cookie
	for _, c := range logoutRec.Result().Cookies() {
		assert.NotEqual(t, auth.SessionCookieName, c.Name, "the session cookie must not be cleared")
		if c.Name == flashCookieName {
			flash = c
		}
	}
	require.NotNil(t, flash, "the failure must be flashed")

	dashboard := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
	dashboard.AddCookie(cookie)
	dashboard.AddCookie(flash)
	dashboardRec := httptest.NewRecorder()
	mux.ServeHTTP(dashboardRec, dashboard)

	require.Equal(t, http.StatusOK, dashboardRec.Code, "the session must still work")
	assert.Contains(t, html.UnescapeString(dashboardRec.Body.String()), "Couldn't sign out. Try again.")
}

func TestAdminPagesRedirectWithoutSession(t *testing.T) {
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	for _, path := range []string{"/admin/dashboard", "/admin/map", "/admin/vehicles", "/admin/users", "/admin/trips", "/admin/api-keys"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusSeeOther, w.Code, path)
		assert.Equal(t, admintest.LoginLocation(http.MethodGet, path), w.Header().Get("Location"), path)
	}
}

// TestAdminPagesRenderWithSession exercises the protected pages with a valid
// admin session cookie, verifying the mock data carried over from the old
// package-level handlers still renders through the new AdminUI methods.
func TestAdminPagesRenderWithSession(t *testing.T) {
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	cases := []struct {
		name string
		path string
		want string
	}{
		{"dashboard", "/admin/dashboard", "Get your first vehicle on the map"},
		{"vehicles", "/admin/vehicles", "New vehicle"},
		{"users", "/admin/users", "New user"},
		{"trips", "/admin/trips", "No trips yet"},
		{"map", "/admin/map", "Live map"},
		{"api keys", "/admin/api-keys", "No API keys yet"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.AddCookie(admintest.CookieFor(t, "admin"))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			assert.Equal(t, http.StatusOK, w.Code)
			assert.Contains(t, w.Body.String(), tc.want)
		})
	}
}

// TestMapPageLiveMode verifies the map container carries what the map script
// asks for: the live answer, the open alerts, the schedule, when a vehicle
// counts as quiet (ALERT_QUIET_AFTER, in seconds), and the on-time window the
// card judges a vehicle's schedule deviation by (REPORT_ON_TIME_EARLY and
// REPORT_ON_TIME_LATE, in seconds).
func TestMapPageLiveMode(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		quietAfter, onEarly, onLate time.Duration
		want                        string
	}{
		{"default", alertingtest.Settings.QuietAfter, reporting.DefaultReportOnTimeEarly, reporting.DefaultReportOnTimeLate,
			`data-quiet-after="180" data-window-early="60" data-window-late="300"`},
		{"set", 4 * time.Minute, 0, 150 * time.Second,
			`data-quiet-after="240" data-window-early="0" data-window-late="150"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := newTestAdminUI(t)
			ui.alerts = alerting.NewAlertWatcher(&admintest.NoopStore{}, alerting.AlertSettings{QuietAfter: tc.quietAfter})
			ui.reports.SetOnTimeWindow(tc.onEarly, tc.onLate)
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)
			req := httptest.NewRequest(http.MethodGet, "/admin/map", nil)
			req.AddCookie(admintest.CookieFor(t, "admin"))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			body := w.Body.String()
			assert.Contains(t, body, `<div id="main-map" class="map" data-live-url="/api/v1/admin/vehicles/live" data-alerts-url="/api/v1/admin/alerts" data-gtfs-url="/api/v1/gtfs" `+tc.want+`></div>`)
			assert.Contains(t, body, "The live map needs JavaScript.")
			assert.NotContains(t, body, "data-trip-url")
		})
	}
}

// TestMapPageVehicleLink: a link to one vehicle hands the map script its id
// and what to call it: its label, or its id when it has none or it can't be
// read, so a vehicle the server doesn't know doesn't take the map down.
func TestMapPageVehicleLink(t *testing.T) {
	roster := &fakeVehicleStore{vehicles: map[string]*store.VehicleResponse{
		"bus-1": {ID: "bus-1", Label: `KCA "1" <A>`, Active: true},
		"bus-2": {ID: "bus-2", Active: true},
	}}
	for _, tc := range []struct {
		name, query string
		vehicles    store.VehicleManager
		want        string
	}{
		{"label", "?vehicle_id=bus-1", roster, `data-focus-vehicle="bus-1" data-focus-label="KCA &#34;1&#34; &lt;A&gt;"`},
		{"no label", "?vehicle_id=bus-2", roster, `data-focus-vehicle="bus-2" data-focus-label="bus-2"`},
		{"unknown vehicle", "?vehicle_id=bus-9", roster, `data-focus-vehicle="bus-9" data-focus-label="bus-9"`},
		{"failed read", "?vehicle_id=bus-1", unreadableVehicles{roster}, `data-focus-vehicle="bus-1" data-focus-label="bus-1"`},
		{"not an id", "?vehicle_id=bus%201", roster, ""},
		{"no link", "", roster, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := newTestAdminUI(t)
			ui.vehicles = tc.vehicles
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)
			req := httptest.NewRequest(http.MethodGet, "/admin/map"+tc.query, nil)
			req.AddCookie(admintest.CookieFor(t, "admin"))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			if tc.want == "" {
				assert.NotContains(t, w.Body.String(), "data-focus-")
				return
			}
			assert.Contains(t, w.Body.String(), tc.want)
		})
	}
}

// unreadableVehicles is a vehicle store whose reads of one vehicle fail.
type unreadableVehicles struct{ store.VehicleManager }

func (unreadableVehicles) GetVehicle(context.Context, string) (*store.VehicleResponse, error) {
	return nil, errors.New("connection reset")
}

// TestMapPageTripIDRedirectsToTripPage: a trip's trail was once drawn on the
// map with ?trip_id=N. It has its own page now, so an old link goes there.
func TestMapPageTripIDRedirectsToTripPage(t *testing.T) {
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	for raw, want := range map[string]string{"42": "/admin/trips/42", "042": "/admin/trips/42", "+42": "/admin/trips/42"} {
		req := httptest.NewRequest(http.MethodGet, "/admin/map?trip_id="+url.QueryEscape(raw), nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusSeeOther, w.Code, raw)
		assert.Equal(t, want, w.Header().Get("Location"), raw)
	}
}

// TestMapPageInvalidTripIDReturns404 verifies a trip_id that can't name a
// trip is a 404 rather than a redirect or the live map.
func TestMapPageInvalidTripIDReturns404(t *testing.T) {
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	for _, raw := range []string{"not-a-number", "0", "-5", "99999999999999999999"} {
		req := httptest.NewRequest(http.MethodGet, "/admin/map?trip_id="+url.QueryEscape(raw), nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code, raw)
	}
}

// TestAdminRootRedirect covers both branches of rootRedirect: an
// authenticated visitor goes straight to the live map, an unauthenticated
// one goes to the login page.
func TestAdminRootRedirect(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.stats = &fakeAdminStats{vehicles: 3, drivers: 2}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	t.Run("authenticated", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin", nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/map", w.Header().Get("Location"))
	})

	t.Run("unauthenticated", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin", nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/login", w.Header().Get("Location"))
	})
}

// TestAdminLoginPageRedirectsWhenAlreadyAuthenticated ensures a signed-in
// admin hitting the login page is bounced to the live map instead of seeing
// the form again.
func TestAdminLoginPageRedirectsWhenAlreadyAuthenticated(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.stats = &fakeAdminStats{vehicles: 3, drivers: 2}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	req := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/map", w.Header().Get("Location"))
}

// TestAdminLandsOnMapOrWelcome drives the three ways a signed-in admin is
// sent home: signing in with no next, /admin, and the sign-in page while
// signed in. Each opens the live map, or the welcome while the server has no
// vehicle or no driver yet.
func TestAdminLandsOnMapOrWelcome(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), store.BcryptCost)
	require.NoError(t, err)
	admin := &model.User{ID: 1, Email: "boss@test.com", PasswordHash: string(hash), Role: model.RoleAdmin, Active: true}
	ways := map[string]func(t *testing.T) *http.Request{
		"sign in": func(t *testing.T) *http.Request {
			req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(url.Values{"email": {admin.Email}, "password": {"password123"}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return req
		},
		"/admin": func(t *testing.T) *http.Request {
			req := httptest.NewRequest(http.MethodGet, "/admin", nil)
			req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
			return req
		},
		"sign-in page while signed in": func(t *testing.T) *http.Request {
			req := httptest.NewRequest(http.MethodGet, "/admin/login", nil)
			req.AddCookie(admintest.CookieFor(t, model.RoleAdmin))
			return req
		},
	}
	servers := []struct {
		name  string
		stats *fakeAdminStats
		want  string
	}{
		{"with a fleet", &fakeAdminStats{vehicles: 3, drivers: 2}, "/admin/map"},
		{"with no vehicles yet", &fakeAdminStats{drivers: 2}, "/admin/dashboard"},
	}
	for way, request := range ways {
		for _, server := range servers {
			t.Run(way+" "+server.name, func(t *testing.T) {
				ui := newTestAdminUI(t)
				ui.users = &fakeUserFetcher{users: map[string]*model.User{admin.Email: admin}}
				ui.stats = server.stats
				mux := http.NewServeMux()
				RegisterAdminUI(mux, ui)
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, request(t))
				assert.Equal(t, http.StatusSeeOther, w.Code)
				assert.Equal(t, server.want, w.Header().Get("Location"))
			})
		}
	}
}

// driverCountFails counts vehicles and fails to count drivers, so the second
// of home's two counts is the one that fails.
type driverCountFails struct{ fakeAdminStats }

func (driverCountFails) CountActiveUsersByRole(_ context.Context, _ string) (int, error) {
	return 0, errors.New("boom")
}

// TestAdminHome: after sign-in an admin lands on the live map, unless the
// server has no vehicle or no driver yet, when the welcome comes first. A
// count that fails is logged and still lands on the map.
func TestAdminHome(t *testing.T) {
	cases := []struct {
		name  string
		stats adminStatsStore
		want  string
		log   string
	}{
		{"vehicles and drivers", &fakeAdminStats{vehicles: 3, drivers: 2}, "/admin/map", ""},
		{"no vehicles yet", &fakeAdminStats{drivers: 2}, "/admin/dashboard", ""},
		{"no drivers yet", &fakeAdminStats{vehicles: 3}, "/admin/dashboard", ""},
		{"vehicle count fails", &erroringAdminStats{}, "/admin/map", "admin home: count active vehicles"},
		{"driver count fails", &driverCountFails{fakeAdminStats{vehicles: 3}}, "/admin/map", "admin home: count active drivers"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			ui := newTestAdminUI(t)
			ui.stats = tc.stats
			assert.Equal(t, tc.want, ui.home(context.Background()))
			if tc.log == "" {
				assert.Empty(t, logs.String())
			} else {
				assert.Contains(t, logs.String(), "level=ERROR")
				assert.Contains(t, logs.String(), tc.log)
			}
		})
	}
}

// TestDashboardStoreErrorReturns500 verifies a stats-store failure produces a
// 500 rather than a partially-rendered page.
func TestDashboardStoreErrorReturns500(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.stats = &erroringAdminStats{}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	req := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

type erroringAdminStats struct{}

func (erroringAdminStats) CountActiveVehicles(_ context.Context) (int, error) {
	return 0, errors.New("boom")
}
func (erroringAdminStats) CountActiveUsersByRole(_ context.Context, _ string) (int, error) {
	return 0, errors.New("boom")
}
func (erroringAdminStats) CountActiveTrips(_ context.Context) (int, error) {
	return 0, errors.New("boom")
}

// fakeVehicleStore is an in-memory double implementing VehicleManager,
// vehicleEditor (UpdateVehicleInfo/SetVehicleActive), and VehicleCreator
// (CreateVehicle), covering everything the vehicle pages need without a
// database.
type fakeVehicleStore struct {
	vehicles map[string]*store.VehicleResponse

	// Recorded by ListVehiclesPage so the page tests can assert which filter
	// the handler built from the query string.
	gotFilter store.VehicleFilter
}

func newFakeVehicleStore(vehicles ...store.VehicleResponse) *fakeVehicleStore {
	m := make(map[string]*store.VehicleResponse, len(vehicles))
	for i := range vehicles {
		v := vehicles[i]
		m[v.ID] = &v
	}
	return &fakeVehicleStore{vehicles: m}
}

func (f *fakeVehicleStore) ListVehicles(_ context.Context) ([]store.VehicleResponse, error) {
	out := make([]store.VehicleResponse, 0, len(f.vehicles))
	for _, v := range f.vehicles {
		out = append(out, *v)
	}
	return out, nil
}

// ListVehiclesPage orders by id so pages are deterministic; the real store
// orders by created_at DESC with an id tiebreaker. Only the totality of the
// order matters to the page handler. Q and AgencyTag are recorded rather
// than applied — matching them is the store's job, tested against Postgres.
func (f *fakeVehicleStore) ListVehiclesPage(_ context.Context, filter store.VehicleFilter) ([]store.VehicleResponse, error) {
	f.gotFilter = filter

	ids := make([]string, 0, len(f.vehicles))
	for id := range f.vehicles {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	all := make([]store.VehicleResponse, 0, len(ids))
	for _, id := range ids {
		v := f.vehicles[id]
		if !filter.IncludeInactive && !v.Active {
			continue
		}
		all = append(all, *v)
	}
	return apitest.PageSlice(all, filter.Limit, filter.Offset), nil
}

func (f *fakeVehicleStore) GetVehicle(_ context.Context, id string) (*store.VehicleResponse, error) {
	v, ok := f.vehicles[id]
	if !ok {
		return nil, pgx.ErrNoRows
	}
	cp := *v
	return &cp, nil
}

func (f *fakeVehicleStore) UpsertVehicle(_ context.Context, id, label, agencyTag string) (*store.VehicleResponse, error) {
	v := &store.VehicleResponse{ID: id, Label: label, AgencyTag: agencyTag, Active: true}
	f.vehicles[id] = v
	cp := *v
	return &cp, nil
}

func (f *fakeVehicleStore) DeactivateVehicle(_ context.Context, id string) error {
	v, ok := f.vehicles[id]
	if !ok {
		return pgx.ErrNoRows
	}
	v.Active = false
	return nil
}

func (f *fakeVehicleStore) UpdateVehicleInfo(_ context.Context, id, label, agencyTag string) error {
	v, ok := f.vehicles[id]
	if !ok {
		return pgx.ErrNoRows
	}
	v.Label = label
	v.AgencyTag = agencyTag
	return nil
}

func (f *fakeVehicleStore) SetVehicleActive(_ context.Context, id string, active bool) error {
	v, ok := f.vehicles[id]
	if !ok {
		return pgx.ErrNoRows
	}
	v.Active = active
	return nil
}

// CreateVehicle mirrors the real store's ON CONFLICT DO NOTHING insert: an
// existing id reports created=false without touching the stored vehicle.
func (f *fakeVehicleStore) CreateVehicle(_ context.Context, id, label, agencyTag string) (bool, error) {
	if _, ok := f.vehicles[id]; ok {
		return false, nil
	}
	f.vehicles[id] = &store.VehicleResponse{ID: id, Label: label, AgencyTag: agencyTag, Active: true}
	return true, nil
}

// wireFakeVehicleStore points every vehicle-related AdminUI field at the
// same fake, mirroring how NewAdminUI wires them all from a single SiteStore.
func wireFakeVehicleStore(ui *AdminUI, f *fakeVehicleStore) {
	ui.vehicles = f
	ui.vehiclePager = f
	ui.vehicleEditor = f
	ui.vehicleCreator = f
}

// TestVehiclesPageListsRealVehicles verifies the list page renders a seeded
// vehicle's label and a CSV export link for it, and that the old mock data
// is gone.
func TestVehiclesPageListsRealVehicles(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeVehicleStore(ui, newFakeVehicleStore(store.VehicleResponse{ID: "bus-1", Label: "Bus One", AgencyTag: "metro", Active: true}))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/vehicles", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "Bus One")
	assert.Contains(t, body, "/api/v1/admin/vehicles/bus-1/locations?format=csv")
	assert.NotContains(t, body, "Bus 001", "mock data must be gone")
}

// TestVehiclesPageInactiveFilter verifies the list hides inactive vehicles
// by default and shows them with ?include_inactive=1.
func TestVehiclesPageInactiveFilter(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeVehicleStore(ui, newFakeVehicleStore(
		store.VehicleResponse{ID: "active-1", Label: "Active Bus", Active: true},
		store.VehicleResponse{ID: "inactive-1", Label: "Retired Bus", Active: false},
	))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	get := func(path string) string {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}

	t.Run("default hides inactive", func(t *testing.T) {
		body := get("/admin/vehicles")
		assert.Contains(t, body, "Active Bus")
		assert.NotContains(t, body, "Retired Bus")
	})

	t.Run("include_inactive shows all", func(t *testing.T) {
		body := get("/admin/vehicles?include_inactive=1")
		assert.Contains(t, body, "Active Bus")
		assert.Contains(t, body, "Retired Bus")
	})
}

// getAdminPage issues an authenticated GET against a mux serving the admin
// UI and returns the rendered body, failing the test on a non-200.
func getAdminPage(t *testing.T, mux *http.ServeMux, path string) string {
	t.Helper()
	w := requestAdminPage(t, mux, path)
	require.Equal(t, http.StatusOK, w.Code)
	return w.Body.String()
}

// requestAdminPage is getAdminPage without the 200 requirement, for the
// tests that assert a rejected request's status and message.
func requestAdminPage(t *testing.T, mux *http.ServeMux, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

// seedVehicles builds n active vehicles with zero-padded ids so a label like
// "Bus 050" can't be a substring of another row's label.
func seedVehicles(n int) []store.VehicleResponse {
	vehicles := make([]store.VehicleResponse, 0, n)
	for i := 1; i <= n; i++ {
		vehicles = append(vehicles, store.VehicleResponse{
			ID:     fmt.Sprintf("bus-%03d", i),
			Label:  fmt.Sprintf("Bus %03d", i),
			Active: true,
		})
	}
	return vehicles
}

// TestVehiclesPagePaginates verifies the list shows at most one page of
// vehicles, that ?page=2 shows the next slice with no row repeated or
// skipped, and that prev/next links appear only where there's a page to go
// to.
func TestVehiclesPagePaginates(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeVehicleStore(ui, newFakeVehicleStore(seedVehicles(adminPageSize+5)...))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	first := getAdminPage(t, mux, "/admin/vehicles")
	assert.Equal(t, adminPageSize, strings.Count(first, `<a class="row-link`), "page 1 must hold exactly one page of rows")
	assert.Contains(t, first, "Bus 001")
	assert.Contains(t, first, fmt.Sprintf("Bus %03d", adminPageSize))
	assert.NotContains(t, first, fmt.Sprintf("Bus %03d", adminPageSize+1), "the next page's first row must not leak onto page 1")
	assert.Contains(t, first, `href="/admin/vehicles?page=2"`)
	assert.NotContains(t, first, "Previous", "page 1 has no previous page")

	second := getAdminPage(t, mux, "/admin/vehicles?page=2")
	assert.Equal(t, 5, strings.Count(second, `<a class="row-link`), "the last page holds the remaining rows")
	assert.Contains(t, second, fmt.Sprintf("Bus %03d", adminPageSize+1))
	assert.NotContains(t, second, fmt.Sprintf("Bus %03d", adminPageSize), "page 1's last row must not repeat on page 2")
	assert.Contains(t, second, `href="/admin/vehicles?page=1"`)
	assert.NotContains(t, second, "Next", "the last page has no next page")
}

// TestVehiclesPageInvalidPageFallsBack verifies a hand-edited ?page= renders
// page 1 rather than erroring — it's a bookmarkable, shareable URL param.
func TestVehiclesPageInvalidPageFallsBack(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeVehicleStore(ui, newFakeVehicleStore(seedVehicles(adminPageSize+5)...))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	for _, page := range []string{"abc", "0", "-3", "1000001", ""} {
		t.Run("page="+page, func(t *testing.T) {
			body := getAdminPage(t, mux, "/admin/vehicles?page="+page)
			assert.Contains(t, body, "Bus 001", "an invalid page must render page 1")
			assert.Contains(t, body, "shown, page 1")
		})
	}
}

// TestVehiclesPageInactiveFilterSurvivesPaging verifies the include_inactive
// filter is carried through the prev/next links, and that the filter itself
// still applies on a later page.
func TestVehiclesPageInactiveFilterSurvivesPaging(t *testing.T) {
	vehicles := seedVehicles(adminPageSize + 5)
	vehicles = append(vehicles, store.VehicleResponse{ID: "bus-900", Label: "Retired Bus", Active: false})

	ui := newTestAdminUI(t)
	wireFakeVehicleStore(ui, newFakeVehicleStore(vehicles...))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	first := getAdminPage(t, mux, "/admin/vehicles?include_inactive=1")
	assert.Contains(t, first, `href="/admin/vehicles?include_inactive=1&amp;page=2"`,
		"the next link must preserve the filter")

	second := getAdminPage(t, mux, "/admin/vehicles?include_inactive=1&page=2")
	assert.Contains(t, second, "Retired Bus", "include_inactive still applies on page 2")
	assert.Contains(t, second, `href="/admin/vehicles?include_inactive=1&amp;page=1"`,
		"the previous link must preserve the filter")

	filtered := getAdminPage(t, mux, "/admin/vehicles?page=2")
	assert.NotContains(t, filtered, "Retired Bus", "the default view still hides deactivated vehicles")
}

// TestVehicleCreate covers the create form's happy path, validation-error
// re-render, and duplicate-id rejection.
func TestVehicleCreate(t *testing.T) {
	post := func(ui *AdminUI, mux *http.ServeMux, id, label, agencyTag string) *httptest.ResponseRecorder {
		form := url.Values{"id": {id}, "label": {label}, "agency_tag": {agencyTag}}
		req := httptest.NewRequest(http.MethodPost, "/admin/vehicles", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	t.Run("success redirects with flash", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeVehicleStore(ui, newFakeVehicleStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		w := post(ui, mux, "bus-42", "Bus 42", "metro")
		require.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/vehicles", w.Header().Get("Location"))
		require.NotEmpty(t, w.Result().Cookies())
		found := false
		for _, c := range w.Result().Cookies() {
			if c.Name == flashCookieName {
				assert.Equal(t, "vehicle_created", c.Value)
				found = true
			}
		}
		assert.True(t, found, "expected vehicle_created flash cookie")
	})

	t.Run("invalid id re-renders 422 with API error text", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeVehicleStore(ui, newFakeVehicleStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		w := post(ui, mux, "bad id!", "Bad Bus", "")
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "vehicle id must contain only alphanumeric characters, dots, hyphens, and underscores")
		assert.Contains(t, w.Body.String(), `value="bad id!"`)
	})

	t.Run("duplicate id re-renders 422", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeVehicleStore(ui, newFakeVehicleStore(store.VehicleResponse{ID: "bus-1", Label: "Existing", Active: true}))
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		w := post(ui, mux, "bus-1", "New Label", "")
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "vehicle id already exists")
	})
}

// TestVehicleEditPage covers rendering the edit form for a known vehicle and
// 404ing for an unknown one.
func TestVehicleEditPage(t *testing.T) {
	t.Run("known id renders form with values", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeVehicleStore(ui, newFakeVehicleStore(store.VehicleResponse{ID: "bus-1", Label: "Bus One", AgencyTag: "metro", Active: true}))
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		req := httptest.NewRequest(http.MethodGet, "/admin/vehicles/bus-1/edit", nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "Bus One")
	})

	t.Run("unknown id 404s", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeVehicleStore(ui, newFakeVehicleStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		req := httptest.NewRequest(http.MethodGet, "/admin/vehicles/ghost/edit", nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code)
	})
}

// TestVehicleUpdate verifies the edit POST updates label/agency_tag and
// redirects with a flash.
func TestVehicleUpdate(t *testing.T) {
	ui := newTestAdminUI(t)
	fake := newFakeVehicleStore(store.VehicleResponse{ID: "bus-1", Label: "Old Label", AgencyTag: "old-tag", Active: true})
	wireFakeVehicleStore(ui, fake)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	form := url.Values{"label": {"New Label"}, "agency_tag": {"new-tag"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/vehicles/bus-1", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/vehicles", w.Header().Get("Location"))
	assert.Equal(t, "New Label", fake.vehicles["bus-1"].Label)
	assert.Equal(t, "new-tag", fake.vehicles["bus-1"].AgencyTag)
}

// TestVehicleDeactivateActivate verifies both POST endpoints redirect with
// the correct flash and flip the active flag.
func TestVehicleDeactivateActivate(t *testing.T) {
	ui := newTestAdminUI(t)
	fake := newFakeVehicleStore(store.VehicleResponse{ID: "bus-1", Label: "Bus One", Active: true})
	wireFakeVehicleStore(ui, fake)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	postTo := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	ui.tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()})

	w := postTo("/admin/vehicles/bus-1/deactivate")
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/vehicles", w.Header().Get("Location"))
	assert.False(t, fake.vehicles["bus-1"].Active)
	assert.Empty(t, ui.tracker.ActiveVehicles(), "a deactivated vehicle must leave the feed immediately")
	var flashed bool
	for _, c := range w.Result().Cookies() {
		if c.Name == flashCookieName && c.Value == "vehicle_deactivated" {
			flashed = true
		}
	}
	assert.True(t, flashed, "expected vehicle_deactivated flash")

	w = postTo("/admin/vehicles/bus-1/activate")
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.True(t, fake.vehicles["bus-1"].Active)
	flashed = false
	for _, c := range w.Result().Cookies() {
		if c.Name == flashCookieName && c.Value == "vehicle_activated" {
			flashed = true
		}
	}
	assert.True(t, flashed, "expected vehicle_activated flash")
}

// fakeUserStore is an in-memory double implementing userManager
// (UserLister/Getter/Creator/Updater/Activator/UserPasswordUpdater), covering
// everything the user pages need without a database.
type fakeUserStore struct {
	users           map[int64]*store.UserResponse
	nextID          int64
	passwordUpdates map[int64]string

	// revokeErr fails the store calls that end a user's sessions, standing
	// in for a transaction that rolled back.
	revokeErr error

	// Recorded by ListUsersPage so the page tests can assert which filter
	// the handler built from the query string.
	gotFilter store.UserFilter
}

func newFakeUserStore(users ...store.UserResponse) *fakeUserStore {
	m := make(map[int64]*store.UserResponse, len(users))
	var maxID int64
	for i := range users {
		u := users[i]
		m[u.ID] = &u
		if u.ID > maxID {
			maxID = u.ID
		}
	}
	return &fakeUserStore{users: m, nextID: maxID + 1, passwordUpdates: map[int64]string{}}
}

func (f *fakeUserStore) ListUsers(_ context.Context) ([]store.UserResponse, error) {
	out := make([]store.UserResponse, 0, len(f.users))
	for _, u := range f.users {
		out = append(out, *u)
	}
	return out, nil
}

// ListUsersPage orders by id so pages are deterministic; the real store
// orders by created_at DESC with an id tiebreaker. Role, Q and ActiveOnly
// are recorded rather than applied — matching them is the store's job,
// tested against Postgres.
func (f *fakeUserStore) ListUsersPage(_ context.Context, filter store.UserFilter) ([]store.UserResponse, error) {
	f.gotFilter = filter

	ids := make([]int64, 0, len(f.users))
	for id := range f.users {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	all := make([]store.UserResponse, 0, len(ids))
	for _, id := range ids {
		all = append(all, *f.users[id])
	}
	return apitest.PageSlice(all, filter.Limit, filter.Offset), nil
}

func (f *fakeUserStore) GetUser(_ context.Context, id int64) (*store.UserResponse, error) {
	u, ok := f.users[id]
	if !ok {
		return nil, store.ErrUserNotFound
	}
	cp := *u
	return &cp, nil
}

func (f *fakeUserStore) CreateUser(_ context.Context, name, email, _, role string) (*store.UserResponse, error) {
	for _, u := range f.users {
		if u.Email == email {
			return nil, store.ErrDuplicateEmail
		}
	}
	id := f.nextID
	f.nextID++
	u := &store.UserResponse{ID: id, Name: name, Email: email, Role: role, Active: true}
	f.users[id] = u
	cp := *u
	return &cp, nil
}

func (f *fakeUserStore) UpdateUser(_ context.Context, id int64, name, email, role string) (*store.UserResponse, error) {
	u, ok := f.users[id]
	if !ok {
		return nil, store.ErrUserNotFound
	}
	for otherID, other := range f.users {
		if otherID != id && other.Email == email {
			return nil, store.ErrDuplicateEmail
		}
	}
	u.Name = name
	u.Email = email
	u.Role = role
	cp := *u
	return &cp, nil
}

func (f *fakeUserStore) SetUserActiveAndRevokeSessions(_ context.Context, id int64, active bool) error {
	if f.revokeErr != nil {
		return f.revokeErr
	}
	u, ok := f.users[id]
	if !ok {
		return store.ErrUserNotFound
	}
	u.Active = active
	return nil
}

func (f *fakeUserStore) SetUserPasswordAndRevokeSessions(_ context.Context, id int64, password string) error {
	if f.revokeErr != nil {
		return f.revokeErr
	}
	if _, ok := f.users[id]; !ok {
		return store.ErrUserNotFound
	}
	f.passwordUpdates[id] = password
	return nil
}

func (f *fakeUserStore) CountActiveUsersByRole(_ context.Context, role string) (int, error) {
	n := 0
	for _, u := range f.users {
		if u.Role == role && u.Active {
			n++
		}
	}
	return n, nil
}

// fakeAssignmentStore is an in-memory double implementing
// AssignmentCreator/Deleter/ListerByUser, keyed by user ID then vehicle ID.
// missingVehicle and missingUser let a test mark specific IDs as nonexistent,
// so CreateAssignment can exercise the same ErrVehicleNotFoundFK and
// ErrUserNotFoundFK paths the real store reports on an FK violation.
type fakeAssignmentStore struct {
	byUser         map[int64]map[string]bool
	missingVehicle map[string]bool
	missingUser    map[int64]bool
	deleteErr      error // returned by DeleteAssignment in place of deleting

	// listCalls counts ListAssignmentsByUser calls, so the users page's
	// per-user lookup can be asserted to run once per row on the page
	// rather than once per row in the table.
	listCalls int
}

func newFakeAssignmentStore() *fakeAssignmentStore {
	return &fakeAssignmentStore{byUser: map[int64]map[string]bool{}, missingVehicle: map[string]bool{}, missingUser: map[int64]bool{}}
}

// CreateAssignment mirrors the real store's constraint behavior: a
// duplicate (userID, vehicleID) pair reports ErrAssignmentExists (the real
// store's unique-violation mapping), and a vehicleID or userID marked missing
// reports ErrVehicleNotFoundFK or ErrUserNotFoundFK (the real store's
// FK-violation mapping).
func (f *fakeAssignmentStore) CreateAssignment(_ context.Context, userID int64, vehicleID string) (*store.AssignmentResponse, error) {
	if f.missingVehicle[vehicleID] {
		return nil, store.ErrVehicleNotFoundFK
	}
	if f.missingUser[userID] {
		return nil, store.ErrUserNotFoundFK
	}
	if f.byUser[userID] == nil {
		f.byUser[userID] = map[string]bool{}
	}
	if f.byUser[userID][vehicleID] {
		return nil, store.ErrAssignmentExists
	}
	f.byUser[userID][vehicleID] = true
	return &store.AssignmentResponse{UserID: userID, VehicleID: vehicleID}, nil
}

func (f *fakeAssignmentStore) DeleteAssignment(_ context.Context, userID int64, vehicleID string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if f.byUser[userID] == nil || !f.byUser[userID][vehicleID] {
		return store.ErrAssignmentNotFound
	}
	delete(f.byUser[userID], vehicleID)
	return nil
}

func (f *fakeAssignmentStore) ListAssignmentsByUser(_ context.Context, userID int64) ([]store.AssignmentResponse, error) {
	f.listCalls++
	out := make([]store.AssignmentResponse, 0)
	for vID := range f.byUser[userID] {
		out = append(out, store.AssignmentResponse{UserID: userID, VehicleID: vID})
	}
	return out, nil
}

// wireFakeUserStore points the AdminUI's user-management and assignment
// fields at the given fakes, mirroring how NewAdminUI wires them from a
// single SiteStore.
func wireFakeUserStore(ui *AdminUI, u *fakeUserStore, a *fakeAssignmentStore) {
	ui.userManager = u
	ui.userPager = u
	ui.assignments = a
}

// seedUsers builds n active drivers with zero-padded names so a name like
// "Driver 050" can't be a substring of another row's name.
func seedUsers(n int) []store.UserResponse {
	users := make([]store.UserResponse, 0, n)
	for i := 1; i <= n; i++ {
		users = append(users, store.UserResponse{
			ID:     int64(i),
			Name:   fmt.Sprintf("Driver %03d", i),
			Email:  fmt.Sprintf("driver-%03d@test.com", i),
			Role:   "driver",
			Active: true,
		})
	}
	return users
}

// TestUsersPagePaginates verifies the list shows at most one page of users,
// that ?page=2 shows the next slice with no row repeated or skipped, and
// that prev/next links appear only where there's a page to go to.
func TestUsersPagePaginates(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeUserStore(ui, newFakeUserStore(seedUsers(adminPageSize+5)...), newFakeAssignmentStore())
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	first := getAdminPage(t, mux, "/admin/users")
	assert.Equal(t, adminPageSize, strings.Count(first, `<a class="row-link"`), "page 1 must hold exactly one page of rows")
	assert.Contains(t, first, "Driver 001")
	assert.Contains(t, first, fmt.Sprintf("Driver %03d", adminPageSize))
	assert.NotContains(t, first, fmt.Sprintf("Driver %03d", adminPageSize+1), "the next page's first row must not leak onto page 1")
	assert.Contains(t, first, `href="/admin/users?page=2"`)
	assert.NotContains(t, first, "Previous", "page 1 has no previous page")

	second := getAdminPage(t, mux, "/admin/users?page=2")
	assert.Equal(t, 5, strings.Count(second, `<a class="row-link"`), "the last page holds the remaining rows")
	assert.Contains(t, second, fmt.Sprintf("Driver %03d", adminPageSize+1))
	assert.NotContains(t, second, fmt.Sprintf("Driver %03d", adminPageSize), "page 1's last row must not repeat on page 2")
	assert.Contains(t, second, `href="/admin/users?page=1"`)
	assert.NotContains(t, second, "Next", "the last page has no next page")
}

// TestUsersPageInvalidPageFallsBack verifies a hand-edited ?page= renders
// page 1 rather than erroring, matching the other admin list pages.
func TestUsersPageInvalidPageFallsBack(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeUserStore(ui, newFakeUserStore(seedUsers(adminPageSize+5)...), newFakeAssignmentStore())
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	for _, page := range []string{"abc", "0", "-3", "1000001", ""} {
		t.Run("page="+page, func(t *testing.T) {
			body := getAdminPage(t, mux, "/admin/users?page="+page)
			assert.Contains(t, body, "Driver 001", "an invalid page must render page 1")
			assert.Contains(t, body, "shown, page 1")
		})
	}
}

// TestUsersPage_AssignmentQueriesBoundedByPageSize pins the side effect of
// paging this list: the per-user assignment lookup (a deliberate N+1, see
// usersPage) now runs once per row on the page, not once per row in the
// table, so it can't grow with the user count.
func TestUsersPage_AssignmentQueriesBoundedByPageSize(t *testing.T) {
	ui := newTestAdminUI(t)
	assignments := newFakeAssignmentStore()
	wireFakeUserStore(ui, newFakeUserStore(seedUsers(adminPageSize*3)...), assignments)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/users")
	require.Contains(t, body, "Driver 001", "the page must have rendered rows for the count to mean anything")
	assert.Equal(t, adminPageSize, assignments.listCalls,
		"the assignment lookup must run once per row on the page, not once per user in the table")
}

// TestUsersPageListsRealData verifies the list page renders each user's
// name, email, role badge, active/deactivated badge, and assigned-vehicle
// count, and that the old mock data is gone.
func TestUsersPageListsRealData(t *testing.T) {
	ui := newTestAdminUI(t)
	users := newFakeUserStore(
		store.UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: "admin", Active: true},
		store.UserResponse{ID: 2, Name: "Dana Driver", Email: "dana@test.com", Role: "driver", Active: false},
	)
	assignments := newFakeAssignmentStore()
	_, err := assignments.CreateAssignment(context.Background(), 2, "bus-1")
	require.NoError(t, err)
	wireFakeUserStore(ui, users, assignments)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "Ada Admin")
	assert.Contains(t, body, "ada@test.com")
	assert.Contains(t, body, `<span class="pill plain">Admin</span>`)
	assert.Contains(t, body, "Dana Driver")
	assert.Contains(t, body, `<span class="muted">Driver</span>`)
	assert.Contains(t, body, `<span class="pill plain">Deactivated</span>`)
	assert.Contains(t, body, `data-label="May drive">1 vehicle<`) // Dana's assigned-vehicle count
	assert.NotContains(t, body, "Chaitanya K", "mock data must be gone")
	assert.NotContains(t, body, "Last Seen", "mock Last Seen column must be dropped")
}

// TestUserCreate covers the create form's validation (short password, bad
// role, duplicate email all 422 and re-render submitted values) and the
// happy path (303 + flash).
func TestUserCreate(t *testing.T) {
	post := func(mux *http.ServeMux, name, email, password, role string) *httptest.ResponseRecorder {
		form := url.Values{"name": {name}, "email": {email}, "password": {password}, "role": {role}}
		req := httptest.NewRequest(http.MethodPost, "/admin/users", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	t.Run("short password 422s and re-renders values", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeUserStore(ui, newFakeUserStore(), newFakeAssignmentStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		w := post(mux, "New Guy", "newguy@test.com", "short", "driver")
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "password must be at least 8 characters")
		assert.Contains(t, w.Body.String(), `value="newguy@test.com"`)
	})

	t.Run("name of only spaces 422s without creating", func(t *testing.T) {
		ui := newTestAdminUI(t)
		users := newFakeUserStore()
		wireFakeUserStore(ui, users, newFakeAssignmentStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		w := post(mux, "   ", "newguy@test.com", "longenoughpassword", "driver")
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "name is required")
		assert.Empty(t, users.users)
	})

	t.Run("name is saved without the spaces around it", func(t *testing.T) {
		ui := newTestAdminUI(t)
		users := newFakeUserStore()
		wireFakeUserStore(ui, users, newFakeAssignmentStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		w := post(mux, "  New Guy ", "newguy@test.com", "longenoughpassword", "driver")
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.Len(t, users.users, 1)
		for _, u := range users.users {
			assert.Equal(t, "New Guy", u.Name)
		}
	})

	t.Run("bad role 422s", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeUserStore(ui, newFakeUserStore(), newFakeAssignmentStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		w := post(mux, "New Guy", "newguy2@test.com", "longenoughpassword", "superadmin")
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	})

	t.Run("invalid email 422s without creating", func(t *testing.T) {
		ui := newTestAdminUI(t)
		users := newFakeUserStore()
		wireFakeUserStore(ui, users, newFakeAssignmentStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		w := post(mux, "New Guy", "newguy@", "longenoughpassword", "driver")
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "email is not valid")
		assert.Contains(t, w.Body.String(), `value="newguy@"`)
		assert.Empty(t, users.users)
	})

	t.Run("duplicate email 422s", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeUserStore(ui, newFakeUserStore(store.UserResponse{ID: 1, Name: "Existing", Email: "dupe@test.com", Role: "driver", Active: true}), newFakeAssignmentStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		w := post(mux, "New Guy", "dupe@test.com", "longenoughpassword", "driver")
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "email already exists")
	})

	t.Run("success redirects with flash", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeUserStore(ui, newFakeUserStore(), newFakeAssignmentStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		w := post(mux, "New Guy", "newguy3@test.com", "longenoughpassword", "driver")
		require.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/users", w.Header().Get("Location"))
		found := false
		for _, c := range w.Result().Cookies() {
			if c.Name == flashCookieName {
				assert.Equal(t, "user_created", c.Value)
				found = true
			}
		}
		assert.True(t, found, "expected user_created flash cookie")
	})
}

// TestUserEditPage covers rendering the edit form for a known user
// (including the assignments section) and 404ing for an unknown one.
func TestUserEditPage(t *testing.T) {
	t.Run("known id renders form with values and assignments", func(t *testing.T) {
		ui := newTestAdminUI(t)
		users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: "admin", Active: true})
		assignments := newFakeAssignmentStore()
		_, err := assignments.CreateAssignment(context.Background(), 1, "bus-1")
		require.NoError(t, err)
		wireFakeUserStore(ui, users, assignments)
		wireFakeVehicleStore(ui, newFakeVehicleStore(
			store.VehicleResponse{ID: "bus-1", Label: "Bus One", Active: true},
			store.VehicleResponse{ID: "bus-2", Label: "Bus Two", Active: true},
			store.VehicleResponse{ID: "bus-3", Label: "Retired Bus", Active: false},
		))
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		req := httptest.NewRequest(http.MethodGet, "/admin/users/1/edit", nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		assert.Contains(t, body, "Ada Admin")
		assert.Contains(t, body, "Bus One", "currently-assigned vehicle should be listed")
		assert.Contains(t, body, "Bus Two", "unassigned active vehicle should be selectable")
		assert.NotContains(t, body, "Retired Bus", "inactive vehicles must not be offered for assignment")
		assert.Contains(t, body, "leave blank to keep the current one")
	})

	t.Run("unknown id 404s", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeUserStore(ui, newFakeUserStore(), newFakeAssignmentStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		req := httptest.NewRequest(http.MethodGet, "/admin/users/999/edit", nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code)
	})
}

// TestUserUpdate covers the edit POST's name/email/role update, the optional
// password path calling SetUserPasswordAndRevokeSessions, and validation.
func TestUserUpdate(t *testing.T) {
	postTo := func(mux *http.ServeMux, path string, values url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	t.Run("updates name/email/role without touching password", func(t *testing.T) {
		ui := newTestAdminUI(t)
		users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Old Name", Email: "old@test.com", Role: "driver", Active: true})
		wireFakeUserStore(ui, users, newFakeAssignmentStore())
		wireFakeVehicleStore(ui, newFakeVehicleStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		form := url.Values{"name": {"New Name"}, "email": {"new@test.com"}, "role": {"admin"}, "password": {""}}
		w := postTo(mux, "/admin/users/1", form)
		require.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/admin/users", w.Header().Get("Location"))
		assert.Equal(t, "New Name", users.users[1].Name)
		assert.Equal(t, "new@test.com", users.users[1].Email)
		assert.Equal(t, "admin", users.users[1].Role)
		assert.Empty(t, users.passwordUpdates, "password must not be touched when the field is blank")
	})

	t.Run("name of only spaces 422s without updating", func(t *testing.T) {
		ui := newTestAdminUI(t)
		users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Old Name", Email: "old@test.com", Role: "driver", Active: true})
		wireFakeUserStore(ui, users, newFakeAssignmentStore())
		wireFakeVehicleStore(ui, newFakeVehicleStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		form := url.Values{"name": {"   "}, "email": {"old@test.com"}, "role": {"driver"}, "password": {""}}
		w := postTo(mux, "/admin/users/1", form)
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "name is required")
		assert.Equal(t, "Old Name", users.users[1].Name)
	})

	t.Run("name is saved without the spaces around it", func(t *testing.T) {
		ui := newTestAdminUI(t)
		users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Old Name", Email: "old@test.com", Role: "driver", Active: true})
		wireFakeUserStore(ui, users, newFakeAssignmentStore())
		wireFakeVehicleStore(ui, newFakeVehicleStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		form := url.Values{"name": {"  New Name "}, "email": {"old@test.com"}, "role": {"driver"}, "password": {""}}
		w := postTo(mux, "/admin/users/1", form)
		require.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "New Name", users.users[1].Name)
	})

	t.Run("non-empty password also resets the password and revokes sessions", func(t *testing.T) {
		ui := newTestAdminUI(t)
		users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Old Name", Email: "old@test.com", Role: "driver", Active: true})
		wireFakeUserStore(ui, users, newFakeAssignmentStore())
		wireFakeVehicleStore(ui, newFakeVehicleStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		form := url.Values{"name": {"Old Name"}, "email": {"old@test.com"}, "role": {"driver"}, "password": {"newlongpassword"}}
		w := postTo(mux, "/admin/users/1", form)
		require.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "newlongpassword", users.passwordUpdates[1])
	})

	t.Run("short password 422s without updating", func(t *testing.T) {
		ui := newTestAdminUI(t)
		users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Old Name", Email: "old@test.com", Role: "driver", Active: true})
		wireFakeUserStore(ui, users, newFakeAssignmentStore())
		wireFakeVehicleStore(ui, newFakeVehicleStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		form := url.Values{"name": {"Old Name"}, "email": {"old@test.com"}, "role": {"driver"}, "password": {"short"}}
		w := postTo(mux, "/admin/users/1", form)
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "password must be at least 8 characters")
		assert.Empty(t, users.passwordUpdates)
	})

	t.Run("invalid email 422s without updating", func(t *testing.T) {
		ui := newTestAdminUI(t)
		users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Old Name", Email: "old@test.com", Role: "driver", Active: true})
		wireFakeUserStore(ui, users, newFakeAssignmentStore())
		wireFakeVehicleStore(ui, newFakeVehicleStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		form := url.Values{"name": {"New Name"}, "email": {"new@ test.com"}, "role": {"driver"}, "password": {""}}
		w := postTo(mux, "/admin/users/1", form)
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "email is not valid")
		assert.Equal(t, "Old Name", users.users[1].Name)
		assert.Equal(t, "old@test.com", users.users[1].Email)
	})

	t.Run("unknown id 404s", func(t *testing.T) {
		ui := newTestAdminUI(t)
		wireFakeUserStore(ui, newFakeUserStore(), newFakeAssignmentStore())
		wireFakeVehicleStore(ui, newFakeVehicleStore())
		mux := http.NewServeMux()
		RegisterAdminUI(mux, ui)

		form := url.Values{"name": {"X"}, "email": {"x@test.com"}, "role": {"driver"}}
		w := postTo(mux, "/admin/users/999", form)
		assert.Equal(t, http.StatusNotFound, w.Code)
	})
}

// TestUserDeactivateActivate verifies both POST endpoints redirect with the
// correct flash and flip the active flag.
func TestUserDeactivateActivate(t *testing.T) {
	ui := newTestAdminUI(t)
	users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: "admin", Active: true})
	wireFakeUserStore(ui, users, newFakeAssignmentStore())
	// Two active admins so the last-active-admin guard permits deactivation
	// (fakeAdminStats returns the same count for every role).
	ui.stats = &fakeAdminStats{admins: 2}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	postTo := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	w := postTo("/admin/users/1/deactivate")
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/users", w.Header().Get("Location"))
	assert.False(t, users.users[1].Active)
	var flashed bool
	for _, c := range w.Result().Cookies() {
		if c.Name == flashCookieName && c.Value == "user_deactivated" {
			flashed = true
		}
	}
	assert.True(t, flashed, "expected user_deactivated flash")

	w = postTo("/admin/users/1/activate")
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.True(t, users.users[1].Active)
	flashed = false
	for _, c := range w.Result().Cookies() {
		if c.Name == flashCookieName && c.Value == "user_activated" {
			flashed = true
		}
	}
	assert.True(t, flashed, "expected user_activated flash")

	t.Run("unknown id 404s", func(t *testing.T) {
		w := postTo("/admin/users/999/deactivate")
		assert.Equal(t, http.StatusNotFound, w.Code)
	})

	// Activation skips the last-admin lookup, so its 404 can only come from
	// the store call itself.
	t.Run("unknown id 404s on activate", func(t *testing.T) {
		w := postTo("/admin/users/999/activate")
		assert.Equal(t, http.StatusNotFound, w.Code)
	})
}

// TestUserDeactivateLastAdminBlocked verifies the lockout guard: deactivating
// the only active admin is refused (422) and the account stays active, since
// no active admin would be able to sign in afterwards and ADMIN_BOOTSTRAP
// doesn't recreate an admin while a deactivated one still exists.
func TestUserDeactivateLastAdminBlocked(t *testing.T) {
	ui := newTestAdminUI(t)
	users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: "admin", Active: true})
	wireFakeUserStore(ui, users, newFakeAssignmentStore())
	ui.stats = &fakeAdminStats{admins: 1} // exactly one active admin
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodPost, "/admin/users/1/deactivate", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Contains(t, w.Body.String(), "cannot deactivate the last active admin")
	assert.True(t, users.users[1].Active, "the last active admin must stay active")
}

// TestUserUpdateLastAdminDemotionBlocked verifies the matching guard on the
// edit form: demoting the only active admin to driver 422s with the form
// error rather than leaving the deployment with no active admin.
func TestUserUpdateLastAdminDemotionBlocked(t *testing.T) {
	ui := newTestAdminUI(t)
	users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: "admin", Active: true})
	wireFakeUserStore(ui, users, newFakeAssignmentStore())
	wireFakeVehicleStore(ui, newFakeVehicleStore())
	ui.stats = &fakeAdminStats{admins: 1} // exactly one active admin
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	form := url.Values{"name": {"Ada Admin"}, "email": {"ada@test.com"}, "role": {"driver"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/users/1", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Contains(t, w.Body.String(), "cannot demote the last active admin")
	assert.Equal(t, "admin", users.users[1].Role, "the last active admin must keep the admin role")
}

// TestUserAssignUnassignVehicle covers the assign/unassign POST endpoints:
// both redirect back to the edit page with the appropriate flash.
func TestUserAssignUnassignVehicle(t *testing.T) {
	ui := newTestAdminUI(t)
	users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: "admin", Active: true})
	assignments := newFakeAssignmentStore()
	wireFakeUserStore(ui, users, assignments)
	wireFakeVehicleStore(ui, newFakeVehicleStore(store.VehicleResponse{ID: "bus-1", Label: "Bus One", Active: true}))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	form := url.Values{"vehicle_id": {"bus-1"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/users/1/vehicles", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/users/1/edit", w.Header().Get("Location"))
	assert.True(t, assignments.byUser[1]["bus-1"])
	var flashed bool
	for _, c := range w.Result().Cookies() {
		if c.Name == flashCookieName && c.Value == "vehicle_assigned" {
			flashed = true
		}
	}
	assert.True(t, flashed, "expected vehicle_assigned flash")

	req = httptest.NewRequest(http.MethodPost, "/admin/users/1/vehicles/bus-1/remove", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/users/1/edit", w.Header().Get("Location"))
	assert.False(t, assignments.byUser[1]["bus-1"])
	flashed = false
	for _, c := range w.Result().Cookies() {
		if c.Name == flashCookieName && c.Value == "vehicle_unassigned" {
			flashed = true
		}
	}
	assert.True(t, flashed, "expected vehicle_unassigned flash")
}

// TestUserUnassignVehicle_TripRunning: removing a vehicle the driver is on a
// trip on keeps it and sends the admin back to the edit page told to end the
// trip, rather than a 500.
func TestUserUnassignVehicle_TripRunning(t *testing.T) {
	ui := newTestAdminUI(t)
	users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: "admin", Active: true})
	assignments := newFakeAssignmentStore()
	assignments.byUser[1] = map[string]bool{"bus-1": true}
	assignments.deleteErr = store.ErrAssignmentInUse
	wireFakeUserStore(ui, users, assignments)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodPost, "/admin/users/1/vehicles/bus-1/remove", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/users/1/edit", w.Header().Get("Location"))
	assert.True(t, assignments.byUser[1]["bus-1"])
	var flashed bool
	for _, c := range w.Result().Cookies() {
		if c.Name == flashCookieName && c.Value == "unassign_on_trip" {
			flashed = true
		}
	}
	assert.True(t, flashed, "expected unassign_on_trip flash")
}

// TestUserAssignVehicle_AlreadyAssigned verifies that a double-submit (or a
// race with another admin) — CreateAssignment returning ErrAssignmentExists
// — redirects back to the edit page like the happy path, rather than
// surfacing a raw 500. No flash is expected since nothing changed.
func TestUserAssignVehicle_AlreadyAssigned(t *testing.T) {
	ui := newTestAdminUI(t)
	users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: "admin", Active: true})
	assignments := newFakeAssignmentStore()
	_, err := assignments.CreateAssignment(context.Background(), 1, "bus-1")
	require.NoError(t, err)
	wireFakeUserStore(ui, users, assignments)
	wireFakeVehicleStore(ui, newFakeVehicleStore(store.VehicleResponse{ID: "bus-1", Label: "Bus One", Active: true}))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	form := url.Values{"vehicle_id": {"bus-1"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/users/1/vehicles", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/users/1/edit", w.Header().Get("Location"))
	assert.True(t, assignments.byUser[1]["bus-1"], "assignment should still be present")
	for _, c := range w.Result().Cookies() {
		assert.NotEqual(t, flashCookieName, c.Name, "no flash expected when the assignment already existed")
	}
}

// TestUserAssignVehicle_UnknownVehicle verifies that CreateAssignment
// returning ErrVehicleNotFoundFK (an FK violation on a vehicle id that
// doesn't exist) 404s rather than surfacing a raw 500.
func TestUserAssignVehicle_UnknownVehicle(t *testing.T) {
	ui := newTestAdminUI(t)
	users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Ada Admin", Email: "ada@test.com", Role: "admin", Active: true})
	assignments := newFakeAssignmentStore()
	assignments.missingVehicle["ghost-bus"] = true
	wireFakeUserStore(ui, users, assignments)
	wireFakeVehicleStore(ui, newFakeVehicleStore())
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	form := url.Values{"vehicle_id": {"ghost-bus"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/users/1/vehicles", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.False(t, assignments.byUser[1]["ghost-bus"])
}

// TestUserAssignVehicle_DeletedAccount verifies that assigning a vehicle to an
// account deleted since its page was loaded 404s rather than surfacing a raw
// 500.
func TestUserAssignVehicle_DeletedAccount(t *testing.T) {
	ui := newTestAdminUI(t)
	assignments := newFakeAssignmentStore()
	assignments.missingUser[7] = true
	wireFakeUserStore(ui, newFakeUserStore(), assignments)
	wireFakeVehicleStore(ui, newFakeVehicleStore(store.VehicleResponse{ID: "bus-1", Active: true}))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	w := postAdminForm(t, mux, "/admin/users/7/vehicles", url.Values{"vehicle_id": {"bus-1"}}.Encode())

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Empty(t, assignments.byUser[7])
}

// TestTripsPageRendersRealTrips verifies the trips table renders a seeded
// trip's vehicle label, driver name, start and end times on the page's clock
// (UTC with no schedule loaded), duration, and a link to the trip's page, and
// that the old mock data is gone.
func TestTripsPageRendersRealTrips(t *testing.T) {
	ui := newTestAdminUI(t)
	start := time.Date(2026, 1, 2, 7, 0, 0, 0, time.UTC)
	end := time.Date(2026, 1, 2, 8, 45, 0, 0, time.UTC)
	fake := &apitest.FakeTripLister{Trips: []model.TripSummary{
		{ID: 42, VehicleID: "bus-1", VehicleLabel: "Bus One", UserID: 7, DriverName: "Asha Patel", RouteID: "12", GtfsTripID: "trip-99", StartTime: start, EndTime: &end, Status: "completed"},
	}}
	ui.trips = fake
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/trips", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "Bus One")
	assert.Contains(t, body, "Asha Patel")
	assert.Contains(t, body, "12")
	assert.Contains(t, body, "trip-99")
	assert.Contains(t, body, "Times are UTC time.")
	assert.Contains(t, body, `data-label="Started">07:00<span class="sub hide-phone">2 Jan`)
	assert.Contains(t, body, `08:45<span class="sub">1 h 45 min</span>`)
	assert.Contains(t, body, `<span class="route">12</span>`, "a route the schedule does not have goes by its id")
	assert.Contains(t, body, `<span class="muted">Completed</span>`)
	assert.Contains(t, body, `href="/admin/trips/42"`)
	assert.NotContains(t, body, "T001", "mock data must be gone")
	assert.NotContains(t, body, "Tom Hiddlestone", "mock data must be gone")
}

// TestTripsPageActiveTripHasNoEndOrDuration verifies an active trip (nil
// EndTime) says how long it has run so far in place of an end time, rather
// than zero values.
func TestTripsPageActiveTripHasNoEndOrDuration(t *testing.T) {
	ui := newTestAdminUI(t)
	start := time.Date(2026, 1, 2, 7, 0, 0, 0, time.UTC)
	fake := &apitest.FakeTripLister{Trips: []model.TripSummary{
		{ID: 43, VehicleID: "bus-2", VehicleLabel: "Bus Two", UserID: 8, DriverName: "Chris H", RouteID: "13", GtfsTripID: "trip-100", StartTime: start, EndTime: nil, Status: "active"},
	}}
	ui.trips = fake
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/trips", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, `data-label="Started">07:00<`)
	assert.Regexp(t, `<td class="hide-phone hide-md nowrap"><span class="muted">\d+ h( \d+ min)? so far</span></td>`, body)
	assert.Contains(t, body, `<span class="pill pill-ok">Running</span>`)
}

// TestTripsPageFilterPassthrough verifies status/vehicle_id/q/page query
// params are translated into the TripFilter passed to ListTrips, including
// the Limit:51/Offset math for page 2.
func TestTripsPageFilterPassthrough(t *testing.T) {
	ui := newTestAdminUI(t)
	fake := &apitest.FakeTripLister{}
	ui.trips = fake
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/trips?status=active&vehicle_id=bus-1&q=asha&page=2", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, model.TripFilter{Status: "active", VehicleID: "bus-1", Q: "asha", Limit: 51, Offset: 50}, fake.Captured)
}

// TestTripsPageBadStatusReturns400 verifies a status value outside
// ""/active/completed is rejected.
func TestTripsPageBadStatusReturns400(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.trips = &apitest.FakeTripLister{}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/trips?status=bogus", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestTripsPage_RejectsOverlongQuery verifies the trips list enforces the same
// length cap on q as the vehicles/users pages and JSON endpoint.
func TestTripsPage_RejectsOverlongQuery(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.trips = &apitest.FakeTripLister{}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	w := requestAdminPage(t, mux, "/admin/trips?q="+strings.Repeat("a", httpx.MaxFieldLength+1))

	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), fmt.Sprintf("Search must be at most %d characters", httpx.MaxFieldLength))
}

// TestTripsPageInvalidPageDefaultsToOne verifies a missing or non-numeric
// page param falls back to page 1 (Offset 0) rather than erroring.
func TestTripsPageInvalidPageDefaultsToOne(t *testing.T) {
	for _, page := range []string{"", "abc", "0", "-1"} {
		t.Run("page="+page, func(t *testing.T) {
			ui := newTestAdminUI(t)
			fake := &apitest.FakeTripLister{}
			ui.trips = fake
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)

			path := "/admin/trips"
			if page != "" {
				path += "?page=" + page
			}
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.AddCookie(admintest.CookieFor(t, "admin"))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, 0, fake.Captured.Offset)
		})
	}
}

// TestTripsPageHasMorePagination verifies a full page (51 rows returned for
// Limit:51) trims to 50 and shows a Next link, and that page 2 shows a
// Previous link back to page 1.
func TestTripsPageHasMorePagination(t *testing.T) {
	ui := newTestAdminUI(t)
	trips := make([]model.TripSummary, 51)
	for i := range trips {
		trips[i] = model.TripSummary{ID: int64(i + 1), VehicleID: "bus-1", VehicleLabel: "Bus One", DriverName: "Driver", RouteID: "1", GtfsTripID: "g1", StartTime: time.Now(), Status: "completed"}
	}
	fake := &apitest.FakeTripLister{Trips: trips}
	ui.trips = fake
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/trips", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "page=2")
	assert.NotContains(t, body, "Previous")

	req = httptest.NewRequest(http.MethodGet, "/admin/trips?page=2", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	body = w.Body.String()
	assert.Contains(t, body, "Previous")
	assert.Contains(t, body, "page=1")
}

// TestTripsPageEmptyState covers the empty-state row when no trips match.
func TestTripsPageEmptyState(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.trips = &apitest.FakeTripLister{}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/trips", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "No trips yet")
	assert.Contains(t, w.Body.String(), `<h2 class="h1">No trips are running</h2>`)
}

// TestTripsPageStoreErrorReturns500 verifies a ListTrips failure produces a
// 500 rather than a partially-rendered page.
func TestTripsPageStoreErrorReturns500(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.trips = &apitest.FakeTripLister{Err: errors.New("boom")}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/trips", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// TestTripsPageVehicleSelectActiveOnly verifies the vehicle filter dropdown
// is populated from active vehicles only.
func TestTripsPageVehicleSelectActiveOnly(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.trips = &apitest.FakeTripLister{}
	wireFakeVehicleStore(ui, newFakeVehicleStore(
		store.VehicleResponse{ID: "bus-1", Label: "Active Bus", Active: true},
		store.VehicleResponse{ID: "bus-2", Label: "Retired Bus", Active: false},
	))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/trips", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "Active Bus")
	assert.NotContains(t, body, "Retired Bus")
}

// TestTripsPageEndTripButtonOnActiveRowsOnly verifies the End trip form is
// offered on an active trip only: a completed trip has nothing to end.
func TestTripsPageEndTripButtonOnActiveRowsOnly(t *testing.T) {
	ui := newTestAdminUI(t)
	start := time.Date(2026, 1, 2, 7, 0, 0, 0, time.UTC)
	end := time.Date(2026, 1, 2, 8, 45, 0, 0, time.UTC)
	ui.trips = &apitest.FakeTripLister{Trips: []model.TripSummary{
		{ID: 43, VehicleID: "bus-2", VehicleLabel: "Bus Two", UserID: 8, DriverName: "Chris H", StartTime: start, Status: "active"},
		{ID: 42, VehicleID: "bus-1", VehicleLabel: "Bus One", UserID: 7, DriverName: "Asha Patel", StartTime: start, EndTime: &end, Status: "completed"},
	}}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodGet, "/admin/trips", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, `<form method="post" action="/admin/trips/43/end" data-confirm="End this trip?" data-confirm-text="Do this only when the driver's phone cannot end it. The driver can then start a new trip." data-confirm-ok="End trip">`)
	assert.NotContains(t, body, `action="/admin/trips/42/end"`)
	assert.Equal(t, 1, strings.Count(body, ">End trip</button>"))
}

// TestTripsPageShowsTripEndedFlash verifies the flash codes tripEnd sets
// render their text on the page it redirects to.
func TestTripsPageShowsTripEndedFlash(t *testing.T) {
	for code, text := range map[string]string{
		"trip_ended":         "Trip ended. The driver can start a new trip.",
		"trip_already_ended": "That trip had already ended.",
	} {
		t.Run(code, func(t *testing.T) {
			ui := newTestAdminUI(t)
			ui.trips = &apitest.FakeTripLister{}
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)

			req := httptest.NewRequest(http.MethodGet, "/admin/trips", nil)
			req.AddCookie(admintest.CookieFor(t, "admin"))
			req.AddCookie(&http.Cookie{Name: flashCookieName, Value: code})
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			assert.Contains(t, w.Body.String(), text)
		})
	}
}

// postTripEnd submits the Trips page's End trip form for id as an admin, with
// tracker as the feed.
func postTripEnd(t *testing.T, ender store.TripByIDEnder, tracker *tracking.Tracker, id string) *httptest.ResponseRecorder {
	t.Helper()
	ui := newTestAdminUI(t)
	ui.tripEnder = ender
	ui.tracker = tracker
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	req := httptest.NewRequest(http.MethodPost, "/admin/trips/"+id+"/end", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

// flashCodeSet returns the flash code w sets, or "" if it sets none.
func flashCodeSet(w *httptest.ResponseRecorder) string {
	for _, c := range w.Result().Cookies() {
		if c.Name == flashCookieName {
			return c.Value
		}
	}
	return ""
}

// TestTripEnd_EndsTrip verifies the success path flashes and redirects back
// to the Trips page, and logs the admin who ended the trip.
// Not safe for t.Parallel(); uses global logger.
func TestTripEnd_EndsTrip(t *testing.T) {
	fake := &apitest.FakeTripByIDEnder{Trip: &model.TripSummary{ID: 5, VehicleID: "bus-1", UserID: 7, Status: "completed"}}

	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })

	w := postTripEnd(t, fake, apitest.NewTestTracker(t), "5")

	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/trips", w.Header().Get("Location"))
	assert.Equal(t, "trip_ended", flashCodeSet(w))
	assert.Equal(t, int64(5), fake.ID)
	assert.Contains(t, logs.String(), `msg="admin ended trip"`)
	assert.Contains(t, logs.String(), "trip_id=5")
	assert.Contains(t, logs.String(), "admin_sub=9")
}

// TestTripEnd_AlreadyEnded verifies a trip that ended before the click (a
// stale page, or the driver ended it) is reported, not treated as an error.
func TestTripEnd_AlreadyEnded(t *testing.T) {
	w := postTripEnd(t, &apitest.FakeTripByIDEnder{Err: store.ErrTripNotActive}, apitest.NewTestTracker(t), "5")

	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/admin/trips", w.Header().Get("Location"))
	assert.Equal(t, "trip_already_ended", flashCodeSet(w))
}

func TestTripEnd_NoSuchTrip(t *testing.T) {
	w := postTripEnd(t, &apitest.FakeTripByIDEnder{Err: store.ErrTripNotFound}, apitest.NewTestTracker(t), "999")

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Empty(t, flashCodeSet(w))
}

func TestTripEnd_InvalidID(t *testing.T) {
	for _, id := range []string{"abc", "0", "-1"} {
		t.Run(id, func(t *testing.T) {
			fake := &apitest.FakeTripByIDEnder{}
			w := postTripEnd(t, fake, apitest.NewTestTracker(t), id)

			assert.Equal(t, http.StatusNotFound, w.Code)
			assert.Zero(t, fake.Calls, "the store must not be asked to end trip %q", id)
		})
	}
}

func TestTripEnd_StoreError(t *testing.T) {
	w := postTripEnd(t, &apitest.FakeTripByIDEnder{Err: errors.New("connection refused")}, apitest.NewTestTracker(t), "5")

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "connection refused")
	assert.Empty(t, flashCodeSet(w))
}

// TestTripEnd_RemovesFromFeed verifies the ended trip's vehicle leaves the
// feed now rather than when its last report goes stale, and no other vehicle
// goes with it.
func TestTripEnd_RemovesFromFeed(t *testing.T) {
	tracker := apitest.NewTestTracker(t, "bus-1", "bus-2")
	fake := &apitest.FakeTripByIDEnder{Trip: &model.TripSummary{ID: 5, VehicleID: "bus-1", UserID: 7, Status: "completed"}}

	w := postTripEnd(t, fake, tracker, "5")

	require.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, []string{"bus-2"}, apitest.FeedVehicleIDs(tracker))
}

// TestTripEnd_FailedEndLeavesFeed verifies an end that did not happen leaves
// the feed alone. A stale page can ask to end a trip the driver already
// ended, and the vehicle may be out on a new trip.
func TestTripEnd_FailedEndLeavesFeed(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"no such trip", store.ErrTripNotFound, http.StatusNotFound},
		{"already ended", store.ErrTripNotActive, http.StatusSeeOther},
		{"store error", errors.New("connection refused"), http.StatusInternalServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tracker := apitest.NewTestTracker(t, "bus-1")

			w := postTripEnd(t, &apitest.FakeTripByIDEnder{Err: tc.err}, tracker, "5")

			require.Equal(t, tc.wantStatus, w.Code)
			assert.Equal(t, []string{"bus-1"}, apitest.FeedVehicleIDs(tracker))
		})
	}
}

// TestVehiclesPageURL_PreservesFilters pins that every vehicle filter is
// threaded into the prev/next links. Without this, page 2 of a search
// silently drops the filter and shows unfiltered rows, and no other test
// notices.
func TestVehiclesPageURL_PreservesFilters(t *testing.T) {
	tests := []struct {
		name   string
		filter store.VehicleFilter
		page   int
		want   string
	}{
		{
			name: "no filters",
			page: 2,
			want: "/admin/vehicles?page=2",
		},
		{
			name:   "search term",
			filter: store.VehicleFilter{Q: "bus-10"},
			page:   3,
			want:   "/admin/vehicles?page=3&q=bus-10",
		},
		{
			name:   "agency tag",
			filter: store.VehicleFilter{AgencyTag: "nairobi"},
			page:   2,
			want:   "/admin/vehicles?agency_tag=nairobi&page=2",
		},
		{
			name:   "every filter at once",
			filter: store.VehicleFilter{IncludeInactive: true, AgencyTag: "nairobi", Q: "bus 10"},
			page:   4,
			want:   "/admin/vehicles?agency_tag=nairobi&include_inactive=1&page=4&q=bus+10",
		},
		{
			name:   "paging fields are not query params",
			filter: store.VehicleFilter{Q: "bus", Limit: 25, Offset: 50},
			page:   2,
			want:   "/admin/vehicles?page=2&q=bus",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, vehiclesPageURL(tt.filter, tt.page))
		})
	}
}

// TestUsersPageURL_PreservesFilters pins that every user filter is threaded
// into the prev/next links, for the same reason as the vehicle case above.
func TestUsersPageURL_PreservesFilters(t *testing.T) {
	tests := []struct {
		name   string
		filter store.UserFilter
		page   int
		want   string
	}{
		{
			name: "no filters",
			page: 2,
			want: "/admin/users?page=2",
		},
		{
			name:   "search term",
			filter: store.UserFilter{Q: "amina"},
			page:   3,
			want:   "/admin/users?page=3&q=amina",
		},
		{
			name:   "role",
			filter: store.UserFilter{Role: model.RoleDriver},
			page:   2,
			want:   "/admin/users?page=2&role=driver",
		},
		{
			name:   "every filter at once",
			filter: store.UserFilter{Role: model.RoleAdmin, Q: "carol n", ActiveOnly: true},
			page:   4,
			want:   "/admin/users?active=1&page=4&q=carol+n&role=admin",
		},
		{
			name:   "paging fields are not query params",
			filter: store.UserFilter{Q: "amina", Limit: 25, Offset: 50},
			page:   2,
			want:   "/admin/users?page=2&q=amina",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, usersPageURL(tt.filter, tt.page))
		})
	}
}

// TestVehiclesPage_Page2KeepsFilter renders page 2 of a filtered list and
// asserts the store was asked for the same filter, with only the offset
// moved on. The page-URL test above pins the links; this pins that a request
// arriving on those links still filters.
func TestVehiclesPage_Page2KeepsFilter(t *testing.T) {
	ui := newTestAdminUI(t)
	store := newFakeVehicleStore(seedVehicles(adminPageSize + 5)...)
	wireFakeVehicleStore(ui, store)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/vehicles?q=bus&agency_tag=nairobi&include_inactive=1&page=2")

	assert.Equal(t, "bus", store.gotFilter.Q, "q must survive to page 2")
	assert.Equal(t, "nairobi", store.gotFilter.AgencyTag, "agency_tag must survive to page 2")
	assert.True(t, store.gotFilter.IncludeInactive, "include_inactive must survive to page 2")
	assert.Equal(t, int32(adminPageOffset(2)), store.gotFilter.Offset, "only the offset should move")
	assert.Contains(t, body, `href="/admin/vehicles?agency_tag=nairobi&amp;include_inactive=1&amp;page=1&amp;q=bus"`,
		"the previous link must carry every filter back")
}

// TestUsersPage_Page2KeepsFilter is the user-list counterpart to
// TestVehiclesPage_Page2KeepsFilter.
func TestUsersPage_Page2KeepsFilter(t *testing.T) {
	ui := newTestAdminUI(t)
	store := newFakeUserStore(seedUsers(adminPageSize + 5)...)
	wireFakeUserStore(ui, store, newFakeAssignmentStore())
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/users?q=driver&role=driver&active=1&seen=recent&page=2")

	assert.Equal(t, "driver", store.gotFilter.Q, "q must survive to page 2")
	assert.Equal(t, model.RoleDriver, store.gotFilter.Role, "role must survive to page 2")
	assert.True(t, store.gotFilter.ActiveOnly, "active must survive to page 2")
	assert.Equal(t, model.UserSeenRecent, store.gotFilter.Seen, "seen must survive to page 2")
	assert.Equal(t, int32(adminPageOffset(2)), store.gotFilter.Offset, "only the offset should move")
	assert.Contains(t, body, `href="/admin/users?active=1&amp;page=1&amp;q=driver&amp;role=driver&amp;seen=recent"`,
		"the previous link must carry every filter back")
}

// TestVehiclesPage_FilterFormPrefills verifies the filter form renders the
// current values, so an operator refining a search doesn't have to retype it,
// and that the show/hide-deactivated toggle keeps the search in progress.
func TestVehiclesPage_FilterFormPrefills(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeVehicleStore(ui, newFakeVehicleStore(seedVehicles(3)...))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/vehicles?q=bus+10&agency_tag=nairobi")

	assert.Contains(t, body, `name="q" placeholder="Search id or label" value="bus 10"`)
	assert.Contains(t, body, `name="agency_tag" placeholder="Agency tag" value="nairobi"`)
	// html/template escapes the "+" that url.Values uses for the space.
	assert.Contains(t, body, `href="/admin/vehicles?agency_tag=nairobi&amp;include_inactive=1&amp;page=1&amp;q=bus&#43;10"`,
		"the show-deactivated toggle must keep the search in progress")
}

// TestUsersPage_FilterFormPrefills is the user-list counterpart to
// TestVehiclesPage_FilterFormPrefills, including the role select's
// selected option.
func TestUsersPage_FilterFormPrefills(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeUserStore(ui, newFakeUserStore(seedUsers(3)...), newFakeAssignmentStore())
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/users?q=amina&role=admin&seen=never")

	assert.Contains(t, body, `name="q" placeholder="Search name or email" value="amina"`)
	assert.Contains(t, body, `<option value="never" selected>No sign-in recorded</option>`)
	assert.Contains(t, body, `<a href="/admin/users?page=1&amp;q=amina&amp;role=admin&amp;seen=never" aria-current="true">Admins</a>`,
		"the role control must show the active filter")
	assert.Contains(t, body, `<a href="/admin/users?page=1&amp;q=amina&amp;seen=never">Everyone</a>`,
		"another role keeps the search and activity filter")
	assert.Contains(t, body, `<input type="hidden" name="role" value="admin">`,
		"a new search keeps the role")
	assert.Contains(t, body, `href="/admin/users?active=1&amp;page=1&amp;q=amina&amp;role=admin&amp;seen=never"`,
		"the hide-deactivated toggle must keep the search in progress")
}

// TestListPages_TrimTheSearch: a pasted search often carries a space at either
// end, and the vehicle, user and trip lists search for what is between them.
// The agency tag and the route id are typed too.
func TestListPages_TrimTheSearch(t *testing.T) {
	ui := newTestAdminUI(t)
	vehicles := newFakeVehicleStore(seedVehicles(3)...)
	wireFakeVehicleStore(ui, vehicles)
	users := newFakeUserStore(seedUsers(3)...)
	wireFakeUserStore(ui, users, newFakeAssignmentStore())
	trips := &apitest.FakeTripLister{}
	ui.trips = trips
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	getAdminPage(t, mux, "/admin/vehicles?q=+bus+10+&agency_tag=+nairobi+")
	assert.Equal(t, "bus 10", vehicles.gotFilter.Q)
	assert.Equal(t, "nairobi", vehicles.gotFilter.AgencyTag)
	getAdminPage(t, mux, "/admin/users?q=+amina+")
	assert.Equal(t, "amina", users.gotFilter.Q)
	getAdminPage(t, mux, "/admin/trips?q=+t-41+&route_id=+R1+")
	assert.Equal(t, "t-41", trips.Captured.Q)
	assert.Equal(t, "R1", trips.Captured.RouteID)
}

// TestVehiclesPage_RejectsOverlongQuery verifies the page enforces the same
// length cap on q as the JSON endpoint, rather than passing an unbounded
// search string through to Postgres.
func TestVehiclesPage_RejectsOverlongQuery(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeVehicleStore(ui, newFakeVehicleStore(seedVehicles(3)...))
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	w := requestAdminPage(t, mux, "/admin/vehicles?q="+strings.Repeat("a", httpx.MaxFieldLength+1))

	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), fmt.Sprintf("Search must be at most %d characters", httpx.MaxFieldLength))
}

// TestUsersPage_RejectsInvalidFilters verifies the user list rejects a role
// it could never store and an over-long search string, rather than silently
// ignoring either.
func TestUsersPage_RejectsInvalidFilters(t *testing.T) {
	ui := newTestAdminUI(t)
	wireFakeUserStore(ui, newFakeUserStore(seedUsers(3)...), newFakeAssignmentStore())
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	tests := []struct {
		name  string
		query string
		want  string
	}{
		{name: "unknown role", query: "?role=superuser", want: "role must be driver, admin or viewer"},
		{name: "invalid activity", query: "?seen=all", want: "seen must be never, recent or older"},
		{
			name:  "q one past the maximum length",
			query: "?q=" + strings.Repeat("a", httpx.MaxFieldLength+1),
			want:  fmt.Sprintf("Search must be at most %d characters", httpx.MaxFieldLength),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := requestAdminPage(t, mux, "/admin/users"+tt.query)

			require.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, w.Body.String(), tt.want)
		})
	}
}

// adminUIWithFailingRevocation wires an AdminUI over one active driver whose
// session-ending store calls fail.
func adminUIWithFailingRevocation(t *testing.T) *http.ServeMux {
	t.Helper()
	ui := newTestAdminUI(t)
	users := newFakeUserStore(store.UserResponse{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "driver", Active: true})
	users.revokeErr = errors.New("database unavailable")
	wireFakeUserStore(ui, users, newFakeAssignmentStore())
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	return mux
}

// TestAdminUI_PasswordResetFailureIs500 is the admin UI half of the
// stolen-phone case: an admin told the reset succeeded, while the stolen
// token still refreshes, is worse off than one told it failed.
func TestAdminUI_PasswordResetFailureIs500(t *testing.T) {
	mux := adminUIWithFailingRevocation(t)

	form := url.Values{
		"name": {"Alice"}, "email": {"alice@example.com"},
		"role": {"driver"}, "password": {"new-password"},
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/users/1", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), serverErrorTitle)
}

// TestAdminUI_DeactivateFailureIs500 pins the same for deactivation, so a
// failed revocation never reaches the "user deactivated" flash.
func TestAdminUI_DeactivateFailureIs500(t *testing.T) {
	mux := adminUIWithFailingRevocation(t)

	req := httptest.NewRequest(http.MethodPost, "/admin/users/1/deactivate", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), serverErrorTitle)
}

func TestReloadURL(t *testing.T) {
	for _, tc := range []struct{ target, want string }{
		{"/admin/alerts", "/admin/alerts"},
		{"/admin/alerts?page=2&kind=off_route", "/admin/alerts?kind=off_route&page=2"},
		{"/admin/alerts?kind=a'b", "/admin/alerts?kind=a%27b"},
	} {
		assert.Equal(t, tc.want, reloadURL(httptest.NewRequest(http.MethodGet, tc.target, nil)), tc.target)
	}
}
