package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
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

// TestAuditLog_ThroughTheServer is the whole path against the database: an
// admin changes a vehicle through the JSON API and through the admin pages,
// each change is recorded against them with the address their request came
// from, and the Audit log page shows both.
func TestAuditLog_ThroughTheServer(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	adminUser, err := store.CreateUser(ctx, "Ops", "aud-ops@example.org", "a-password", model.RoleAdmin)
	require.NoError(t, err)
	token, err := authtest.GenerateJWT(&model.User{ID: adminUser.ID, Email: adminUser.Email, Role: model.RoleAdmin}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	session, err := authtest.GenerateJWT(&model.User{ID: adminUser.ID, Email: adminUser.Email, Role: model.RoleAdmin}, authtest.TestSecret, auth.SessionLifetime)
	require.NoError(t, err)

	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(serverStore{store, &admintest.NoopStore{}}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{Enabled: true, TrustProxy: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(store, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/vehicles", strings.NewReader(`{"id":"aud-api","label":"From the API"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Forwarded-For", "198.51.100.21")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	req = httptest.NewRequest(http.MethodPost, "/admin/vehicles", strings.NewReader("id=aud-page&label=From+the+page"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-For", "198.51.100.22")
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())

	actor := adminUser.ID
	entries, err := store.ListAuditEntries(ctx, audit.AuditFilter{ActorID: &actor, Limit: 10})
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, []string{"aud-page 198.51.100.22", "aud-api 198.51.100.21"},
		[]string{entries[0].ObjectID + " " + entries[0].ActorIP, entries[1].ObjectID + " " + entries[1].ActorIP})
	for _, e := range entries {
		assert.Equal(t, "aud-ops@example.org", e.ActorEmail)
		assert.Equal(t, audit.AuditCreate, e.Action)
	}

	req = httptest.NewRequest(http.MethodGet, "/admin/audit?actor="+storetest.IDText(adminUser.ID), nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "What aud-ops@example.org did")
	assert.Contains(t, body, `Added vehicle <a href="/admin/audit?id=aud-page&amp;type=vehicle">From the page</a>`)
	assert.Contains(t, body, `Added vehicle <a href="/admin/audit?id=aud-api&amp;type=vehicle">From the API</a>`)

	_, err = store.Pool().Exec(ctx, `
		INSERT INTO audit_log (at, actor_id, actor_email, actor_ip, object_type, object_id, action)
		VALUES ('2025-11-20T00:00:00Z', $1, 'aud-ops@example.org', '', 'vehicle', 'in-range', 'update'),
		       ('2025-11-21T00:00:00Z', $1, 'aud-ops@example.org', '', 'vehicle', 'out-of-range', 'update')
	`, actor)
	require.NoError(t, err)

	query := "?type=vehicle&actor=" + storetest.IDText(actor) + "&from=2025-11-20&through=2025-11-20"
	req = httptest.NewRequest(http.MethodGet, "/admin/audit"+query, nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "in-range")
	assert.NotContains(t, w.Body.String(), "out-of-range")
	assert.NotContains(t, w.Body.String(), "aud-page")

	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit"+query, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"object_id":"in-range"`)
	assert.NotContains(t, w.Body.String(), `"object_id":"out-of-range"`)
}

// TestAuditLog_AnAdminsNewEmail: an admin who changes their own email stays
// signed in with the session that carries the old one, and the changes they
// make are recorded, and listed, under the new one.
func TestAuditLog_AnAdminsNewEmail(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	adminUser, err := store.CreateUser(ctx, "Ops", "aud-ops@example.org", "a-password", model.RoleAdmin)
	require.NoError(t, err)
	session, err := authtest.GenerateJWT(&model.User{ID: adminUser.ID, Email: adminUser.Email, Role: model.RoleAdmin}, authtest.TestSecret, auth.SessionLifetime)
	require.NoError(t, err)

	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(serverStore{store, &admintest.NoopStore{}}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(store, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)
	serve := func(method, path, form string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	w := serve(http.MethodPost, "/admin/users/"+storetest.IDText(adminUser.ID), "name=Ops&email=aud-ops-new%40example.org&role=admin")
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	w = serve(http.MethodPost, "/admin/vehicles", "id=aud-page&label=After")
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String(), "the email change left the session signed in")

	actor := adminUser.ID
	entries, err := store.ListAuditEntries(ctx, audit.AuditFilter{ActorID: &actor, Limit: 10})
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, []string{"aud-page", storetest.IDText(adminUser.ID)}, []string{entries[0].ObjectID, entries[1].ObjectID})
	for _, e := range entries {
		assert.Equal(t, "aud-ops-new@example.org", e.ActorEmail)
	}

	w = serve(http.MethodGet, "/admin/audit?actor="+storetest.IDText(adminUser.ID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "What aud-ops-new@example.org did")
}
