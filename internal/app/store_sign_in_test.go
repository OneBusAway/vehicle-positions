package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
)

// changingStore is the server's store, with a change that comes after a sign-in
// has read the account and before it is done.
type changingStore struct {
	serverStore
	meanwhile func() error
}

func (s *changingStore) GetUserByEmail(ctx context.Context, email string) (*model.User, error) {
	user, err := s.serverStore.GetUserByEmail(ctx, email)
	if err == nil && s.meanwhile != nil {
		err = s.meanwhile()
	}
	return user, err
}

// notedSignIns is a FailedSignInNoter that keeps what it was told.
type notedSignIns struct{ noted []store.FailedSignIn }

func (n *notedSignIns) NoteFailedSignIn(user *model.User, ip, via string) {
	n.noted = append(n.noted, store.FailedSignIn{UserID: user.ID, IP: ip, Via: via})
}

// TestSignIn_RacingAPasswordChange_ThroughTheServer: a sign-in with the password
// that another phone changes while it is under way is answered as one with a
// wrong password, hands out nothing, and is noted as failed. The next one, with
// the new password, signs in, and its token is good at once.
func TestSignIn_RacingAPasswordChange_ThroughTheServer(t *testing.T) {
	st := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)

	ways := []struct {
		name, via string
		send      func(h http.Handler, password string) *httptest.ResponseRecorder
		// credential is what the answer signs in with, "" for nothing.
		credential func(t *testing.T, w *httptest.ResponseRecorder) string
		ok         int
		refusal    string
		// use sends it back, and returns the answer's code.
		use func(h http.Handler, credential string) int
	}{
		{"API", audit.AuditViaAPI, func(h http.Handler, password string) *httptest.ResponseRecorder {
			return authtest.PostLogin(h.ServeHTTP, "aud-ana@example.org", password)
		}, func(t *testing.T, w *httptest.ResponseRecorder) string {
			var tokens auth.LoginResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &tokens))
			return tokens.AccessToken
		}, http.StatusOK, "invalid email or password", func(h http.Handler, credential string) int {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles", nil)
			req.Header.Set("Authorization", "Bearer "+credential)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			return w.Code
		}},
		{"admin", audit.AuditViaAdmin, func(h http.Handler, password string) *httptest.ResponseRecorder {
			form := url.Values{"email": {"aud-ana@example.org"}, "password": {password}}
			req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			return w
		}, func(_ *testing.T, w *httptest.ResponseRecorder) string {
			for _, c := range w.Result().Cookies() {
				if c.Name == auth.SessionCookieName {
					return c.Value
				}
			}
			return ""
		}, http.StatusSeeOther, "Invalid email or password.", func(h http.Handler, credential string) int {
			req := httptest.NewRequest(http.MethodGet, "/admin/more", nil)
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: credential})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			return w.Code
		}},
	}
	for _, way := range ways {
		t.Run(way.name, func(t *testing.T) {
			storetest.ClearAuditFixture(t, st)
			ana, err := st.CreateUser(ctx, "Ana", "aud-ana@example.org", "old password", model.RoleAdmin)
			require.NoError(t, err)
			noter := &notedSignIns{}
			racing := &changingStore{serverStore: serverStore{st, noter}}
			limiter := auth.NewLoginRateLimiter()
			t.Cleanup(limiter.Stop)
			h, err := newHandler(racing, tracker, nil, limiter, limiter, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
				adminUIConfig{enabled: true, stalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
				alerting.NewAlertWatcher(st, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now))
			require.NoError(t, err)
			racing.meanwhile = storetest.OwnPasswordChange(t, st, ana.ID)
			mark := storetest.LastAuditID(t, st)

			w := way.send(h, "old password")

			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Contains(t, w.Body.String(), way.refusal)
			assert.Empty(t, way.credential(t, w))
			assert.Equal(t, []store.FailedSignIn{{UserID: ana.ID, IP: "192.0.2.1", Via: way.via}}, noter.noted)
			rows := storetest.AuditRowsAfter(t, st, mark)
			require.Len(t, rows, 1)
			assert.Equal(t, audit.AuditPassword, rows[0].Action, "the change, and no sign-in")
			var kept, seen int
			require.NoError(t, st.Pool().QueryRow(ctx, "SELECT count(*) FROM refresh_tokens WHERE user_id = $1", ana.ID).Scan(&kept))
			assert.Equal(t, 1, kept, "only the other phone's")
			require.NoError(t, st.Pool().QueryRow(ctx, "SELECT count(last_seen_at) FROM users WHERE id = $1", ana.ID).Scan(&seen))
			assert.Zero(t, seen, "not a sign-in")

			racing.meanwhile = nil
			require.Equal(t, http.StatusUnauthorized, way.send(h, "old password").Code)
			w = way.send(h, "new password")
			require.Equal(t, way.ok, w.Code, w.Body.String())
			credential := way.credential(t, w)
			require.NotEmpty(t, credential)
			assert.Equal(t, http.StatusOK, way.use(h, credential))
		})
	}
}

