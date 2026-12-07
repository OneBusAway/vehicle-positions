package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// loginStubStore lets a login through the real mux succeed for one user.
// Refresh tokens are all unknown, as admintest.NoopStore reports them.
type loginStubStore struct {
	admintest.NoopStore
	user *model.User
}

func (s *loginStubStore) GetUserByEmail(_ context.Context, email string) (*model.User, error) {
	if email != s.user.Email {
		return nil, store.ErrUserNotFound
	}
	return s.user, nil
}

// TestRefresh_DoesNotSpendLoginBudget drives the real mux, so it pins which
// limiter the refresh route is wired to: an address that has used up its
// refresh allowance must still be able to log in. With login's limiter on the
// refresh route, the login below would get a 429.
func TestRefresh_DoesNotSpendLoginBudget(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("password"), store.BcryptCost)
	require.NoError(t, err)
	store := &loginStubStore{user: &model.User{
		ID:           7,
		Email:        "driver@test.com",
		PasswordHash: string(hash),
		Role:         "driver",
		Active:       true,
	}}
	loginLimiter := auth.NewLoginRateLimiter()
	defer loginLimiter.Stop()
	refreshLimiter := auth.NewRefreshRateLimiter()
	defer refreshLimiter.Stop()
	mux := newMux(store, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, loginLimiter, refreshLimiter, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

	// Sixty refreshes from one address fit in the limiter's window, so the
	// one after them is refused.
	var w *httptest.ResponseRecorder
	for range 60 + 1 {
		w = authtest.PostRefresh(mux.ServeHTTP, "unknown-token")
	}
	require.Equal(t, http.StatusTooManyRequests, w.Code, "the refresh budget must be spent before login is tried")

	login := authtest.PostLogin(mux.ServeHTTP, "driver@test.com", "password")
	assert.Equal(t, http.StatusOK, login.Code, "spending the refresh budget must not spend login's")
	assert.NotEmpty(t, authtest.DecodeTokens(t, login).AccessToken)
}
