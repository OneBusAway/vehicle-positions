package app

import (
	"context"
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
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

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
	ui, err := newAdminUI(serverStore{store, &noopStore{}}, tracker, alerting.NewAlertWatcher(store, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), authtest.TestSecret, auth.NewLoginRateLimiter(), adminUIConfig{enabled: true, stalenessThreshold: 5 * time.Minute})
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
	assert.True(t, strings.Contains(w.Header().Get("Set-Cookie"), auth.SessionCookieName+"="), "signed in")
}
