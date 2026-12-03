package app

import (
	"context"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStore_AuditLog_ServerChanges checks a change made with no admin on the
// context, as at startup or by reset-admin, is recorded with no actor.
func TestStore_AuditLog_ServerChanges(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	storetest.NewAuditFixture(t, store)
	mark := storetest.LastAuditID(t, store)

	require.NoError(t, resetAdmin(context.Background(), store, "aud-ana@example.org", "a-new-password"))

	rows := storetest.AuditRowsAfter(t, store, mark)
	require.Len(t, rows, 2, "given a new password, then made an admin")
	for _, r := range rows {
		assert.Nil(t, r.ActorID)
		assert.Empty(t, r.ActorEmail)
		assert.Empty(t, r.ActorIP)
	}
	assert.Equal(t, audit.AuditPassword, rows[0].Action)
	assert.Equal(t, audit.AuditUpdate, rows[1].Action)
	assert.JSONEq(t, `{"name":"Ana","email":"aud-ana@example.org","role":"admin","active":true}`, rows[1].After)
}
