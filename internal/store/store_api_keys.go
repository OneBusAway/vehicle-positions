package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5"
)

// ErrAPIKeyNotFound is returned when no api_keys row matches the lookup.
var ErrAPIKeyNotFound = errors.New("api key not found")

// APIKeyStore is the read path the feed middleware needs: look a key up by
// its hash and record that it was used.
type APIKeyStore interface {
	GetAPIKeyByHash(ctx context.Context, keyHash string) (*model.APIKey, error)
	UpdateAPIKeyLastUsed(ctx context.Context, id int64) error
}

// APIKeyManager is the admin CRUD surface. It is kept separate from
// APIKeyStore so the feed middleware cannot create or revoke keys.
type APIKeyManager interface {
	CreateAPIKey(ctx context.Context, name, keyHash string) (*model.APIKey, error)
	ListAPIKeysPage(ctx context.Context, limit, offset int) ([]model.APIKey, error)
	DeactivateAPIKey(ctx context.Context, id int64) error
}

// APIKeyCounter counts the keys that are not revoked.
type APIKeyCounter interface {
	CountActiveAPIKeys(ctx context.Context) (int, error)
}

var (
	_ APIKeyStore   = (*Store)(nil)
	_ APIKeyManager = (*Store)(nil)
	_ APIKeyCounter = (*Store)(nil)
)

// GetAPIKeyByHash returns the key with the given hash, active or not, so
// callers can tell a revoked key from an unknown one.
func (s *Store) GetAPIKeyByHash(ctx context.Context, keyHash string) (*model.APIKey, error) {
	row, err := s.queries.GetAPIKeyByHash(ctx, keyHash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrAPIKeyNotFound
		}
		return nil, fmt.Errorf("get api key by hash: %w", err)
	}
	key := toAPIKey(row)
	return &key, nil
}

// UpdateAPIKeyLastUsed stamps the key's last_used_at with the current time.
func (s *Store) UpdateAPIKeyLastUsed(ctx context.Context, id int64) error {
	if err := s.queries.UpdateAPIKeyLastUsed(ctx, id); err != nil {
		return fmt.Errorf("update api key last used: %w", err)
	}
	return nil
}

// CreateAPIKey stores a new key. keyHash is the hash of the raw key; the raw
// key itself never reaches the database.
func (s *Store) CreateAPIKey(ctx context.Context, name, keyHash string) (*model.APIKey, error) {
	var key model.APIKey
	err := s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.CreateAPIKey(ctx, db.CreateAPIKeyParams{Name: name, KeyHash: keyHash})
		if err != nil {
			return fmt.Errorf("create api key: %w", err)
		}
		key = toAPIKey(row)
		return recordAudit(ctx, q, audit.AuditChange{
			ObjectType: audit.AuditAPIKey, ObjectID: strconv.FormatInt(row.ID, 10), Action: audit.AuditCreate,
			After: audit.ApiKeyAudit{Name: row.Name, Active: row.Active},
		})
	})
	if err != nil {
		return nil, err
	}
	return &key, nil
}

// ListAPIKeysPage returns up to limit keys, newest first, skipping the first
// offset.
func (s *Store) ListAPIKeysPage(ctx context.Context, limit, offset int) ([]model.APIKey, error) {
	rows, err := s.queries.ListAPIKeysPage(ctx, db.ListAPIKeysPageParams{
		Limit:  int32(limit),
		Offset: int32(offset),
	})
	if err != nil {
		return nil, fmt.Errorf("list api keys page: %w", err)
	}

	keys := make([]model.APIKey, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, toAPIKey(row))
	}
	return keys, nil
}

// CountActiveAPIKeys returns the number of keys that are not revoked. Used by
// the admin API keys page's headline.
func (s *Store) CountActiveAPIKeys(ctx context.Context) (int, error) {
	n, err := s.queries.CountActiveAPIKeys(ctx)
	if err != nil {
		return 0, fmt.Errorf("count active api keys: %w", err)
	}
	return int(n), nil
}

// DeactivateAPIKey revokes a key by clearing its active flag. The row is kept
// so last_used_at survives the revocation, which is exactly what an operator
// investigating a key wants to see.
func (s *Store) DeactivateAPIKey(ctx context.Context, id int64) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		old, err := q.GetAPIKeyForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAPIKeyNotFound
		}
		if err != nil {
			return fmt.Errorf("deactivate api key: %w", err)
		}
		if _, err := q.DeactivateAPIKey(ctx, id); err != nil {
			return fmt.Errorf("deactivate api key: %w", err)
		}
		return recordAudit(ctx, q, audit.AuditChange{
			ObjectType: audit.AuditAPIKey, ObjectID: strconv.FormatInt(id, 10), Action: audit.AuditDeactivate,
			Before: audit.ApiKeyAudit(old), After: audit.ApiKeyAudit{Name: old.Name, Active: false},
		})
	})
}

// toAPIKey maps a DB row to the API type. created_at and updated_at are NOT
// NULL in the schema, so .Valid is always true; last_used_at is nullable and
// stays nil until the key is first used.
func toAPIKey(row db.ApiKey) model.APIKey {
	key := model.APIKey{
		ID:        row.ID,
		Name:      row.Name,
		KeyHash:   row.KeyHash,
		Active:    row.Active,
		CreatedAt: row.CreatedAt.Time,
		UpdatedAt: row.UpdatedAt.Time,
	}
	if row.LastUsedAt.Valid {
		lastUsed := row.LastUsedAt.Time
		key.LastUsedAt = &lastUsed
	}
	return key
}

// HashOpaqueToken returns the hex-encoded SHA-256 of a raw bearer token
// (API key or refresh token). Tokens are high-entropy values from crypto/rand,
// not user-chosen passwords: bcrypt's work factor exists to slow brute force
// against low-entropy secrets and would only add latency to the feed, the
// hottest endpoint in the system. Because lookup is by hash there is no
// secret-dependent comparison, so the timing side-channel that
// auth.HandleLogin guards against does not arise here.
func HashOpaqueToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// NewOpaqueToken returns a new 256-bit random bearer token, hex-encoded.
func NewOpaqueToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate opaque token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
