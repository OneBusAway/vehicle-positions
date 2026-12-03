package store_test

import (
	"context"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

// TestStore_RecordFailedSignIns pins the row: about the account, by no one,
// from the address.
func TestStore_RecordFailedSignIns(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	fx := storetest.NewAuditFixture(t, store)
	mark := storetest.LastAuditID(t, store)

	f := FailedSignIn{UserID: fx.UserID, IP: "198.51.100.9", Via: audit.AuditViaAdmin}
	require.NoError(t, store.RecordFailedSignIns(context.Background(), f, 37))

	rows := storetest.AuditRowsAfter(t, store, mark)
	require.Len(t, rows, 1)
	assert.JSONEq(t, `{"via":"admin","attempts":37}`, rows[0].After)
	rows[0].After = ""
	assert.Equal(t, storetest.StoredAuditRow{ActorIP: "198.51.100.9", ObjectType: audit.AuditSession, ObjectID: storetest.IDText(fx.UserID), Action: audit.AuditSignInFail}, rows[0])

	entries, err := store.ListAuditEntries(context.Background(), audit.AuditFilter{ObjectType: audit.AuditSession, ObjectID: storetest.IDText(fx.UserID), Limit: 10})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Nil(t, entries[0].ActorID)
	assert.Equal(t, "Ana", entries[0].AccountName)
}
