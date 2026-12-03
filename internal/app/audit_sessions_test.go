package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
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

const sessionPassword = "password123"

// sessionAccount is an active account with sessionPassword in role.
func sessionAccount(t *testing.T, role string) *model.User {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(sessionPassword), bcrypt.MinCost)
	require.NoError(t, err)
	return &model.User{ID: 9, Email: role + "@test.com", PasswordHash: string(hash), Role: role, Active: true}
}

// auditAddresses are the addresses a request sentThroughProxy is recorded
// with, without proxy headers trusted and with.
var auditAddresses = []struct {
	name       string
	trustProxy bool
	want       string
}{
	{"the connection's address", false, "203.0.113.5"},
	{"the proxy's word for it when proxy headers are trusted", true, "198.51.100.9"},
}

func sentThroughProxy(req *http.Request) *http.Request {
	req.RemoteAddr = "203.0.113.5:4100"
	req.Header.Set("X-Forwarded-For", "198.51.100.9")
	return req
}

// sessionActors is who a role's sign-in or sign-out is recorded against: the
// account itself for one that may use the admin UI, and no one for a driver.
func sessionActors(role, ip, via string) []audit.AuditActor {
	if role == model.RoleDriver {
		return nil
	}
	return []audit.AuditActor{{UserID: 9, Email: role + "@test.com", IP: ip, Via: via}}
}

// fakeSignIns is a SignInRecorder that keeps who it was told signed in, as their
// sign-in checked them, and says they did at at, or fails with err.
type fakeSignIns struct {
	err     error
	at      time.Time
	actors  []audit.AuditActor
	checked []*model.User
}

func (f *fakeSignIns) RecordSignIn(ctx context.Context, user *model.User) (time.Time, error) {
	actor, _ := audit.SessionActor(ctx)
	f.actors = append(f.actors, actor)
	f.checked = append(f.checked, user)
	if f.at.IsZero() {
		return time.Now(), f.err
	}
	return f.at, f.err
}

// TestSessions_RecordedForAccountsThatMayUseTheAdmin: each way in and out
// names the account to record and the address it came from, for an admin and
// a viewer, and does its work for a driver with no one to record.
func TestSessions_RecordedForAccountsThatMayUseTheAdmin(t *testing.T) {
	for _, role := range []string{model.RoleAdmin, model.RoleViewer, model.RoleDriver} {
		for _, address := range auditAddresses {
			name := role + ", " + address.name
			t.Run("API sign-in: "+name, func(t *testing.T) {
				user := sessionAccount(t, role)
				tokens := authtest.NewFakeRefreshTokens()
				body := strings.NewReader(`{"email":"` + user.Email + `","password":"` + sessionPassword + `"}`)
				w := httptest.NewRecorder()
				auth.HandleLogin(&authtest.MockUserStore{User: user}, tokens, &noopStore{}, authtest.TestSecret, authtest.TestTTLs, nil, address.trustProxy)(w,
					sentThroughProxy(httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", body)))

				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				assert.Equal(t, 1, tokens.CreateCalls)
				assert.Equal(t, sessionActors(role, address.want, audit.AuditViaAPI), tokens.SignIns)
			})

			t.Run("API sign-out: "+name, func(t *testing.T) {
				token, err := authtest.GenerateJWT(sessionAccount(t, role), authtest.TestSecret, auth.DefaultAccessTokenTTL)
				require.NoError(t, err)
				revocations := authtest.NewFakeRevocations()
				w := httptest.NewRecorder()
				auth.HandleLogout(revocations, authtest.NewFakeRefreshTokens(), address.trustProxy)(w, sentThroughProxy(authtest.LogoutRequest(t, token)))

				require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
				assert.Equal(t, 1, revocations.RevokeCalls)
				assert.Equal(t, sessionActors(role, address.want, audit.AuditViaAPI), revocations.SignOuts)
			})

			t.Run("admin sign-in: "+name, func(t *testing.T) {
				ui := newTestAdminUI(t)
				ui.cfg.trustProxy = address.trustProxy
				user := sessionAccount(t, role)
				ui.users = &fakeUserFetcher{users: map[string]*model.User{user.Email: user}}
				signIns := &fakeSignIns{}
				ui.signIns = signIns

				w := postAdminLogin(t, ui, user.Email)

				assert.Equal(t, sessionActors(role, address.want, audit.AuditViaAdmin), signIns.actors)
				if role == model.RoleDriver {
					assert.Equal(t, http.StatusForbidden, w.Code, "a driver may not sign in there")
					return
				}
				assert.Equal(t, http.StatusSeeOther, w.Code)
			})

			t.Run("admin sign-out: "+name, func(t *testing.T) {
				ui := newTestAdminUI(t)
				ui.cfg.trustProxy = address.trustProxy
				revocations := authtest.NewFakeRevocations()
				ui.tokenRevoker = revocations

				w := postAdminLogout(t, ui, cookieFor(t, role))

				require.Equal(t, http.StatusSeeOther, w.Code)
				assert.Equal(t, 1, revocations.RevokeCalls)
				assert.Equal(t, sessionActors(role, address.want, audit.AuditViaAdmin), revocations.SignOuts)
			})
		}
	}
}

func postAdminLogin(t *testing.T, ui *adminUI, email string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	registerAdminUI(mux, ui)
	form := url.Values{"email": {email}, "password": {sessionPassword}}
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, sentThroughProxy(req))
	return w
}

func postAdminLogout(t *testing.T, ui *adminUI, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	registerAdminUI(mux, ui)
	req := httptest.NewRequest(http.MethodPost, "/admin/logout", nil)
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, sentThroughProxy(req))
	return w
}

