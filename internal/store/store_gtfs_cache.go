package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5"
)

// ErrNoCachedGTFSFeed is returned when no GTFS feed has been cached yet.
var ErrNoCachedGTFSFeed = errors.New("no cached GTFS feed")

// CachedGTFSFeed is the last GTFS static zip that downloaded and indexed cleanly.
type CachedGTFSFeed struct {
	Source     string
	Body       []byte
	FetchedAt  time.Time
	Validators rider.FeedValidators
}

// LoadGTFSFeed returns the cached feed, or ErrNoCachedGTFSFeed.
func (s *Store) LoadGTFSFeed(ctx context.Context) (*CachedGTFSFeed, error) {
	row, err := s.queries.GetGTFSFeedCache(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoCachedGTFSFeed
	}
	if err != nil {
		return nil, fmt.Errorf("load cached GTFS feed: %w", err)
	}
	return &CachedGTFSFeed{
		Source: row.Source, Body: row.Body, FetchedAt: row.FetchedAt.Time,
		Validators: rider.FeedValidators{ETag: row.Etag, LastModified: row.LastModified},
	}, nil
}

// LoadGTFSFeedValidators returns the validators for source without reading
// the cached ZIP. A cache for a different source has no matching validators.
func (s *Store) LoadGTFSFeedValidators(ctx context.Context, source string) (rider.FeedValidators, error) {
	row, err := s.queries.GetGTFSFeedCacheValidators(ctx, source)
	if errors.Is(err, pgx.ErrNoRows) {
		return rider.FeedValidators{}, nil
	}
	if err != nil {
		return rider.FeedValidators{}, fmt.Errorf("load cached GTFS validators: %w", err)
	}
	return rider.FeedValidators{ETag: row.Etag, LastModified: row.LastModified}, nil
}

// SaveGTFSFeed replaces the cached feed and its validators. For identical
// bytes from the same source, only changed validators need a write.
func (s *Store) SaveGTFSFeed(ctx context.Context, source string, body []byte, validators rider.FeedValidators) error {
	sum := sha256.Sum256(body)
	current, err := s.queries.GetGTFSFeedCacheDigest(ctx)
	if err == nil && current.Source == source && bytes.Equal(current.Sha256, sum[:]) {
		if current.Etag != validators.ETag || current.LastModified != validators.LastModified {
			if err := s.queries.UpdateGTFSFeedCacheValidators(ctx, db.UpdateGTFSFeedCacheValidatorsParams{
				Source: source, Sha256: sum[:], Etag: validators.ETag, LastModified: validators.LastModified,
			}); err != nil {
				return fmt.Errorf("save cached GTFS validators: %w", err)
			}
		}
		return nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read cached GTFS feed digest: %w", err)
	}
	if err := s.queries.UpsertGTFSFeedCache(ctx, db.UpsertGTFSFeedCacheParams{
		Source:       source,
		Body:         body,
		Sha256:       sum[:],
		Etag:         validators.ETag,
		LastModified: validators.LastModified,
	}); err != nil {
		return fmt.Errorf("save cached GTFS feed: %w", err)
	}
	return nil
}
