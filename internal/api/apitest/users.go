package apitest

import (
	"context"

	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// MockUserPager answers ListUsersPage with Users, or with Err when it is set,
// and keeps the filter it was asked with.
type MockUserPager struct {
	Users []store.UserResponse
	Err   error

	// Recorded by ListUsersPage so paging and filter tests can assert what
	// the handler asked the store for.
	GotFilter store.UserFilter
}

// Role, Q and ActiveOnly are recorded rather than applied — matching them is
// the store's job, tested against Postgres.
func (m *MockUserPager) ListUsersPage(_ context.Context, filter store.UserFilter) ([]store.UserResponse, error) {
	m.GotFilter = filter
	if m.Err != nil {
		return nil, m.Err
	}
	return PageSlice(m.Users, filter.Limit, filter.Offset), nil
}

// MockUserUpdater is a user store for the update handlers: it answers with
// User and GetUserResp, fails with the error set for each call, and counts
// and keeps what it was asked to change.
type MockUserUpdater struct {
	User        *store.UserResponse
	Err         error
	PasswordErr error
	ActiveErr   error

	// GetUserResp / GetUserErr control the GetUser stub used by the
	// last-admin deactivation guard.
	GetUserResp *store.UserResponse
	GetUserErr  error

	// CountAdmins / CountAdminsErr control the CountActiveUsersByRole
	// stub. When CountAdmins is 0 and CountAdminsErr is nil the stub
	// returns 0 (useful for testing the <= 1 branch).
	CountAdmins    int
	CountAdminsErr error

	PasswordUpdates map[int64]string
	ActiveUpdates   map[int64]bool
	UpdateUserCalls int
	UpdatedName     string
	Calls           []string // "profile" / "password" / "active", in call order
}

func (m *MockUserUpdater) UpdateUser(ctx context.Context, id int64, name, email, role string) (*store.UserResponse, error) {
	m.UpdateUserCalls++
	m.UpdatedName = name
	m.Calls = append(m.Calls, "profile")
	return m.User, m.Err
}

func (m *MockUserUpdater) SetUserPasswordAndRevokeSessions(_ context.Context, id int64, password string) error {
	m.Calls = append(m.Calls, "password")
	if m.PasswordErr != nil {
		return m.PasswordErr
	}
	if m.PasswordUpdates == nil {
		m.PasswordUpdates = map[int64]string{}
	}
	m.PasswordUpdates[id] = password
	return nil
}

func (m *MockUserUpdater) SetUserActiveAndRevokeSessions(_ context.Context, id int64, active bool) error {
	m.Calls = append(m.Calls, "active")
	if m.ActiveErr != nil {
		return m.ActiveErr
	}
	if m.ActiveUpdates == nil {
		m.ActiveUpdates = map[int64]bool{}
	}
	m.ActiveUpdates[id] = active
	return nil
}

func (m *MockUserUpdater) GetUser(_ context.Context, _ int64) (*store.UserResponse, error) {
	m.Calls = append(m.Calls, "getUser")
	return m.GetUserResp, m.GetUserErr
}

func (m *MockUserUpdater) CountActiveUsersByRole(_ context.Context, _ string) (int, error) {
	return m.CountAdmins, m.CountAdminsErr
}
