package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/require"
)

// UniqueJTI is a token id no other test has.
func UniqueJTI(t *testing.T) string {
	t.Helper()
	value, err := store.NewRefreshTokenValue()
	require.NoError(t, err)
	return value
}

// InsertRefreshTestUser creates a user the refresh-token rows can reference
// and returns its ID. refresh_tokens.user_id is a foreign key, so every test
// here needs a real user row.
func InsertRefreshTestUser(t *testing.T, store *store.Store) int64 {
	t.Helper()
	ctx := context.Background()
	email := UniqueEmail(t)
	t.Cleanup(func() { CleanupTestUsers(t, store, email) })

	var id int64
	err := store.Pool().QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash, role) VALUES ($1, $2, $3, $4) RETURNING id`,
		"Refresh Test User",
		email,
		"$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		"driver",
	).Scan(&id)
	require.NoError(t, err)
	require.NotZero(t, id)
	return id
}

// CountRefreshRows returns how many refresh-token rows exist for a hash.
func CountRefreshRows(t *testing.T, store *store.Store, tokenHash string) int {
	t.Helper()
	var n int
	err := store.Pool().QueryRow(context.Background(),
		"SELECT COUNT(*) FROM refresh_tokens WHERE token_hash = $1", tokenHash).Scan(&n)
	require.NoError(t, err)
	return n
}

// NewStoredRefreshToken creates a token for userID and returns the plaintext
// alongside its hash.
func NewStoredRefreshToken(t *testing.T, st *store.Store, userID int64, expiresAt time.Time) (string, string) {
	t.Helper()
	token, err := store.NewRefreshTokenValue()
	require.NoError(t, err)
	hash := store.HashRefreshToken(token)
	_, err = st.CreateRefreshToken(context.Background(), hash, CheckedUser(t, st, userID), expiresAt)
	require.NoError(t, err)
	return token, hash
}

// CheckedUser is userID's account as a sign-in with its password checks it now.
func CheckedUser(t *testing.T, store *store.Store, userID int64) *model.User {
	t.Helper()
	_, hash, err := store.GetUserCredentials(context.Background(), userID)
	require.NoError(t, err)
	return &model.User{ID: userID, PasswordHash: hash, Role: model.RoleDriver, Active: true}
}

// CountUserRefreshRows returns how many refresh-token rows a user holds.
func CountUserRefreshRows(t *testing.T, store *store.Store, userID int64) int {
	t.Helper()
	var n int
	err := store.Pool().QueryRow(context.Background(),
		"SELECT COUNT(*) FROM refresh_tokens WHERE user_id = $1", userID).Scan(&n)
	require.NoError(t, err)
	return n
}

// ClearRefreshTokens empties the table so a prune's returned count reflects
// only the rows the calling test created.
func ClearRefreshTokens(t *testing.T, store *store.Store) {
	t.Helper()
	_, err := store.Pool().Exec(context.Background(), "DELETE FROM refresh_tokens")
	require.NoError(t, err)
}

// InsertRevocationTestUser creates a user the revocation rows can reference
// and returns its ID. revoked_tokens.user_id is a foreign key, so every test
// here needs a real user row.
func InsertRevocationTestUser(t *testing.T, store *store.Store) int64 {
	t.Helper()
	ctx := context.Background()
	email := UniqueEmail(t)
	t.Cleanup(func() { CleanupTestUsers(t, store, email) })

	var id int64
	err := store.Pool().QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash, role) VALUES ($1, $2, $3, $4) RETURNING id`,
		"Revocation Test User",
		email,
		"$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		"driver",
	).Scan(&id)
	require.NoError(t, err)
	require.NotZero(t, id)
	return id
}

// CountRevocationRows returns how many revocation rows exist for a jti.
func CountRevocationRows(t *testing.T, store *store.Store, jti string) int {
	t.Helper()
	var n int
	err := store.Pool().QueryRow(context.Background(),
		"SELECT COUNT(*) FROM revoked_tokens WHERE jti = $1", jti).Scan(&n)
	require.NoError(t, err)
	return n
}

// OwnPasswordChange is the account with userID changing its password, keeping a
// sign-in of its own.
func OwnPasswordChange(t *testing.T, st *store.Store, userID int64) func() error {
	t.Helper()
	_, kept := NewStoredRefreshToken(t, st, userID, time.Now().Add(time.Hour))
	checked := CheckedUser(t, st, userID).PasswordHash
	return func() error {
		return st.ChangeOwnPassword(context.Background(), store.PasswordChange{
			UserID: userID, CheckedHash: checked, NewPassword: "new password", KeepTokenHash: kept,
		})
	}
}
