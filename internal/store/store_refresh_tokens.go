package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/crypto/bcrypt"
)

// A refresh token is the same kind of value as a feed API key: 32 random
// bytes from crypto/rand, presented as a bearer secret and looked up by
// digest. Both therefore share one implementation (store_api_keys.go) rather
// than two that must never diverge — see HashAPIKey there for why SHA-256
// and not bcrypt. These wrappers exist only so the refresh-token call sites
// read in their own vocabulary.
//
// TODO: give the shared pair neutral names (hashOpaqueToken / newOpaqueToken)
// and drop these wrappers. That rename touches the merged API-key code, so it
// belongs in its own PR rather than this one.
func HashRefreshToken(token string) string { return HashAPIKey(token) }

// NewRefreshTokenValue returns a new refresh token, made as an API key is.
func NewRefreshTokenValue() (string, error) { return GenerateAPIKey() }

// ErrRefreshTokenNotFound is returned when no row matches the presented
// token's hash. It is distinct from a database failure so the refresh handler
// can answer 401 for an unknown token and 500 for an unreachable database.
var ErrRefreshTokenNotFound = errors.New("refresh token not found")

// RefreshToken is a stored refresh token. It deliberately carries no token
// value: only the SHA-256 hash is persisted, so a row can never be turned
// back into a usable credential.
//
// UsedAt is a pointer because "never used" and "used" must be
// distinguishable, and the zero time is a valid timestamp rather than a
// marker for absence.
type RefreshToken struct {
	ID        int64
	UserID    int64
	ExpiresAt time.Time
	UsedAt    *time.Time
	CreatedAt time.Time
}

// RefreshTokenCreator stores a freshly minted refresh token. The login
// handler needs only this.
type RefreshTokenCreator interface {
	CreateRefreshToken(ctx context.Context, tokenHash string, user *model.User, expiresAt time.Time) (signedInAt time.Time, err error)
}

// RefreshTokenGetter looks up a stored token by hash.
type RefreshTokenGetter interface {
	GetRefreshToken(ctx context.Context, tokenHash string) (*RefreshToken, error)
}

// RefreshTokenRotator consumes a token and stores its replacement.
type RefreshTokenRotator interface {
	RotateRefreshToken(ctx context.Context, usedID int64, newHash string, userID int64, expiresAt time.Time) (rotatedAt time.Time, rotated bool, err error)
}

// RefreshTokenDeleter removes every refresh token belonging to one user.
// Logout uses it so a revoked access token cannot be traded back in for a new
// one.
type RefreshTokenDeleter interface {
	DeleteRefreshTokensForUser(ctx context.Context, userID int64) error
}

// RefreshTokenPruneStore is the store behavior needed by the refresh-token
// pruner.
type RefreshTokenPruneStore interface {
	PruneExpiredRefreshTokens(ctx context.Context, cutoff time.Time) (int64, error)
}

