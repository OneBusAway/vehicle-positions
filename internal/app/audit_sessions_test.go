package app

import (
	"context"
	"encoding/json"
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
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAuditLog_SessionsThroughTheServer is the whole path against the
// database: an admin, a viewer and a driver sign in and out every way they
// can, and the log has a row for each time the first two did.
func TestAuditLog_SessionsThroughTheServer(t *testing.T) {
	st := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	accounts := make(map[string]*store.UserResponse)
	for role, name := range map[string]string{model.RoleAdmin: "Ana Diaz", model.RoleViewer: "Vic Viewer", model.RoleDriver: "Dee Driver"} {
		u, err := st.CreateUser(ctx, name, "aud-"+role+"@example.org", admintest.SessionPassword, role)
		require.NoError(t, err)
		accounts[role] = u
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
	serve := func(method, path, body string, set func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Forwarded-For", "198.51.100.41")
		if strings.HasPrefix(path, "/admin/") {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
		if set != nil {
			set(req)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	mark := storetest.LastAuditID(t, st)
	for _, role := range []string{model.RoleAdmin, model.RoleViewer, model.RoleDriver} {
		// The API: sign in, and out twice with the same token. The second is
		// refused, as a revoked token always is.
		w := serve(http.MethodPost, "/api/v1/auth/login", `{"email":"aud-`+role+`@example.org","password":"`+admintest.SessionPassword+`"}`, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var login auth.LoginResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&login))
		bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+login.AccessToken) }
		require.Equal(t, http.StatusNoContent, serve(http.MethodPost, "/api/v1/auth/logout", "", bearer).Code)
		require.Equal(t, http.StatusUnauthorized, serve(http.MethodPost, "/api/v1/auth/logout", "", bearer).Code)

		// The admin site: sign in, and out twice with the same cookie.
		w = serve(http.MethodPost, "/admin/login", "email=aud-"+role+"%40example.org&password="+admintest.SessionPassword, nil)
		if role == model.RoleDriver {
			require.Equal(t, http.StatusForbidden, w.Code)
			continue
		}
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		require.Len(t, w.Result().Cookies(), 1)
		session := w.Result().Cookies()[0]
		for range 2 {
			w = serve(http.MethodPost, "/admin/logout", "", func(r *http.Request) { r.AddCookie(session) })
			require.Equal(t, "/admin/login", w.Header().Get("Location"))
		}
	}

	got := make([]string, 0)
	for _, r := range storetest.AuditRowsAfter(t, st, mark) {
		require.NotNil(t, r.ActorID)
		assert.Equal(t, audit.AuditSession, r.ObjectType)
		assert.Equal(t, storetest.IDText(*r.ActorID), r.ObjectID, "the row is about the account it is by")
		assert.Equal(t, "198.51.100.41", r.ActorIP)
		assert.Empty(t, r.Before)
		got = append(got, r.ActorEmail+" "+r.Action+" "+r.After)
	}
	assert.Equal(t, []string{
		`aud-admin@example.org sign_in {"via": "api"}`,
		`aud-admin@example.org sign_out {"via": "api"}`,
		`aud-admin@example.org sign_in {"via": "admin"}`,
		`aud-admin@example.org sign_out {"via": "admin"}`,
		`aud-viewer@example.org sign_in {"via": "api"}`,
		`aud-viewer@example.org sign_out {"via": "api"}`,
		`aud-viewer@example.org sign_in {"via": "admin"}`,
		`aud-viewer@example.org sign_out {"via": "admin"}`,
	}, got)

	// The Audit log names the account, as it is called now.
	_, err = st.UpdateUser(ctx, accounts[model.RoleAdmin].ID, "Ana Maria Diaz", "aud-admin@example.org", model.RoleAdmin)
	require.NoError(t, err)
	id := storetest.IDText(accounts[model.RoleAdmin].ID)
	session, err := authtest.GenerateJWT(&model.User{ID: accounts[model.RoleAdmin].ID, Email: "aud-admin@example.org", Role: model.RoleAdmin}, authtest.TestSecret, auth.SessionLifetime)
	require.NoError(t, err)
	w := serve(http.MethodGet, "/admin/audit?type=session&id="+id, "", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
	})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Sign-ins for Ana Maria Diaz")
	assert.Contains(t, w.Body.String(), `Sign-in by <a href="/admin/audit?id=`+id+`&amp;type=session">Ana Maria Diaz</a>`)
	assert.NotContains(t, w.Body.String(), "Vic Viewer")

	// Deleted, its rows stay and no longer have a name to show. Another admin
	// is made first: the last active one is not deleted.
	_, err = st.CreateUser(ctx, "Sam Spare", "aud-spare@example.org", admintest.SessionPassword, model.RoleAdmin)
	require.NoError(t, err)
	require.NoError(t, st.DeleteUser(ctx, accounts[model.RoleAdmin].ID))
	entries, err := st.ListAuditEntries(ctx, audit.AuditFilter{ObjectType: audit.AuditSession, ObjectID: id, Limit: 10})
	require.NoError(t, err)
	require.Len(t, entries, 4)
	for _, e := range entries {
		assert.Empty(t, e.AccountName)
		assert.Equal(t, "aud-admin@example.org", e.ActorEmail)
	}
}
