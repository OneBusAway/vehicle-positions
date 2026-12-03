package authtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// TestTTLs are the lifetimes handler tests run with. They are the production
// defaults so a test never proves something the shipped configuration would
// not.
var TestTTLs = auth.TokenTTLs{Access: auth.DefaultAccessTokenTTL, Refresh: auth.DefaultRefreshTokenTTL}

// FakeRefreshTokens is an in-memory stand-in for the refresh-token half of
// the store, keyed by hash exactly as the real table is. It also answers the
// user lookup, so one double satisfies RefreshTokenCreator (login),
// RefreshStore (refresh), and RefreshTokenDeleter (logout).
//
// The per-method error fields exist because the handlers must react
// differently to each failure: a create that fails is a failed login, a get
// that fails is a 500, and a rotation that fails must not hand out a token.
type FakeRefreshTokens struct {
	byHash map[string]*store.RefreshToken
	nextID int64

	User    *store.UserResponse
	UserErr error

	CreateErr error
	GetErr    error
	RotateErr error
	DeleteErr error

	// RotateLoses makes rotation report that the row was consumed between the
	// handler's read and its update, which is what the store returns when a
	// concurrent refresh won the compare-and-set.
	RotateLoses bool

	// RotatedAt is when rotations say they were done, now when it is zero.
	RotatedAt time.Time

	CreateCalls  int
	DeletedUsers []int64
	// SignIns are the accounts CreateRefreshToken was told to record signing
	// in, as the store would.
	SignIns []audit.AuditActor
	// Checked are the accounts it was told signed in, as their sign-in checked
	// them, and signedInAt is when it says they did, now when it is zero.
	Checked    []*model.User
	SignedInAt time.Time

	// Seen records each last_seen_at stamp; seenErr makes the stamp fail.
	Seen    []int64
	SeenErr error
}

// NewFakeRefreshTokens is a store with no refresh token.
func NewFakeRefreshTokens() *FakeRefreshTokens {
	return &FakeRefreshTokens{byHash: make(map[string]*store.RefreshToken), nextID: 1}
}

func (f *FakeRefreshTokens) CreateRefreshToken(ctx context.Context, tokenHash string, user *model.User, expiresAt time.Time) (time.Time, error) {
	if f.CreateErr != nil {
		return time.Time{}, f.CreateErr
	}
	if actor, ok := audit.SessionActor(ctx); ok {
		f.SignIns = append(f.SignIns, actor)
	}
	if _, exists := f.byHash[tokenHash]; exists {
		return time.Time{}, errors.New("duplicate token hash")
	}
	f.CreateCalls++
	f.Checked = append(f.Checked, user)
	now := time.Now()
	if !f.SignedInAt.IsZero() {
		now = f.SignedInAt
	}
	f.byHash[tokenHash] = &store.RefreshToken{
		ID:        f.nextID,
		UserID:    user.ID,
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}
	f.nextID++
	return now, nil
}

func (f *FakeRefreshTokens) UpdateUserLastSeen(_ context.Context, id int64) error {
	f.Seen = append(f.Seen, id)
	return f.SeenErr
}

func (f *FakeRefreshTokens) GetRefreshToken(_ context.Context, tokenHash string) (*store.RefreshToken, error) {
	if f.GetErr != nil {
		return nil, f.GetErr
	}
	token, ok := f.byHash[tokenHash]
	if !ok {
		return nil, store.ErrRefreshTokenNotFound
	}
	copied := *token
	return &copied, nil
}

func (f *FakeRefreshTokens) RotateRefreshToken(_ context.Context, usedID int64, newHash string, userID int64, expiresAt time.Time) (time.Time, bool, error) {
	if f.RotateErr != nil {
		return time.Time{}, false, f.RotateErr
	}
	if f.RotateLoses {
		return time.Time{}, false, nil
	}
	for _, token := range f.byHash {
		if token.ID != usedID {
			continue
		}
		if token.UsedAt != nil {
			return time.Time{}, false, nil
		}
		now := time.Now()
		if !f.RotatedAt.IsZero() {
			now = f.RotatedAt
		}
		token.UsedAt = &now
		f.byHash[newHash] = &store.RefreshToken{
			ID:        f.nextID,
			UserID:    userID,
			ExpiresAt: expiresAt,
			CreatedAt: now,
		}
		f.nextID++
		return now, true, nil
	}
	return time.Time{}, false, nil
}

func (f *FakeRefreshTokens) DeleteRefreshTokensForUser(_ context.Context, userID int64) error {
	if f.DeleteErr != nil {
		return f.DeleteErr
	}
	f.DeletedUsers = append(f.DeletedUsers, userID)
	for hash, token := range f.byHash {
		if token.UserID == userID {
			delete(f.byHash, hash)
		}
	}
	return nil
}

func (f *FakeRefreshTokens) GetUser(_ context.Context, id int64) (*store.UserResponse, error) {
	if f.UserErr != nil {
		return nil, f.UserErr
	}
	if f.User == nil || f.User.ID != id {
		return nil, store.ErrUserNotFound
	}
	return f.User, nil
}

var _ store.RefreshTokenCreator = (*FakeRefreshTokens)(nil)

var _ store.RefreshTokenDeleter = (*FakeRefreshTokens)(nil)

var _ auth.RefreshStore = (*FakeRefreshTokens)(nil)

// PostRefresh sends a well-formed refresh request carrying token.
func PostRefresh(handler http.HandlerFunc, token string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(auth.RefreshRequest{RefreshToken: token})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

// DecodeTokens decodes a successful login/refresh body.
func DecodeTokens(t *testing.T, w *httptest.ResponseRecorder) auth.LoginResponse {
	t.Helper()
	var resp auth.LoginResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	return resp
}
