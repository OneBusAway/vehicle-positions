package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// fakePasswordChanger is an OwnPasswordChanger for one account whose password
// is "old password".
type fakePasswordChanger struct {
	hash      string
	getErr    error
	changeErr error
	changes   []store.PasswordChange
	actors    []audit.AuditActor
}

func newFakePasswordChanger(t *testing.T) *fakePasswordChanger {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("old password"), bcrypt.MinCost)
	require.NoError(t, err)
	return &fakePasswordChanger{hash: string(hash)}
}

func (f *fakePasswordChanger) GetUserCredentials(context.Context, int64) (string, string, error) {
	return "ana@test.com", f.hash, f.getErr
}

func (f *fakePasswordChanger) ChangeOwnPassword(ctx context.Context, change store.PasswordChange) error {
	f.changes = append(f.changes, change)
	actor, _ := ctx.Value(audit.AuditActorKey).(audit.AuditActor)
	f.actors = append(f.actors, actor)
	return f.changeErr
}

func changePassword(handler http.HandlerFunc, sub, contentType, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password", strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	claims := jwt.MapClaims{"sub": sub, "role": model.RoleDriver, "email": "ana@test.com"}
	req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, claims))
	req.RemoteAddr = "203.0.113.9:4100"
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func TestHandleChangePassword(t *testing.T) {
	st := newFakePasswordChanger(t)
	w := changePassword(auth.HandleChangePassword(st, nil, false), "42", "application/json; charset=utf-8", authtest.ChangeBody)

	assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Empty(t, w.Body.String())
	require.Len(t, st.changes, 1)
	assert.Equal(t, store.PasswordChange{UserID: 42, CheckedHash: st.hash, NewPassword: "new password", KeepTokenHash: store.HashRefreshToken("r1")}, st.changes[0])
	assert.Equal(t, audit.AuditActor{UserID: 42, Email: "ana@test.com", IP: "203.0.113.9"}, st.actors[0])
}

func TestHandleChangePassword_Refuses(t *testing.T) {
	body := func(current, next, token string) string {
		b, err := json.Marshal(auth.ChangePasswordRequest{CurrentPassword: current, NewPassword: next, RefreshToken: token})
		require.NoError(t, err)
		return string(b)
	}
	const jsonType = "application/json"
	const required = "current_password, new_password and refresh_token are required"
	tests := []struct {
		name        string
		sub         string
		contentType string
		body        string
		getErr      error
		changeErr   error
		code        int
		want        string
	}{
		{"another content type", "42", "text/plain", authtest.ChangeBody, nil, nil, http.StatusUnsupportedMediaType, "Content-Type must be application/json"},
		{"a subject that is no number", "rider", jsonType, authtest.ChangeBody, nil, nil, http.StatusUnauthorized, "invalid token: invalid subject"},
		{"no JSON", "42", jsonType, "{", nil, nil, http.StatusBadRequest, "invalid JSON: unexpected EOF"},
		{"an unknown field", "42", jsonType, `{"old":"x"}`, nil, nil, http.StatusBadRequest, `invalid JSON: json: unknown field "old"`},
		{"something after it", "42", jsonType, authtest.ChangeBody + "{}", nil, nil, http.StatusBadRequest, "invalid JSON: request body must contain a single JSON object and no trailing data"},
		{"a body too large", "42", jsonType, body("old password", strings.Repeat("n", 1<<10), "r1"), nil, nil, http.StatusRequestEntityTooLarge, "request body too large"},
		{"no current password", "42", jsonType, body("", "new password", "r1"), nil, nil, http.StatusBadRequest, required},
		{"no new password", "42", jsonType, body("old password", "", "r1"), nil, nil, http.StatusBadRequest, required},
		{"no refresh token", "42", jsonType, body("old password", "new password", ""), nil, nil, http.StatusBadRequest, required},
		{"a new password too short", "42", jsonType, body("old password", "short", "r1"), nil, nil, http.StatusBadRequest, "new_password must be at least 8 characters"},
		{"a new password too long", "42", jsonType, body("old password", strings.Repeat("n", 73), "r1"), nil, nil, http.StatusBadRequest, "new_password must be at most 72 bytes"},
		// Not a 401, which the apps read as a sign-in that is over.
		{"a wrong current password", "42", jsonType, body("not it", "new password", "r1"), nil, nil, http.StatusUnprocessableEntity, "current password is wrong"},
		{"an account that is gone", "42", jsonType, authtest.ChangeBody, store.ErrUserNotFound, nil, http.StatusUnauthorized, "invalid token"},
		{"a lookup that fails", "42", jsonType, authtest.ChangeBody, errors.New("boom"), nil, http.StatusInternalServerError, "internal server error"},
		{"a password changed meanwhile", "42", jsonType, authtest.ChangeBody, nil, store.ErrPasswordChangedMeanwhile, http.StatusUnprocessableEntity, "current password is wrong"},
		{"a token that can't be kept", "42", jsonType, authtest.ChangeBody, nil, store.ErrRefreshTokenNotFound, http.StatusConflict, "refresh_token is not a current one of this account's"},
		{"an account deleted meanwhile", "42", jsonType, authtest.ChangeBody, nil, store.ErrUserNotFound, http.StatusUnauthorized, "invalid token"},
		{"a change that fails", "42", jsonType, authtest.ChangeBody, nil, errors.New("boom"), http.StatusInternalServerError, "internal server error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newFakePasswordChanger(t)
			store.getErr, store.changeErr = tt.getErr, tt.changeErr
			w := changePassword(auth.HandleChangePassword(store, nil, false), tt.sub, tt.contentType, tt.body)

			assert.Equal(t, tt.code, w.Code)
			assert.Equal(t, tt.want, errorBody(t, w))
			if tt.changeErr == nil {
				assert.Empty(t, store.changes, "nothing is changed")
			}
		})
	}
}

