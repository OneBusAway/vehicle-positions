package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
)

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
	newLimiter := func() *auth.LoginRateLimiter {
		l := auth.NewLoginRateLimiter()
		t.Cleanup(l.Stop)
		return l
	}
	refreshLimiter := auth.NewRefreshRateLimiter()
	t.Cleanup(refreshLimiter.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(serverStore{st, &admintest.NoopStore{}}, tracker, nil, newLimiter(), newLimiter(), refreshLimiter, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		admin.AdminUIConfig{Enabled: true, TrustProxy: true, StalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(st, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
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
		token, err := authtest.GenerateJWT(&model.User{ID: user.ID, Email: user.Email, Role: model.RoleDriver}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
		require.NoError(t, err)
		return token
	}
	older := func(user *store.UserResponse) string {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub": strconv.FormatInt(user.ID, 10), "email": user.Email, "role": model.RoleDriver, "jti": storetest.UniqueJTI(t),
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "iss": "vehicle-positions-api",
		}).SignedString(authtest.TestSecret)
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
		body, err := json.Marshal(auth.ChangePasswordRequest{CurrentPassword: current, NewPassword: next, RefreshToken: refresh})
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
	var renewed auth.LoginResponse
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
	mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	riderToken, err := auth.GenerateRiderJWT("rider-1", authtest.TestSecret, time.Hour)
	require.NoError(t, err)
	viewerToken, err := authtest.GenerateJWT(&model.User{ID: 3, Email: "v@test.com", Role: model.RoleViewer}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	for _, token := range []string{riderToken, viewerToken} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/password", strings.NewReader(authtest.ChangeBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusForbidden, w.Code)
	}
}
