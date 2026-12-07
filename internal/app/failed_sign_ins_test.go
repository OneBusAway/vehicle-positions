package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAuditLog_FailedSignInsThroughTheServer is the whole path against the
// database: wrong passwords both ways in, read back on the page and through
// the API, with nothing that was typed kept.
func TestAuditLog_FailedSignInsThroughTheServer(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	adminUser, err := store.CreateUser(ctx, "Ana Diaz", "aud-ana@example.org", admintest.SessionPassword, model.RoleAdmin)
	require.NoError(t, err)
	_, err = store.CreateUser(ctx, "Dee Driver", "aud-dee@example.org", admintest.SessionPassword, model.RoleDriver)
	require.NoError(t, err)

	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	adminLL := auth.NewLoginRateLimiter()
	t.Cleanup(adminLL.Stop)
	recorder := auth.NewFailedSignInRecorder(store, time.Now, nil)
	t.Cleanup(recorder.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(serverStore{store, recorder}, tracker, nil, ll, adminLL, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{Enabled: true, TrustProxy: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(store, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	const typed = "Tr0ub4dor-typed"
	tryAPI := func(email string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"`+email+`","password":"`+typed+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", "198.51.100.51")
		require.Equal(t, http.StatusUnauthorized, serve(req).Code)
	}
	trySite := func(email string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(url.Values{"email": {email}, "password": {typed}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Forwarded-For", "198.51.100.52")
		require.Equal(t, http.StatusUnauthorized, serve(req).Code)
	}

	mark := storetest.LastAuditID(t, store)
	tryAPI("AUD-ana@example.org")
	for range 3 {
		trySite("AUD-ana@example.org")
	}
	for _, email := range []string{"aud-dee@example.org", "aud-ghost@example.org", typed + "@example.org"} {
		tryAPI(email)
		trySite(email)
	}
	recorder.Stop()

	got := make([]string, 0)
	for _, r := range storetest.AuditRowsAfter(t, store, mark) {
		assert.Nil(t, r.ActorID)
		assert.Empty(t, r.ActorEmail)
		assert.Equal(t, storetest.IDText(adminUser.ID), r.ObjectID)
		got = append(got, r.ActorIP+" "+r.Action+" "+r.After)
	}
	assert.Equal(t, []string{
		`198.51.100.51 sign_in_failed {"via": "api", "attempts": 1}`,
		`198.51.100.52 sign_in_failed {"via": "admin", "attempts": 1}`,
		`198.51.100.52 sign_in_failed {"via": "admin", "attempts": 2}`,
	}, got)
	var kept int
	require.NoError(t, store.Pool().QueryRow(ctx, `SELECT count(*) FROM audit_log a WHERE a::text ILIKE '%Tr0ub4dor%'`).Scan(&kept))
	assert.Zero(t, kept, "nothing typed is kept")

	session, err := authtest.GenerateJWT(&model.User{ID: adminUser.ID, Email: adminUser.Email, Role: model.RoleAdmin}, authtest.TestSecret, auth.SessionLifetime)
	require.NoError(t, err)
	read := func(path string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
		w := serve(req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return w.Body.String()
	}
	query := "?type=session&id=" + storetest.IDText(adminUser.ID)
	page := read("/admin/audit" + query)
	assert.Contains(t, page, "Sign-ins for Ana Diaz")
	assert.Contains(t, page, "2 failed sign-ins as <a")
	assert.Contains(t, page, `<span class="muted">Unknown</span><span class="sub num">198.51.100.52</span>`)
	api := read("/api/v1/admin/audit" + query)
	assert.Contains(t, api, `"actor_id":null,"actor_email":"","actor_ip":"198.51.100.52"`)
	assert.Contains(t, read("/api/v1/admin/audit?actor="+storetest.IDText(adminUser.ID)), `"entries":[]`, "no one knows they were this admin's")
}
