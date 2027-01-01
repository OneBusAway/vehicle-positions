package store

import (
	"context"
	"fmt"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5/pgtype"
)

// TokenRevoker records a token's jti so it is rejected for the rest of its
// lifetime. Kept separate from TokenChecker so the logout handler depends on
// the write and the auth middleware only on the read.
type TokenRevoker interface {
	RevokeToken(ctx context.Context, jti string, userID int64, expiresAt time.Time) error
}

// RiderTokenRevoker records a rider token's jti so it is rejected for the rest
// of its lifetime. Unlike TokenRevoker there is no users row behind a rider
// subject and no admin session audit entry to record.
type RiderTokenRevoker interface {
	RevokeRiderToken(ctx context.Context, jti string, expiresAt time.Time) error
}

// TokenChecker reports whether a token's jti has been revoked, and whether
// the user a staff token was issued to may still use it.
type TokenChecker interface {
	IsTokenRevoked(ctx context.Context, jti string) (bool, error)
	IsUserActiveInRole(ctx context.Context, userID int64, role string, issuedAt time.Time) (bool, error)
}

// RevocationPruneStore is the store behavior needed to age revocations out.
type RevocationPruneStore interface {
	PruneExpiredRevocations(ctx context.Context, cutoff time.Time) (int64, error)
}

// RevokeToken adds a jti to the revocation list. It is idempotent, so logging
// out twice with the same token succeeds both times. The sign-out of an
// account that may use the admin UI is recorded in the audit log in the same
// transaction, once: a jti already on the list has been.
//
// A revocation row deliberately outlives the user it belongs to. user_id is
// ON DELETE SET NULL rather than CASCADE so a revoked jti stays revoked on
// its own terms, whatever happens to the account: auth.CheckRevoked also refuses
// a deleted user's tokens, but the blocklist must not depend on that. The
// row's job is to block a jti until it expires, and that job does not end
// when the account does.
//
// expires_at is recorded so revocation rows can be aged out, which
// PruneExpiredRevocations does. Nothing else should ever remove a row.
func (s *Store) RevokeToken(ctx context.Context, jti string, userID int64, expiresAt time.Time) error {
	return s.inSessionTx(ctx, func(q *db.Queries) error {
		added, err := q.RevokeToken(ctx, db.RevokeTokenParams{
			Jti:       jti,
			UserID:    pgtype.Int8{Int64: userID, Valid: true},
			ExpiresAt: pgtype.Timestamptz{Time: expiresAt, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("revoke token: %w", err)
		}
		if added == 0 {
			return nil
		}
		return recordSession(ctx, q, audit.AuditSignOut)
	})
}

// RevokeRiderToken adds a rider token's jti to the revocation list with a NULL
// user_id. Like RevokeToken it is idempotent.
func (s *Store) RevokeRiderToken(ctx context.Context, jti string, expiresAt time.Time) error {
	_, err := s.queries.RevokeToken(ctx, db.RevokeTokenParams{
		Jti:       jti,
		UserID:    pgtype.Int8{Valid: false},
		ExpiresAt: pgtype.Timestamptz{Time: expiresAt, Valid: true},
	})
	if err != nil {
		return fmt.Errorf("revoke rider token: %w", err)
	}
	return nil
}

// IsTokenRevoked returns true if the jti has been revoked.
func (s *Store) IsTokenRevoked(ctx context.Context, jti string) (bool, error) {
	revoked, err := s.queries.IsTokenRevoked(ctx, jti)
	if err != nil {
		return false, fmt.Errorf("check token revocation: %w", err)
	}
	return revoked, nil
}

// PruneExpiredRevocations deletes every revocation of a token that expired
// before cutoff and returns the number of rows removed.
func (s *Store) PruneExpiredRevocations(ctx context.Context, cutoff time.Time) (int64, error) {
	rows, err := s.queries.DeleteExpiredRevocations(ctx, pgtype.Timestamptz{Time: cutoff, Valid: true})
	if err != nil {
		return 0, fmt.Errorf("prune expired revocations: %w", err)
	}
	return rows, nil
}

var _ TokenRevoker = (*Store)(nil)
var _ RiderTokenRevoker = (*Store)(nil)
var _ TokenChecker = (*Store)(nil)
var _ RevocationPruneStore = (*Store)(nil)

// IsUserActiveInRole reports whether the user exists, is active, still holds
// role, and has had no deactivation or role change since issuedAt. A deleted
// user is not active: the access tokens they were issued outlive the row.
func (s *Store) IsUserActiveInRole(ctx context.Context, userID int64, role string, issuedAt time.Time) (bool, error) {
	ok, err := s.queries.IsUserActiveInRole(ctx, db.IsUserActiveInRoleParams{
		ID:       userID,
		Role:     role,
		IssuedAt: pgtype.Timestamptz{Time: issuedAt, Valid: true},
	})
	if err != nil {
		return false, fmt.Errorf("check user active in role: %w", err)
	}
	return ok, nil
}