// TestHandleChangePassword_LongestPasswordsFit: two passwords at their limit fit
// in the body in the longest form JSON has for them.
func TestHandleChangePassword_LongestPasswordsFit(t *testing.T) {
	store := newFakePasswordChanger(t)
	longest := strings.Repeat(`\u0001`, auth.MaxPasswordBytes)
	body := `{"current_password":"` + longest + `","new_password":"` + longest + `","refresh_token":"` + strings.Repeat("r", 64) + `"}`
	w := changePassword(auth.HandleChangePassword(store, nil, false), "42", "application/json", body)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
}

// TestHandleChangePassword_SharesTheLoginBudget: wrong current passwords use up
// the account's login attempts, in either direction, and a right one gives them
// back.
func TestHandleChangePassword_SharesTheLoginBudget(t *testing.T) {
	limiter := auth.NewLoginRateLimiter()
	t.Cleanup(limiter.Stop)
	store := newFakePasswordChanger(t)
	handler := auth.HandleChangePassword(store, limiter, false)
	wrong := strings.Replace(authtest.ChangeBody, "old password", "not it", 1)

	for range auth.LoginEmailLimit - 1 {
		require.Equal(t, http.StatusUnprocessableEntity, changePassword(handler, "42", "application/json", wrong).Code)
	}
	require.Equal(t, http.StatusNoContent, changePassword(handler, "42", "application/json", authtest.ChangeBody).Code)
	for range auth.LoginEmailLimit {
		require.Equal(t, http.StatusUnprocessableEntity, changePassword(handler, "42", "application/json", wrong).Code)
	}
	w := changePassword(handler, "42", "application/json", authtest.ChangeBody)
	assert.Equal(t, http.StatusTooManyRequests, w.Code, "even the right one, until the minute is over")
	assert.Equal(t, "60", w.Header().Get("Retry-After"))
	assert.Equal(t, "too many attempts", errorBody(t, w))
	assert.Len(t, store.changes, 1)
	assert.False(t, limiter.Allow("198.51.100.7", "ANA@test.com"), "the account's logins from anywhere wait too")
}