// TestSignIn_TokenCountsAsIssuedAtTheSignIn: both ways in pass the store the
// account as they checked it, and the token counts as issued when the store says
// the sign-in was done, not when the token was made.
func TestSignIn_TokenCountsAsIssuedAtTheSignIn(t *testing.T) {
	at := time.Now().Add(-3 * time.Minute).Truncate(time.Microsecond)
	issuedAt := func(t *testing.T, token string) time.Time {
		claims, err := auth.ParseSessionToken(token, authtest.TestSecret)
		require.NoError(t, err)
		micros, ok := claims["iat_us"].(float64)
		require.True(t, ok, "the token says when it was issued, to the microsecond")
		return time.UnixMicro(int64(micros))
	}

	t.Run("API", func(t *testing.T) {
		user, tokens := sessionAccount(t, model.RoleAdmin), authtest.NewFakeRefreshTokens()
		tokens.SignedInAt = at
		w := authtest.PostLogin(auth.HandleLogin(&authtest.MockUserStore{User: user}, tokens, &noopStore{}, authtest.TestSecret, authtest.TestTTLs, nil, false), user.Email, sessionPassword)
		require.Equal(t, http.StatusOK, w.Code)
		issued := issuedAt(t, authtest.DecodeTokens(t, w).AccessToken)
		assert.True(t, at.Equal(issued), "%s, not %s", at, issued)
		assert.Equal(t, []*model.User{user}, tokens.Checked)
	})

	t.Run("admin", func(t *testing.T) {
		ui, user := newTestAdminUI(t), sessionAccount(t, model.RoleAdmin)
		ui.users = &fakeUserFetcher{users: map[string]*model.User{user.Email: user}}
		signIns := &fakeSignIns{at: at}
		ui.signIns = signIns
		w := postAdminLogin(t, ui, user.Email)
		require.Equal(t, http.StatusSeeOther, w.Code)
		cookies := w.Result().Cookies()
		require.Len(t, cookies, 1)
		issued := issuedAt(t, cookies[0].Value)
		assert.True(t, at.Equal(issued), "%s, not %s", at, issued)
		assert.Equal(t, []*model.User{user}, signIns.checked)
	})
}

// TestSignIn_AccountChangedMeanwhile: both ways in answer a sign-in the store
// refuses as one with a wrong password, and note it as failed.
func TestSignIn_AccountChangedMeanwhile(t *testing.T) {
	for _, role := range []string{model.RoleAdmin, model.RoleViewer, model.RoleDriver} {
		user := sessionAccount(t, role)
		t.Run("API: "+role, func(t *testing.T) {
			tokens, noter, users := authtest.NewFakeRefreshTokens(), &notedSignIns{}, &authtest.MockUserStore{User: user}
			tokens.CreateErr = store.ErrAccountChangedMeanwhile
			w := authtest.PostLogin(auth.HandleLogin(users, tokens, noter, authtest.TestSecret, authtest.TestTTLs, nil, false), user.Email, sessionPassword)
			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.JSONEq(t, `{"error":"invalid email or password"}`, w.Body.String())
			assert.Equal(t, []store.FailedSignIn{{UserID: 9, IP: "192.0.2.1", Via: audit.AuditViaAPI}}, noter.noted)
			assert.Empty(t, users.Seen, "not a sign-in")
		})
		if role == model.RoleDriver {
			continue // refused before it is signed in
		}
		t.Run("admin: "+role, func(t *testing.T) {
			ui, noter := newTestAdminUI(t), &notedSignIns{}
			users := &fakeUserFetcher{users: map[string]*model.User{user.Email: user}}
			ui.users, ui.failedSignIns, ui.signIns = users, noter, &fakeSignIns{err: store.ErrAccountChangedMeanwhile}
			w := postAdminLogin(t, ui, user.Email)
			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Contains(t, w.Body.String(), "Invalid email or password.")
			assert.Empty(t, w.Result().Cookies(), "no session")
			assert.Equal(t, []store.FailedSignIn{{UserID: 9, IP: "203.0.113.5", Via: audit.AuditViaAdmin}}, noter.noted)
			assert.Empty(t, users.seen, "not a sign-in")
		})
	}
}
