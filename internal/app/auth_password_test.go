package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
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

const changeBody = `{"current_password":"old password","new_password":"new password","refresh_token":"r1"}`

func changePassword(handler http.HandlerFunc, sub, contentType, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password", strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	claims := jwt.MapClaims{"sub": sub, "role": model.RoleDriver, "email": "ana@test.com"}
	req = req.WithContext(context.WithValue(req.Context(), claimsKey, claims))
	req.RemoteAddr = "203.0.113.9:4100"
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func TestHandleChangePassword(t *testing.T) {
	st := newFakePasswordChanger(t)
	w := changePassword(handleChangePassword(st, nil, false), "42", "application/json; charset=utf-8", changeBody)

	assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Empty(t, w.Body.String())
	require.Len(t, st.changes, 1)
	assert.Equal(t, store.PasswordChange{UserID: 42, CheckedHash: st.hash, NewPassword: "new password", KeepTokenHash: store.HashRefreshToken("r1")}, st.changes[0])
	assert.Equal(t, audit.AuditActor{UserID: 42, Email: "ana@test.com", IP: "203.0.113.9"}, st.actors[0])
}

func TestHandleChangePassword_Refuses(t *testing.T) {
	body := func(current, next, token string) string {
		b, err := json.Marshal(ChangePasswordRequest{CurrentPassword: current, NewPassword: next, RefreshToken: token})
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
		{"another content type", "42", "text/plain", changeBody, nil, nil, http.StatusUnsupportedMediaType, "Content-Type must be application/json"},
		{"a subject that is no number", "rider", jsonType, changeBody, nil, nil, http.StatusUnauthorized, "invalid token: invalid subject"},
		{"no JSON", "42", jsonType, "{", nil, nil, http.StatusBadRequest, "invalid JSON: unexpected EOF"},
		{"an unknown field", "42", jsonType, `{"old":"x"}`, nil, nil, http.StatusBadRequest, `invalid JSON: json: unknown field "old"`},
		{"something after it", "42", jsonType, changeBody + "{}", nil, nil, http.StatusBadRequest, "invalid JSON: request body must contain a single JSON object and no trailing data"},
		{"a body too large", "42", jsonType, body("old password", strings.Repeat("n", 1<<10), "r1"), nil, nil, http.StatusRequestEntityTooLarge, "request body too large"},
		{"no current password", "42", jsonType, body("", "new password", "r1"), nil, nil, http.StatusBadRequest, required},
		{"no new password", "42", jsonType, body("old password", "", "r1"), nil, nil, http.StatusBadRequest, required},
		{"no refresh token", "42", jsonType, body("old password", "new password", ""), nil, nil, http.StatusBadRequest, required},
		{"a new password too short", "42", jsonType, body("old password", "short", "r1"), nil, nil, http.StatusBadRequest, "new_password must be at least 8 characters"},
		{"a new password too long", "42", jsonType, body("old password", strings.Repeat("n", 73), "r1"), nil, nil, http.StatusBadRequest, "new_password must be at most 72 bytes"},
		// Not a 401, which the apps read as a sign-in that is over.
		{"a wrong current password", "42", jsonType, body("not it", "new password", "r1"), nil, nil, http.StatusUnprocessableEntity, "current password is wrong"},
		{"an account that is gone", "42", jsonType, changeBody, store.ErrUserNotFound, nil, http.StatusUnauthorized, "invalid token"},
		{"a lookup that fails", "42", jsonType, changeBody, errors.New("boom"), nil, http.StatusInternalServerError, "internal server error"},
		{"a password changed meanwhile", "42", jsonType, changeBody, nil, store.ErrPasswordChangedMeanwhile, http.StatusUnprocessableEntity, "current password is wrong"},
		{"a token that can't be kept", "42", jsonType, changeBody, nil, store.ErrRefreshTokenNotFound, http.StatusConflict, "refresh_token is not a current one of this account's"},
		{"an account deleted meanwhile", "42", jsonType, changeBody, nil, store.ErrUserNotFound, http.StatusUnauthorized, "invalid token"},
		{"a change that fails", "42", jsonType, changeBody, nil, errors.New("boom"), http.StatusInternalServerError, "internal server error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newFakePasswordChanger(t)
			store.getErr, store.changeErr = tt.getErr, tt.changeErr
			w := changePassword(handleChangePassword(store, nil, false), tt.sub, tt.contentType, tt.body)

			assert.Equal(t, tt.code, w.Code)
			assert.Equal(t, tt.want, decodeError(t, w))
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
	longest := strings.Repeat(`\u0001`, maxPasswordBytes)
	body := `{"current_password":"` + longest + `","new_password":"` + longest + `","refresh_token":"` + strings.Repeat("r", 64) + `"}`
	w := changePassword(handleChangePassword(store, nil, false), "42", "application/json", body)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
}

// TestHandleChangePassword_SharesTheLoginBudget: wrong current passwords use up
// the account's login attempts, in either direction, and a right one gives them
// back.
func TestHandleChangePassword_SharesTheLoginBudget(t *testing.T) {
	limiter := NewLoginRateLimiter()
	t.Cleanup(limiter.Stop)
	store := newFakePasswordChanger(t)
	handler := handleChangePassword(store, limiter, false)
	wrong := strings.Replace(changeBody, "old password", "not it", 1)

	for range loginEmailLimit - 1 {
		require.Equal(t, http.StatusUnprocessableEntity, changePassword(handler, "42", "application/json", wrong).Code)
	}
	require.Equal(t, http.StatusNoContent, changePassword(handler, "42", "application/json", changeBody).Code)
	for range loginEmailLimit {
		require.Equal(t, http.StatusUnprocessableEntity, changePassword(handler, "42", "application/json", wrong).Code)
	}
	w := changePassword(handler, "42", "application/json", changeBody)
	assert.Equal(t, http.StatusTooManyRequests, w.Code, "even the right one, until the minute is over")
	assert.Equal(t, "too many attempts", decodeError(t, w))
	assert.Len(t, store.changes, 1)
	assert.False(t, limiter.Allow("198.51.100.7", "ANA@test.com"), "the account's logins from anywhere wait too")
}

// signedIn is one phone signed in to a server.
type signedIn struct{ access, refresh string }

// TestChangePassword_ThroughTheServer: with two phones signed in to one
// account, one changes the password. The other is signed out at once, its
// access token and its refresh token both refused. The first goes on: its
// access token is ended with the rest, and its refresh token gets one that
// works in the same second. The new password signs in and the old one doesn't.
// Not safe for t.Parallel(); uses global logger.
func TestChangePassword_ThroughTheServer(t *testing.T) {
	st := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	ana, err := st.CreateUser(ctx, "Ana", "aud-ana@example.org", "old password", model.RoleDriver)
	require.NoError(t, err)
	bo, err := st.CreateUser(ctx, "Bo", "aud-bo@example.org", "bo password", model.RoleDriver)
	require.NoError(t, err)
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	newLimiter := func() *LoginRateLimiter {
		l := NewLoginRateLimiter()
		t.Cleanup(l.Stop)
		return l
	}
	refreshLimiter := NewRefreshRateLimiter()
	t.Cleanup(refreshLimiter.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(serverStore{st, &noopStore{}}, tracker, nil, newLimiter(), newLimiter(), refreshLimiter, testSecret, testTTLs, time.Now(),
		adminUIConfig{enabled: true, trustProxy: true, stalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(st, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now))
	require.NoError(t, err)
	logs := captureLogs(t)
	send := func(method, path, access, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", "198.51.100.40")
		if access != "" {
			req.Header.Set("Authorization", "Bearer "+access)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	// Tokens issued just now, most likely in the same second as the change, and
	// one a server issued before it said to the microsecond when.
	issued := func(user *store.UserResponse) string {
		token, err := generateJWT(&model.User{ID: user.ID, Email: user.Email, Role: model.RoleDriver}, testSecret, defaultAccessTokenTTL)
		require.NoError(t, err)
		return token
	}
	older := func(user *store.UserResponse) string {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub": strconv.FormatInt(user.ID, 10), "email": user.Email, "role": model.RoleDriver, "jti": storetest.UniqueJTI(t),
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "iss": "vehicle-positions-api",
		}).SignedString(testSecret)
		require.NoError(t, err)
		return token
	}
	refreshToken := func(user *store.UserResponse) string {
		token, _ := storetest.NewStoredRefreshToken(t, st, user.ID, time.Now().Add(time.Hour))
		return token
	}
	first, second := signedIn{issued(ana), refreshToken(ana)}, signedIn{issued(ana), refreshToken(ana)}
	third := older(ana)
	boPhone := signedIn{issued(bo), refreshToken(bo)}
	mark := storetest.LastAuditID(t, st)
	change := func(access, current, next, refresh string) *httptest.ResponseRecorder {
		body, err := json.Marshal(ChangePasswordRequest{CurrentPassword: current, NewPassword: next, RefreshToken: refresh})
		require.NoError(t, err)
		return send(http.MethodPost, "/api/v1/auth/password", access, string(body))
	}
	vehicles := func(access string) int { return send(http.MethodGet, "/api/v1/vehicles", access, "").Code }
	refreshed := func(token string) *httptest.ResponseRecorder {
		return send(http.MethodPost, "/api/v1/auth/refresh", "", `{"refresh_token":"`+token+`"}`)
	}
	login := func(password string) int {
		return send(http.MethodPost, "/api/v1/auth/login", "", `{"email":"aud-ana@example.org","password":"`+password+`"}`).Code
	}

	// Refused, none of these changes anything.
	assert.Equal(t, http.StatusUnprocessableEntity, change(first.access, "not it", "new password", first.refresh).Code)
	assert.Equal(t, http.StatusConflict, change(first.access, "old password", "new password", "no such token").Code)
	assert.Equal(t, http.StatusConflict, change(first.access, "old password", "new password", boPhone.refresh).Code, "another account's")
	assert.Equal(t, http.StatusUnauthorized, change("", "old password", "new password", first.refresh).Code)
	assert.Empty(t, storetest.AuditRowsAfter(t, st, mark))
	require.Equal(t, http.StatusOK, vehicles(second.access))
	require.Equal(t, http.StatusOK, vehicles(third))

	w := change(first.access, "old password", "new password", first.refresh)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())

	assert.Equal(t, http.StatusUnauthorized, vehicles(second.access), "the other phone's access token, of the same second or not")
	assert.Equal(t, http.StatusUnauthorized, vehicles(third), "and one that says only which second")
	assert.Equal(t, http.StatusUnauthorized, refreshed(second.refresh).Code, "the other phone's refresh token")
	assert.Equal(t, http.StatusUnauthorized, vehicles(first.access), "this phone's access token is ended with the rest")
	w = refreshed(first.refresh)
	require.Equal(t, http.StatusOK, w.Code, "and its refresh token replaces it: %s", w.Body.String())
	var renewed LoginResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&renewed))
	assert.Equal(t, http.StatusOK, vehicles(renewed.AccessToken), "in the same second")
	assert.Equal(t, http.StatusOK, vehicles(boPhone.access), "another account goes on")
	assert.Equal(t, http.StatusOK, refreshed(boPhone.refresh).Code)
	assert.Equal(t, http.StatusUnauthorized, login("old password"))
	assert.Equal(t, http.StatusOK, login("new password"))

	rows := storetest.AuditRowsAfter(t, st, mark)
	require.Len(t, rows, 1)
	assert.Equal(t, storetest.StoredAuditRow{
		ActorID: &ana.ID, ActorEmail: "aud-ana@example.org", ActorIP: "198.51.100.40",
		ObjectType: audit.AuditUser, ObjectID: strconv.FormatInt(ana.ID, 10), Action: audit.AuditPassword,
	}, rows[0])
	for _, secret := range []string{"old password", "new password", "not it", first.refresh} {
		assert.NotContains(t, logs.String(), secret)
	}
}

// TestDriverPasswordRoute_Wiring: a viewer, as everywhere in the driver API, is
// refused, and so is a rider.
func TestDriverPasswordRoute_Wiring(t *testing.T) {
	mux := newMux(&noopStore{}, nil, nil, testSecret, testTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&noopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now))
	riderToken, err := generateRiderJWT("rider-1", testSecret, time.Hour)
	require.NoError(t, err)
	viewerToken, err := generateJWT(&model.User{ID: 3, Email: "v@test.com", Role: model.RoleViewer}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)
	for _, token := range []string{riderToken, viewerToken} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password", strings.NewReader(changeBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusForbidden, w.Code)
	}
}
