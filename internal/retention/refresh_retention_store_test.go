package retention

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTokenPruner_AgainstTheDatabase runs a pass as the server does: it deletes
// the refresh tokens that expired, and the revocations of tokens that expired a
// good while ago, not of one that just did.
func TestTokenPruner_AgainstTheDatabase(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	storetest.ClearRefreshTokens(t, store)
	userID := storetest.InsertRevocationTestUser(t, store)
	now := time.Now()
	refresh := func(expiresAt time.Time) string {
		t.Helper()
		_, hash := storetest.NewStoredRefreshToken(t, store, userID, expiresAt)
		return hash
	}
	revoke := func(expiresAt time.Time) string {
		t.Helper()
		jti := storetest.UniqueJTI(t)
		require.NoError(t, store.RevokeToken(ctx, jti, userID, expiresAt))
		return jti
	}
	expiredRefresh, liveRefresh := refresh(now.Add(-time.Minute)), refresh(now.Add(time.Hour))
	longExpired, justExpired, live := revoke(now.Add(-2*time.Hour)), revoke(now.Add(-30*time.Minute)), revoke(now.Add(time.Minute))

	pruner := newUnstartedTokenPruner(store, time.Hour)
	pruner.prune(pruner.ctx)

	assert.Zero(t, storetest.CountRefreshRows(t, store, expiredRefresh))
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, liveRefresh))
	assert.Zero(t, storetest.CountRevocationRows(t, store, longExpired))
	assert.Equal(t, 1, storetest.CountRevocationRows(t, store, justExpired))
	assert.Equal(t, 1, storetest.CountRevocationRows(t, store, live))
}
