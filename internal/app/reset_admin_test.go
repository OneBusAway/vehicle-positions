package app

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeResetAdminStore holds at most one user, keyed by email.
type fakeResetAdminStore struct {
	user     *model.User
	created  *store.UserResponse
	calls    []string
	password string
	// passwordErr fails the password write.
	passwordErr error
}

func (f *fakeResetAdminStore) GetUserByEmail(_ context.Context, email string) (*model.User, error) {
	if f.user == nil || f.user.Email != email {
		return nil, store.ErrUserNotFound
	}
	return f.user, nil
}

func (f *fakeResetAdminStore) CreateUser(_ context.Context, name, email, password, role string) (*store.UserResponse, error) {
	f.calls = append(f.calls, "create")
	f.password = password
	f.created = &store.UserResponse{ID: 1, Name: name, Email: email, Role: role, Active: true}
	return f.created, nil
}

func (f *fakeResetAdminStore) UpdateUser(_ context.Context, _ int64, _, _, role string) (*store.UserResponse, error) {
	f.calls = append(f.calls, "role:"+role)
	f.user.Role = role
	return &store.UserResponse{}, nil
}

func (f *fakeResetAdminStore) SetUserPasswordAndRevokeSessions(_ context.Context, _ int64, password string) error {
	f.calls = append(f.calls, "password")
	if f.passwordErr != nil {
		return f.passwordErr
	}
	f.password = password
	return nil
}

func (f *fakeResetAdminStore) SetUserActiveAndRevokeSessions(_ context.Context, _ int64, active bool) error {
	f.calls = append(f.calls, "active")
	f.user.Active = active
	return nil
}

func TestResetAdmin_CreatesMissingAccount(t *testing.T) {
	store := &fakeResetAdminStore{}
	require.NoError(t, resetAdmin(context.Background(), store, "ops@example.org", "new-password"))
	assert.Equal(t, []string{"create"}, store.calls)
	assert.Equal(t, model.RoleAdmin, store.created.Role)
	assert.Equal(t, "new-password", store.password)
}

// TestResetAdmin_RestoresLockedOutAdmin is the case it exists for: the only
// admin was deactivated, demoted, or forgot the password.
func TestResetAdmin_RestoresLockedOutAdmin(t *testing.T) {
	store := &fakeResetAdminStore{user: &model.User{ID: 3, Name: "Ops", Email: "ops@example.org", Role: model.RoleDriver, Active: false}}
	require.NoError(t, resetAdmin(context.Background(), store, "ops@example.org", "new-password"))
	assert.Equal(t, []string{"password", "role:admin", "active"}, store.calls)
	assert.True(t, store.user.Active)
	assert.Equal(t, "new-password", store.password)

	store = &fakeResetAdminStore{user: &model.User{ID: 3, Email: "ops@example.org", Role: model.RoleAdmin, Active: true}}
	require.NoError(t, resetAdmin(context.Background(), store, "ops@example.org", "new-password"))
	assert.Equal(t, []string{"password"}, store.calls, "an active admin only gets the new password")
}

// TestResetAdmin_ChangesNothingWhenThePasswordFails: a password that could not
// be set must not leave the account an active admin with its old password.
func TestResetAdmin_ChangesNothingWhenThePasswordFails(t *testing.T) {
	failed := errors.New("database is down")
	store := &fakeResetAdminStore{
		user:        &model.User{ID: 3, Name: "Ops", Email: "ops@example.org", Role: model.RoleDriver, Active: false},
		passwordErr: failed,
	}

	err := resetAdmin(context.Background(), store, "ops@example.org", "new-password")

	require.ErrorIs(t, err, failed)
	assert.Equal(t, []string{"password"}, store.calls, "the role and the active flag are not touched")
	assert.Equal(t, model.RoleDriver, store.user.Role)
	assert.False(t, store.user.Active)
}

func TestResetAdmin_RejectsWeakPassword(t *testing.T) {
	store := &fakeResetAdminStore{}
	assert.Error(t, resetAdmin(context.Background(), store, "ops@example.org", "short"))
	assert.Empty(t, store.calls)
}

// TestResetAdmin_RejectsInvalidEmail: an admin whose address the admin sign-in
// form cannot submit is no way back in.
func TestResetAdmin_RejectsInvalidEmail(t *testing.T) {
	store := &fakeResetAdminStore{}
	err := resetAdmin(context.Background(), store, "admin", "new-password")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not valid")
	assert.Empty(t, store.calls)
}

// TestResetAdmin_LongEmail: no account is created with an email over the limit,
// but one saved with it before there was a limit can still be reset.
func TestResetAdmin_LongEmail(t *testing.T) {
	email := strings.Repeat("a", httpx.MaxFieldLength) + "@example.org"

	store := &fakeResetAdminStore{}
	assert.EqualError(t, resetAdmin(context.Background(), store, email, "new-password"), "email must be at most 255 characters")
	assert.Empty(t, store.calls)

	store = &fakeResetAdminStore{user: &model.User{ID: 3, Email: email, Role: model.RoleAdmin, Active: true}}
	require.NoError(t, resetAdmin(context.Background(), store, email, "new-password"))
	assert.Equal(t, []string{"password"}, store.calls)
}

func TestReadPassword(t *testing.T) {
	pw, err := readPassword(strings.NewReader("s3cret-pass\nignored\n"))
	require.NoError(t, err)
	assert.Equal(t, "s3cret-pass", pw)

	pw, err = readPassword(strings.NewReader("no-newline"))
	require.NoError(t, err)
	assert.Equal(t, "no-newline", pw)

	_, err = readPassword(strings.NewReader(""))
	assert.Error(t, err)
}

func TestRunResetAdmin_Usage(t *testing.T) {
	var stderr bytes.Buffer
	assert.Equal(t, 2, runResetAdmin(nil, strings.NewReader("pw\n"), &stderr))
	assert.Contains(t, stderr.String(), "usage: vehicle-positions reset-admin")
}
