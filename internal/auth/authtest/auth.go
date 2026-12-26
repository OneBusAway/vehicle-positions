// Package authtest has what tests of auth, and of the server's code that
// signs people in, share: a secret and tokens signed with it, fakes of the
// stores auth reads, and a failed sign-in recorder with its clock and sweep in
// the test's hands. It imports auth, so auth's tests that use it are in
// package auth_test.
package authtest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/require"
)

// ActorRecorder is a handler that keeps the audit actor its request carried.
type ActorRecorder struct {
	Actor  audit.AuditActor
	Called bool
}

func (a *ActorRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.Called = true
	a.Actor, _ = r.Context().Value(audit.AuditActorKey).(audit.AuditActor)
	w.WriteHeader(http.StatusNoContent)
}

// MockUserStore implements UserFetcher for tests. seen records each
// last_seen_at stamp; seenErr makes the stamp fail.
type MockUserStore struct {
	User    *model.User
	Err     error
	Seen    []int64
	SeenErr error
}

// TestSecret is the key the tests' tokens are signed with.
var TestSecret = []byte("super-secret-test-key-32-bytes!!")

func (m *MockUserStore) GetUserByEmail(ctx context.Context, email string) (*model.User, error) {
	if m.Err != nil {
		return nil, m.Err
	}
	return m.User, nil
}

func (m *MockUserStore) UpdateUserLastSeen(_ context.Context, id int64) error {
	m.Seen = append(m.Seen, id)
	return m.SeenErr
}

// GenerateJWT is the token of a sign-in done now.
func GenerateJWT(user *model.User, secret []byte, ttl time.Duration) (string, error) {
	return auth.GenerateJWTIssuedAt(user, secret, ttl, time.Now())
}

// PostLogin sends handler a well-formed sign-in request.
func PostLogin(handler http.HandlerFunc, email, password string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(auth.LoginRequest{Email: email, Password: password})
	req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

// DummyHandler answers 200, for a middleware under test to wrap.
func DummyHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

// FakeRevocations is an in-memory TokenChecker, TokenRevoker, and
// RiderTokenRevoker for middleware and handler tests. Setting Err makes every
// method fail, which exercises the fail-closed paths.
type FakeRevocations struct {
	Revoked       map[string]struct{}
	Err           error
	LastUserID    int64
	LastExpiresAt time.Time
	RevokeCalls   int
	Inactive      map[int64]bool
	UserErr       error // fails only IsUserActiveInRole
	RevokeErr     error // fails only RevokeToken and RevokeRiderToken
	// SignOuts are the accounts RevokeToken was told to record signing out,
	// as the store would for a jti not revoked before.
	SignOuts []audit.AuditActor
}

// NewFakeRevocations is a store with no token revoked.
func NewFakeRevocations() *FakeRevocations {
	return &FakeRevocations{Revoked: make(map[string]struct{})}
}

func (f *FakeRevocations) IsTokenRevoked(_ context.Context, jti string) (bool, error) {
	if f.Err != nil {
		return false, f.Err
	}
	_, ok := f.Revoked[jti]
	return ok, nil
}

// IsUserActiveInRole treats every user as active unless listed in inactive,
// and as still holding whatever role their token claims.
func (f *FakeRevocations) IsUserActiveInRole(_ context.Context, userID int64, _ string, _ time.Time) (bool, error) {
	if f.UserErr != nil {
		return false, f.UserErr
	}
	if f.Err != nil {
		return false, f.Err
	}
	return !f.Inactive[userID], nil
}

func (f *FakeRevocations) RevokeToken(ctx context.Context, jti string, userID int64, expiresAt time.Time) error {
	if f.Err != nil {
		return f.Err
	}
	if f.RevokeErr != nil {
		return f.RevokeErr
	}
	if actor, ok := audit.SessionActor(ctx); ok {
		f.SignOuts = append(f.SignOuts, actor)
	}
	f.RevokeCalls++
	f.LastUserID = userID
	f.LastExpiresAt = expiresAt
	f.Revoked[jti] = struct{}{}
	return nil
}

func (f *FakeRevocations) RevokeRiderToken(_ context.Context, jti string, expiresAt time.Time) error {
	if f.Err != nil {
		return f.Err
	}
	if f.RevokeErr != nil {
		return f.RevokeErr
	}
	f.RevokeCalls++
	f.LastUserID = 0
	f.LastExpiresAt = expiresAt
	f.Revoked[jti] = struct{}{}
	return nil
}

var _ store.TokenChecker = (*FakeRevocations)(nil)

var _ store.TokenRevoker = (*FakeRevocations)(nil)

var _ store.RiderTokenRevoker = (*FakeRevocations)(nil)

// JtiOf extracts the jti claim from a signed token.
func JtiOf(t *testing.T, tokenStr string) string {
	t.Helper()
	claims, err := auth.ParseSessionToken(tokenStr, TestSecret)
	require.NoError(t, err)
	jti, ok := claims["jti"].(string)
	require.True(t, ok, "token must carry a string jti")
	require.NotEmpty(t, jti)
	return jti
}

// LogoutRequest builds an authenticated logout request whose context carries
// the claims auth.RequireAuth would have put there.
func LogoutRequest(t *testing.T, tokenStr string) *http.Request {
	t.Helper()
	claims, err := auth.ParseSessionToken(tokenStr, TestSecret)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	return req.WithContext(auth.ContextWithClaims(req.Context(), claims))
}

// TokenFor is a session token of user 9 in role.
func TokenFor(t *testing.T, role string) string {
	t.Helper()
	tok, err := GenerateJWT(&model.User{ID: 9, Email: role + "@test.com", Role: role}, TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	return tok
}
