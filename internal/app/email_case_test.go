package app

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// A driver signs in with the email typed in another case than it was entered.
func TestLogin_EmailInAnotherCase(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	storetest.CleanupTestUsers(t, store, "jane.doe@agency.org")
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, "jane.doe@agency.org") })
	_, err := store.CreateUser(ctx, "Jane", "Jane.Doe@Agency.org", "jane-pass-123", model.RoleDriver)
	require.NoError(t, err)

	limiter := NewLoginRateLimiter()
	t.Cleanup(limiter.Stop)
	h := handleLogin(store, store, noFailedSignIns{}, testSecret, testTTLs, limiter, false)
	for _, email := range []string{"Jane.Doe@Agency.org", "JANE.DOE@AGENCY.ORG", "jane.doe@agency.org"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"`+email+`","password":"jane-pass-123"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "%s: %s", email, w.Body.String())
		var resp LoginResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
		assert.NotEmpty(t, resp.Token, email)
	}
}

// The admin sign-in form matches the email the same way.
func TestAdminLogin_EmailInAnotherCase(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	storetest.CleanupTestUsers(t, store, "ops@agency.org")
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, "ops@agency.org") })
	_, err := store.CreateUser(ctx, "Ops", "Ops@Agency.org", "ops-pass-1234", model.RoleAdmin)
	require.NoError(t, err)

	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ui, err := newAdminUI(serverStore{store, &noopStore{}}, tracker, alerting.NewAlertWatcher(store, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), testSecret, NewLoginRateLimiter(), adminUIConfig{enabled: true, stalenessThreshold: 5 * time.Minute})
	require.NoError(t, err)
	t.Cleanup(ui.loginLimiter.Stop)
	mux := http.NewServeMux()
	registerAdminUI(mux, ui)

	form := url.Values{"email": {"OPS@AGENCY.ORG"}, "password": {"ops-pass-1234"}}
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	assert.Equal(t, "/admin/dashboard", w.Header().Get("Location"))
	assert.True(t, strings.Contains(w.Header().Get("Set-Cookie"), sessionCookieName+"="), "signed in")
}

// Typing an email in another case must not buy a fresh window of attempts,
// now that every case reaches the same account.
func TestLoginRateLimiter_EmailCaseSharesWindow(t *testing.T) {
	l := NewLoginRateLimiter()
	t.Cleanup(l.Stop)
	variants := []string{"ana@x.org", "Ana@x.org", "ANA@x.org", "aNa@X.org", "ana@X.ORG"}
	require.Len(t, variants, loginEmailLimit)
	for i, email := range variants {
		require.True(t, l.Allow(fmt.Sprintf("10.0.0.%d", i), email), email)
	}
	assert.False(t, l.Allow("10.0.1.1", "AnA@x.OrG"), "the sixth attempt in any case is refused")

	l.RecordSuccess("10.0.1.2", "ANA@X.ORG")
	assert.True(t, l.Allow("10.0.1.3", "ana@x.org"), "a success in any case clears the window")
}
