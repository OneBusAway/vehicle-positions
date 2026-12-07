package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// TestAuditAPI_Gates sends GET /api/v1/admin/audit through the whole server:
// no token is a 401, a driver's a 403, and an admin's and a viewer's are
// answered, the address in the admin's only.
func TestAuditAPI_Gates(t *testing.T) {
	h := newViewerTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	driver := admintest.ServeAs(t, h, model.RoleDriver, http.MethodGet, "/api/v1/admin/audit")
	assert.Equal(t, http.StatusForbidden, driver.Code)
	assert.Equal(t, "admin access required", apitest.DecodeError(t, driver))

	asAdmin := admintest.ServeAs(t, h, model.RoleAdmin, http.MethodGet, "/api/v1/admin/audit")
	require.Equal(t, http.StatusOK, asAdmin.Code, asAdmin.Body.String())
	assert.Contains(t, asAdmin.Body.String(), `"actor_ip":"`+admintest.ViewerPagesIP+`"`)

	viewer := admintest.ServeAs(t, h, model.RoleViewer, http.MethodGet, "/api/v1/admin/audit")
	require.Equal(t, http.StatusOK, viewer.Code, viewer.Body.String())
	assert.Contains(t, viewer.Body.String(), `"actor_email":"ops@example.org"`)
	assert.NotContains(t, viewer.Body.String(), "actor_ip")
	assert.NotContains(t, viewer.Body.String(), admintest.ViewerPagesIP)
}

// TestAuditAPI_ThroughTheServer is the API against the database: an admin's
// change made through the API is read back through it, with the address for
// the admin and without it for a viewer, and an admin who made no change has
// an empty list.
func TestAuditAPI_ThroughTheServer(t *testing.T) {
	st := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	adminUser, err := st.CreateUser(ctx, "Ops", "aud-api-ops@example.org", "a-password", model.RoleAdmin)
	require.NoError(t, err)
	viewer, err := st.CreateUser(ctx, "Watcher", "aud-api-viewer@example.org", "a-password", model.RoleViewer)
	require.NoError(t, err)
	token := func(u *store.UserResponse) string {
		t.Helper()
		tok, err := authtest.GenerateJWT(&model.User{ID: u.ID, Email: u.Email, Role: u.Role}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
		require.NoError(t, err)
		return tok
	}

	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(serverStore{st, &admintest.NoopStore{}}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{Enabled: true, TrustProxy: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(st, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)
	send := func(method, path, body, tok string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Forwarded-For", "198.51.100.31")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	w := send(http.MethodPost, "/api/v1/admin/vehicles", `{"id":"aud-api-read","label":"Read back"}`, token(adminUser))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// auditPage is the answer as a client reads it.
	type auditPage struct {
		Count   int `json:"count"`
		Entries []struct {
			ID         int64           `json:"id"`
			At         time.Time       `json:"at"`
			ActorID    *int64          `json:"actor_id"`
			ActorEmail string          `json:"actor_email"`
			ActorIP    *string         `json:"actor_ip"`
			Action     string          `json:"action"`
			Before     json.RawMessage `json:"before"`
			After      json.RawMessage `json:"after"`
		} `json:"entries"`
	}
	read := func(tok, query string) auditPage {
		t.Helper()
		w := send(http.MethodGet, "/api/v1/admin/audit"+query, "", tok)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var page auditPage
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
		return page
	}

	page := read(token(adminUser), "?type=vehicle&id=aud-api-read")
	require.Equal(t, 1, page.Count)
	e := page.Entries[0]
	require.NotNil(t, e.ActorID)
	assert.Equal(t, adminUser.ID, *e.ActorID)
	assert.Equal(t, "aud-api-ops@example.org", e.ActorEmail)
	require.NotNil(t, e.ActorIP)
	assert.Equal(t, "198.51.100.31", *e.ActorIP)
	assert.Equal(t, audit.AuditCreate, e.Action)
	assert.Equal(t, "null", string(e.Before), "a create has no before")
	assert.JSONEq(t, `{"label":"Read back","agency_tag":"","active":true}`, string(e.After))
	assert.Equal(t, time.UTC, e.At.Location())
	assert.WithinDuration(t, time.Now(), e.At, time.Minute)

	asViewer := read(token(viewer), "?type=vehicle&id=aud-api-read")
	require.Equal(t, 1, asViewer.Count)
	assert.Nil(t, asViewer.Entries[0].ActorIP)
	assert.Equal(t, e.ID, asViewer.Entries[0].ID)

	w = send(http.MethodGet, "/api/v1/admin/audit?actor="+storetest.IDText(viewer.ID), "", token(adminUser))
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"count":0,"has_more":false,"entries":[]}`, w.Body.String(), "a viewer made no change")
}
