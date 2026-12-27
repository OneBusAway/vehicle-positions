package store_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

func TestStore_GTFSFeedCache_RoundTrip(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, "DELETE FROM gtfs_feed_cache")
	require.NoError(t, err)

	_, err = store.LoadGTFSFeed(ctx)
	assert.ErrorIs(t, err, ErrNoCachedGTFSFeed)

	const source = "https://agency.example/gtfs.zip"
	validators := rider.FeedValidators{ETag: `"feed-1"`, LastModified: "Fri, 25 Dec 2026 12:00:00 GMT"}
	require.NoError(t, store.SaveGTFSFeed(ctx, source, []byte("zip-1"), validators))
	feed, err := store.LoadGTFSFeed(ctx)
	require.NoError(t, err)
	assert.Equal(t, source, feed.Source)
	assert.Equal(t, []byte("zip-1"), feed.Body)
	assert.Equal(t, validators, feed.Validators)
	firstFetched := feed.FetchedAt

	// The same zip again is not rewritten, so fetched_at keeps the time the
	// cached content was first downloaded.
	require.NoError(t, store.SaveGTFSFeed(ctx, source, []byte("zip-1"), validators))
	feed, err = store.LoadGTFSFeed(ctx)
	require.NoError(t, err)
	assert.Equal(t, firstFetched, feed.FetchedAt)

	newValidators := rider.FeedValidators{ETag: `"updated-validator"`}
	require.NoError(t, store.SaveGTFSFeed(ctx, source, []byte("zip-1"), newValidators))
	feed, err = store.LoadGTFSFeed(ctx)
	require.NoError(t, err)
	assert.Equal(t, []byte("zip-1"), feed.Body)
	assert.Equal(t, firstFetched, feed.FetchedAt)
	assert.Equal(t, newValidators, feed.Validators)
	bySource, err := store.LoadGTFSFeedValidators(ctx, source)
	require.NoError(t, err)
	assert.Equal(t, newValidators, bySource)
	otherSource, err := store.LoadGTFSFeedValidators(ctx, source+"?other=1")
	require.NoError(t, err)
	assert.Equal(t, rider.FeedValidators{}, otherSource)

	require.NoError(t, store.SaveGTFSFeed(ctx, source, []byte("zip-2"), rider.FeedValidators{}))
	feed, err = store.LoadGTFSFeed(ctx)
	require.NoError(t, err)
	assert.Equal(t, []byte("zip-2"), feed.Body)
	assert.Equal(t, rider.FeedValidators{}, feed.Validators)

	var rows int
	require.NoError(t, store.Pool().QueryRow(ctx, "SELECT COUNT(*) FROM gtfs_feed_cache").Scan(&rows))
	assert.Equal(t, 1, rows, "only one feed is ever cached")
}