// TestSessions_FailWithoutTheirRow: a sign-in whose row can't be written
// hands out nothing to be signed in with.
func TestSessions_FailWithoutTheirRow(t *testing.T) {
	for _, role := range []string{model.RoleAdmin, model.RoleViewer} {
		t.Run("admin sign-in: "+role, func(t *testing.T) {
			ui := newTestAdminUI(t)
			user := sessionAccount(t, role)
			users := &fakeUserFetcher{users: map[string]*model.User{user.Email: user}}
			ui.users = users
			ui.signIns = &fakeSignIns{err: errors.New("database unavailable")}

			w := postAdminLogin(t, ui, user.Email)

			assert.Equal(t, http.StatusInternalServerError, w.Code)
			assert.Contains(t, w.Body.String(), "Something went wrong. Try again.")
			assert.NotContains(t, w.Body.String(), "database unavailable")
			assert.Empty(t, w.Result().Cookies(), "no session")
			assert.Empty(t, users.seen, "not a sign-in")
		})

		t.Run("API sign-in: "+role, func(t *testing.T) {
			user := sessionAccount(t, role)
			tokens := authtest.NewFakeRefreshTokens()
			tokens.CreateErr = errors.New("record session 9 sign_in: database unavailable")

			w := authtest.PostLogin(auth.HandleLogin(&authtest.MockUserStore{User: user}, tokens, &noopStore{}, authtest.TestSecret, authtest.TestTTLs, nil, false), user.Email, sessionPassword)

			assert.Equal(t, http.StatusInternalServerError, w.Code)
			assert.JSONEq(t, `{"error":"internal server error"}`, w.Body.String(), "no tokens")
		})
	}
}

// TestSessions_NotRecorded: what isn't a sign-in, or ends no session, names
// no account to record.
func TestSessions_NotRecorded(t *testing.T) {
	inactive := sessionAccount(t, model.RoleAdmin)
	inactive.Active = false
	for _, tc := range []struct {
		name     string
		user     *model.User
		password string
	}{
		{"a wrong password", sessionAccount(t, model.RoleAdmin), "nope"},
		{"a deactivated account", inactive, sessionPassword},
	} {
		t.Run("API sign-in: "+tc.name, func(t *testing.T) {
			tokens := authtest.NewFakeRefreshTokens()
			w := authtest.PostLogin(auth.HandleLogin(&authtest.MockUserStore{User: tc.user}, tokens, &noopStore{}, authtest.TestSecret, authtest.TestTTLs, nil, false), tc.user.Email, tc.password)
			require.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Zero(t, tokens.CreateCalls)
			assert.Empty(t, tokens.SignIns)
		})

		t.Run("admin sign-in: "+tc.name, func(t *testing.T) {
			ui := newTestAdminUI(t)
			ui.users = &fakeUserFetcher{users: map[string]*model.User{tc.user.Email: tc.user}}
			signIns := &fakeSignIns{}
			ui.signIns = signIns
			mux := http.NewServeMux()
			registerAdminUI(mux, ui)
			form := url.Values{"email": {tc.user.Email}, "password": {tc.password}}
			req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			require.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Empty(t, signIns.actors)
		})
	}

	t.Run("admin sign-out: an invalid cookie", func(t *testing.T) {
		ui := newTestAdminUI(t)
		revocations := authtest.NewFakeRevocations()
		ui.tokenRevoker = revocations

		w := postAdminLogout(t, ui, &http.Cookie{Name: auth.SessionCookieName, Value: "garbage"})

		require.Equal(t, http.StatusSeeOther, w.Code)
		assert.Empty(t, revocations.SignOuts)
	})
}

