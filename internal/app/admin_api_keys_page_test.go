package app

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureLogs points the default logger at a buffer for the rest of the test.
// Not safe for t.Parallel(); uses global logger.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })
	return &logs
}

// apiKeyCountingStore is a admintest.NoopStore that counts the key writes that reach
// it, for the tests that drive the whole production handler.
type apiKeyCountingStore struct {
	admintest.NoopStore
	created     int
	deactivated int
}

func (s *apiKeyCountingStore) CreateAPIKey(_ context.Context, name, keyHash string) (*model.APIKey, error) {
	s.created++
	return &model.APIKey{ID: 1, Name: name, KeyHash: keyHash, Active: true}, nil
}

func (s *apiKeyCountingStore) DeactivateAPIKey(_ context.Context, _ int64) error {
	s.deactivated++
	return nil
}

// newAPIKeysHandler builds the production handler, CSRF protection included,
// over a store that counts key writes.
func newAPIKeysHandler(t *testing.T) (http.Handler, *apiKeyCountingStore) {
	t.Helper()
	store := &apiKeyCountingStore{}
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	h, err := newHandler(store, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(), admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)
	return h, store
}

// TestAPIKeyRoutes_CrossOriginPostRefused verifies both writes sit behind the
// handler's CSRF protection: a signed-in admin's browser posting from another
// site is refused before the store is reached, and the same request from the
// admin UI itself goes through, so the refusal is the protection's and not
// some other failure.
func TestAPIKeyRoutes_CrossOriginPostRefused(t *testing.T) {
	routes := []struct {
		path       string
		body       string
		wantStatus int
	}{
		{"/admin/api-keys", "name=OneBusAway", http.StatusOK},
		{"/admin/api-keys/1/deactivate", "", http.StatusSeeOther},
	}
	crossOrigin := []struct {
		name   string
		header string
		value  string
	}{
		{"cross-site fetch metadata", "Sec-Fetch-Site", "cross-site"},
		{"foreign origin", "Origin", "https://evil.example"},
	}

	for _, route := range routes {
		for _, tc := range crossOrigin {
			t.Run(tc.name+" "+route.path, func(t *testing.T) {
				h, store := newAPIKeysHandler(t)

				req := httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.body))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set(tc.header, tc.value)
				req.AddCookie(admintest.CookieFor(t, "admin"))
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)

				assert.Equal(t, http.StatusForbidden, w.Code)
				assert.Zero(t, store.created+store.deactivated, "a refused request must not reach the store")
				assert.Empty(t, admintest.RawAPIKeyPattern.FindString(w.Body.String()))
			})
		}

		t.Run("same origin "+route.path, func(t *testing.T) {
			h, store := newAPIKeysHandler(t)

			req := httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.body))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.AddCookie(admintest.CookieFor(t, "admin"))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			assert.Equal(t, route.wantStatus, w.Code)
			assert.Equal(t, 1, store.created+store.deactivated)
		})
	}
}

// TestAPIKeyRoutes_SignedOutGoToLogin verifies none of the three routes does
// anything without an admin session: no session and a driver's session are
// both sent to the sign-in page, and neither write reaches the store.
func TestAPIKeyRoutes_SignedOutGoToLogin(t *testing.T) {
	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/admin/api-keys", ""},
		{http.MethodPost, "/admin/api-keys", "name=OneBusAway"},
		{http.MethodPost, "/admin/api-keys/1/deactivate", ""},
	}

	for _, route := range routes {
		for _, session := range []string{"none", "driver"} {
			t.Run(session+" "+route.method+" "+route.path, func(t *testing.T) {
				h, store := newAPIKeysHandler(t)

				req := httptest.NewRequest(route.method, route.path, strings.NewReader(route.body))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if session != "none" {
					req.AddCookie(admintest.CookieFor(t, session))
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)

				assert.Equal(t, http.StatusSeeOther, w.Code)
				assert.Equal(t, admintest.LoginLocation(route.method, route.path), w.Header().Get("Location"))
				assert.Zero(t, store.created+store.deactivated, "a request without an admin session must not reach the store")
				assert.NotContains(t, w.Body.String(), "API keys")
			})
		}
	}
}
