package admin

import (
	"net/http"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
		w := authtest.PostLogin(auth.HandleLogin(&authtest.MockUserStore{User: user}, tokens, &admintest.NoopStore{}, authtest.TestSecret, authtest.TestTTLs, nil, false), user.Email, admintest.SessionPassword)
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
			tokens, noter, users := authtest.NewFakeRefreshTokens(), &admintest.NotedSignIns{}, &authtest.MockUserStore{User: user}
			tokens.CreateErr = store.ErrAccountChangedMeanwhile
			w := authtest.PostLogin(auth.HandleLogin(users, tokens, noter, authtest.TestSecret, authtest.TestTTLs, nil, false), user.Email, admintest.SessionPassword)
			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.JSONEq(t, `{"error":"invalid email or password"}`, w.Body.String())
			assert.Equal(t, []store.FailedSignIn{{UserID: 9, IP: "192.0.2.1", Via: audit.AuditViaAPI}}, noter.Noted)
			assert.Empty(t, users.Seen, "not a sign-in")
		})
		if role == model.RoleDriver {
			continue // refused before it is signed in
		}
		t.Run("admin: "+role, func(t *testing.T) {
			ui, noter := newTestAdminUI(t), &admintest.NotedSignIns{}
			users := &fakeUserFetcher{users: map[string]*model.User{user.Email: user}}
			ui.users, ui.failedSignIns, ui.signIns = users, noter, &fakeSignIns{err: store.ErrAccountChangedMeanwhile}
			w := postAdminLogin(t, ui, user.Email)
			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Contains(t, w.Body.String(), "Invalid email or password.")
			assert.Empty(t, w.Result().Cookies(), "no session")
			assert.Equal(t, []store.FailedSignIn{{UserID: 9, IP: "203.0.113.5", Via: audit.AuditViaAdmin}}, noter.Noted)
			assert.Empty(t, users.seen, "not a sign-in")
		})
	}
}