// TestAuditPage_SessionRows checks a sign-in and a sign-out read as one, name
// the account as it is called now, and say which way they went.
func TestAuditPage_SessionRows(t *testing.T) {
	ana, gone := int64(7), int64(8)
	at := time.Date(2026, 11, 24, 14, 5, 0, 0, time.UTC)
	log := &apitest.FakeAuditLog{Entries: []audit.AuditEntry{
		{
			ID: 3, At: at, ActorID: &ana, ActorEmail: "ana@example.org", ActorIP: "198.51.100.9",
			ObjectType: audit.AuditSession, ObjectID: "7", Action: audit.AuditSignOut, AccountName: "Ana Diaz",
			After: apitest.FieldsJSON(t, audit.SessionAudit{Via: audit.AuditViaAdmin}),
		},
		{
			ID: 2, At: at, ActorID: &ana, ActorEmail: "ana@example.org", ActorIP: "198.51.100.9",
			ObjectType: audit.AuditSession, ObjectID: "7", Action: audit.AuditSignIn, AccountName: "Ana Diaz",
			After: apitest.FieldsJSON(t, audit.SessionAudit{Via: audit.AuditViaAdmin}),
		},
		{
			ID: 1, At: at, ActorID: &gone, ActorEmail: "gone@example.org", ActorIP: "198.51.100.10",
			ObjectType: audit.AuditSession, ObjectID: "8", Action: audit.AuditSignIn,
			After: apitest.FieldsJSON(t, audit.SessionAudit{Via: audit.AuditViaAPI}),
		},
	}}
	body := getAdminPage(t, newAuditMux(t, log), "/admin/audit?type=session")

	assert.Contains(t, body, `Sign-out by <a href="/admin/audit?id=7&amp;type=session">Ana Diaz</a>`)
	assert.Contains(t, body, `Sign-in by <a href="/admin/audit?id=7&amp;type=session">Ana Diaz</a>`)
	assert.Contains(t, body, `<span class="muted">Through</span> Admin site`)
	assert.Contains(t, body, `<a href="/admin/audit?actor=7">ana@example.org</a><span class="sub num">198.51.100.9</span>`)

	assert.Contains(t, body, `Sign-in by <a href="/admin/audit?id=8&amp;type=session">account 8</a>`, "by its number once it is deleted")
	assert.Contains(t, body, `<span class="muted">Through</span> API`)
	assert.Contains(t, body, "every sign-in and sign-out by an admin or a viewer")
}

// TestAudit_SessionRowsHideTheAddressFromAViewer: a viewer sees who signed in
// and which way, on the page and in the API, and never from where.
func TestAudit_SessionRowsHideTheAddressFromAViewer(t *testing.T) {
	ana := int64(7)
	log := &apitest.FakeAuditLog{Entries: []audit.AuditEntry{{
		ID: 2, At: time.Now(), ActorID: &ana, ActorEmail: "ana@example.org", ActorIP: "203.0.113.24",
		ObjectType: audit.AuditSession, ObjectID: "7", Action: audit.AuditSignIn, AccountName: "Ana Diaz",
		After: apitest.FieldsJSON(t, audit.SessionAudit{Via: audit.AuditViaAdmin}),
	}}}
	mux := newAuditMux(t, log)
	page := func(role string) string {
		req := httptest.NewRequest(http.MethodGet, "/admin/audit", nil)
		req.AddCookie(cookieFor(t, role))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}

	fromAPI := func(role string) string {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit", nil)
		req = req.WithContext(auth.ContextWithClaims(req.Context(), jwt.MapClaims{"sub": "9", "role": role}))
		w := httptest.NewRecorder()
		api.HandleListAuditEntries(log)(w, req)
		return w.Body.String()
	}

	for _, body := range []string{page(model.RoleViewer), fromAPI(model.RoleViewer)} {
		assert.Contains(t, body, "ana@example.org")
		assert.NotContains(t, body, "203.0.113.24")
	}
	for _, body := range []string{page(model.RoleAdmin), fromAPI(model.RoleAdmin)} {
		assert.Contains(t, body, "203.0.113.24")
	}
}

// TestAuditLog_SessionsThroughTheServer is the whole path against the
// database: an admin, a viewer and a driver sign in and out every way they
// can, and the log has a row for each time the first two did.
func TestAuditLog_SessionsThroughTheServer(t *testing.T) {
	st := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	accounts := make(map[string]*store.UserResponse)
	for role, name := range map[string]string{model.RoleAdmin: "Ana Diaz", model.RoleViewer: "Vic Viewer", model.RoleDriver: "Dee Driver"} {
		u, err := st.CreateUser(ctx, name, "aud-"+role+"@example.org", sessionPassword, role)
		require.NoError(t, err)
		accounts[role] = u
	}

	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(serverStore{st, &noopStore{}}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		adminUIConfig{enabled: true, trustProxy: true, stalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(st, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now))
	require.NoError(t, err)
	serve := func(method, path, body string, set func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Forwarded-For", "198.51.100.41")
		if strings.HasPrefix(path, "/admin/") {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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
		w := serve(http.MethodPost, "/api/v1/auth/login", `{"email":"aud-`+role+`@example.org","password":"`+sessionPassword+`"}`, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var login auth.LoginResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&login))
		bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+login.AccessToken) }
		require.Equal(t, http.StatusNoContent, serve(http.MethodPost, "/api/v1/auth/logout", "", bearer).Code)
		require.Equal(t, http.StatusUnauthorized, serve(http.MethodPost, "/api/v1/auth/logout", "", bearer).Code)

		// The admin site: sign in, and out twice with the same cookie.
		w = serve(http.MethodPost, "/admin/login", "email=aud-"+role+"%40example.org&password="+sessionPassword, nil)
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
	_, err = st.CreateUser(ctx, "Sam Spare", "aud-spare@example.org", sessionPassword, model.RoleAdmin)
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