// CreateRefreshToken persists the hash of a new refresh token, the one user's
// sign-in hands out, and returns when that counts as done: see signIn. The
// sign-in of an account that may use the admin UI is recorded in the audit log
// in the same transaction. A renewal's token is RotateRefreshToken's, which
// records nothing.
func (s *Store) CreateRefreshToken(ctx context.Context, tokenHash string, user *model.User, expiresAt time.Time) (signedInAt time.Time, err error) {
	return s.signIn(ctx, user, func(q *db.Queries) error {
		err := q.CreateRefreshToken(ctx, db.CreateRefreshTokenParams{
			TokenHash: tokenHash,
			UserID:    user.ID,
			ExpiresAt: pgtype.Timestamptz{Time: expiresAt, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("create refresh token: %w", err)
		}
		return nil
	})
}

// GetRefreshToken returns the stored token with this hash, or
// ErrRefreshTokenNotFound if there is none. Expiry and reuse are reported as
// they are stored; deciding what they mean is the handler's job.
func (s *Store) GetRefreshToken(ctx context.Context, tokenHash string) (*RefreshToken, error) {
	row, err := s.queries.GetRefreshTokenByHash(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrRefreshTokenNotFound
		}
		return nil, fmt.Errorf("get refresh token: %w", err)
	}

	token := &RefreshToken{
		ID:        row.ID,
		UserID:    row.UserID,
		ExpiresAt: row.ExpiresAt.Time,
		CreatedAt: row.CreatedAt.Time,
	}
	if row.UsedAt.Valid {
		usedAt := row.UsedAt.Time
		token.UsedAt = &usedAt
	}
	return token, nil
}

// RotateRefreshToken marks usedID consumed and stores newHash in one
// transaction, so a refresh either replaces the client's token or leaves it
// untouched — never burns the old one without handing back a new one.
//
// It reports false when usedID was already consumed. The underlying UPDATE
// filters on used_at IS NULL, which makes consumption a compare-and-set: of
// two concurrent refreshes presenting the same token, exactly one wins and
// the loser is told to re-authenticate rather than both being issued tokens.
//
// It also reports false when the user no longer exists: deleting a user
// cascades to their tokens, so there is nothing left to rotate.
//
// rotatedAt is when it was done, under the user lock, which the access token
// that goes with it counts as issued at. A password change reads its own time
// under the same lock, so one that comes after ends that token, whenever it is
// made, and one that came before does not.
func (s *Store) RotateRefreshToken(ctx context.Context, usedID int64, newHash string, userID int64, expiresAt time.Time) (rotatedAt time.Time, rotated bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	qtx := s.queries.WithTx(tx)

	// Rotation and each revocation below take this lock before touching
	// refresh_tokens, so a revocation that arrives mid-rotation waits for
	// the replacement to commit and then deletes it too. Taking it here, and
	// first, is also what stops the two deadlocking. Without it, a revoker
	// holding the lock waits on the old token row this transaction holds,
	// while this transaction's foreign key check on the replacement waits on
	// the users row the revoker holds.
	if _, err := qtx.LockUser(ctx, userID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, fmt.Errorf("lock user: %w", err)
	}
	rotatedAt = s.now()

	rows, err := qtx.MarkRefreshTokenUsed(ctx, usedID)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("mark refresh token used: %w", err)
	}
	if rows == 0 {
		return time.Time{}, false, nil
	}

	err = qtx.CreateRefreshToken(ctx, db.CreateRefreshTokenParams{
		TokenHash: newHash,
		UserID:    userID,
		ExpiresAt: pgtype.Timestamptz{Time: expiresAt, Valid: true},
	})
	if err != nil {
		return time.Time{}, false, fmt.Errorf("create rotated refresh token: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, false, fmt.Errorf("commit refresh token rotation: %w", err)
	}
	return rotatedAt, true, nil
}

// DeleteRefreshTokensForUser removes all of a user's refresh tokens, under the
// same user lock RotateRefreshToken takes, so a rotation already in flight
// cannot leave its replacement behind. A user that no longer exists has no
// tokens to remove (they cascaded with the row), which is not an error:
// logout has to stay retryable.
func (s *Store) DeleteRefreshTokensForUser(ctx context.Context, userID int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	qtx := s.queries.WithTx(tx)

	if _, err := qtx.LockUser(ctx, userID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("lock user: %w", err)
	}

	if err := qtx.DeleteRefreshTokensForUser(ctx, userID); err != nil {
		return fmt.Errorf("delete refresh tokens for user: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit refresh token deletion: %w", err)
	}
	return nil
}

// SetUserPasswordAndRevokeSessions bcrypt-hashes password, stores it, and
// deletes every refresh token the user holds, in one transaction under the
// user lock. Either both land or neither does: a new password with the old
// sessions still live would tell the admin the account is secured when it is
// not. Returns ErrUserNotFound if no user matches id.
func (s *Store) SetUserPasswordAndRevokeSessions(ctx context.Context, id int64, password string) error {
	// Hashed before the transaction opens, so the user lock is never held
	// across bcrypt.
	hash, err := bcrypt.GenerateFromPassword([]byte(password), BcryptCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	qtx := s.queries.WithTx(tx)

	// The UPDATE below would also queue behind an open rotation, since it
	// writes the users row the rotation holds, but only because it runs
	// before the DELETE. Locking first keeps that from depending on
	// statement order.
	if _, err := qtx.LockUser(ctx, id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		return fmt.Errorf("lock user: %w", err)
	}

	// The lock holds the row, so the update cannot miss it.
	if _, err := qtx.UpdateUserPassword(ctx, db.UpdateUserPasswordParams{
		ID:           id,
		PasswordHash: string(hash),
	}); err != nil {
		return fmt.Errorf("update user password: %w", err)
	}

	if err := qtx.DeleteRefreshTokensForUser(ctx, id); err != nil {
		return fmt.Errorf("delete refresh tokens for user: %w", err)
	}

	// No fields before or after: the log says a new password was set, never
	// what it was.
	if err := recordAudit(ctx, qtx, audit.AuditChange{ObjectType: audit.AuditUser, ObjectID: strconv.FormatInt(id, 10), Action: audit.AuditPassword}); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit password change: %w", err)
	}
	return nil
}

// SetUserActiveAndRevokeSessions flips a user's active flag in one
// transaction under the user lock. When active is false it also deletes every
// refresh token the user holds and ends every token issued so far, for good:
// SetUserActive moves sessions_valid_after, so reactivating the user later does
// not revive them. Deactivated users cannot log in. Returns ErrUserNotFound if
// no user matches id.
func (s *Store) SetUserActiveAndRevokeSessions(ctx context.Context, id int64, active bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	qtx := s.queries.WithTx(tx)

	// Locked first for the same reason as SetUserPasswordAndRevokeSessions,
	// reading what the audit log records as before.
	old, err := qtx.GetUserForUpdate(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		return fmt.Errorf("lock user: %w", err)
	}

	// The lock holds the row, so the update cannot miss it. The time is read
	// under the lock too: a sign-in or a refresh it waited for counts as before
	// it, by the same clock.
	if _, err := qtx.SetUserActive(ctx, db.SetUserActiveParams{
		ID: id, Active: active, EndedAt: pgtype.Timestamptz{Time: s.now(), Valid: true},
	}); err != nil {
		return fmt.Errorf("set user active: %w", err)
	}

	// Only deactivation revokes. auth.HandleRefreshToken already refuses an
	// inactive user, so this is not what blocks them today. It matters on
	// reactivation, which would otherwise hand a months-old token back its
	// original seven-day window.
	if !active {
		if err := qtx.DeleteRefreshTokensForUser(ctx, id); err != nil {
			return fmt.Errorf("delete refresh tokens for user: %w", err)
		}
	}

	after := audit.UserAudit(old)
	after.Active = active
	err = recordAudit(ctx, qtx, audit.AuditChange{
		ObjectType: audit.AuditUser, ObjectID: strconv.FormatInt(id, 10), Action: activeAction(active),
		Before: audit.UserAudit(old), After: after,
	})
	if err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit user active change: %w", err)
	}
	return nil
}

// PruneExpiredRefreshTokens deletes every refresh token whose expires_at is
// before cutoff, used or not, and returns the number of rows removed.
func (s *Store) PruneExpiredRefreshTokens(ctx context.Context, cutoff time.Time) (int64, error) {
	rows, err := s.queries.DeleteExpiredRefreshTokens(ctx, pgtype.Timestamptz{Time: cutoff, Valid: true})
	if err != nil {
		return 0, fmt.Errorf("prune expired refresh tokens: %w", err)
	}
	return rows, nil
}

var _ RefreshTokenCreator = (*Store)(nil)
var _ RefreshTokenGetter = (*Store)(nil)
var _ RefreshTokenRotator = (*Store)(nil)
var _ RefreshTokenDeleter = (*Store)(nil)
var _ RefreshTokenPruneStore = (*Store)(nil)
