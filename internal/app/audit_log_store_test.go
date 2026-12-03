package app

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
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

// TestStore_ListAuditEntries checks the reads behind the Audit log page: the
// newest first, a page at a time, narrowed to a kind of object, one object or
// one admin.
func TestStore_ListAuditEntries(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	fx := storetest.NewAuditFixture(t, store)
	// Admins no other test uses, so their rows are only these.
	first := audit.AuditActor{UserID: 2_000_000_041, Email: "aud-first@example.org", IP: "192.0.2.10"}
	second := audit.AuditActor{UserID: 2_000_000_042, Email: "aud-second@example.org", IP: "192.0.2.11"}
	as := func(a audit.AuditActor) context.Context {
		return context.WithValue(context.Background(), audit.AuditActorKey, a)
	}

	require.NoError(t, store.UpdateVehicleInfo(as(first), "aud-v", "One", "north"))
	require.NoError(t, store.UpdateVehicleInfo(as(first), "aud-v", "Two", "north"))
	require.NoError(t, store.SetVehicleActive(as(first), "aud-v2", false))
	require.NoError(t, store.SetUserPasswordAndRevokeSessions(as(second), fx.UserID, "a-new-password"))

	list := func(f audit.AuditFilter) []audit.AuditEntry {
		t.Helper()
		if f.Limit == 0 {
			f.Limit = 10
		}
		entries, err := store.ListAuditEntries(context.Background(), f)
		require.NoError(t, err)
		return entries
	}
	firstID := first.UserID

	t.Run("one admin, newest first", func(t *testing.T) {
		entries := list(audit.AuditFilter{ActorID: &firstID})
		require.Len(t, entries, 3)
		assert.Equal(t, []string{"aud-v2", "aud-v", "aud-v"}, []string{entries[0].ObjectID, entries[1].ObjectID, entries[2].ObjectID})
		assert.Greater(t, entries[0].ID, entries[1].ID)
		e := entries[1]
		require.NotNil(t, e.ActorID)
		assert.Equal(t, firstID, *e.ActorID)
		assert.Equal(t, first.Email, e.ActorEmail)
		assert.Equal(t, first.IP, e.ActorIP)
		assert.Equal(t, audit.AuditVehicle, e.ObjectType)
		assert.Equal(t, audit.AuditUpdate, e.Action)
		assert.JSONEq(t, `{"label":"One","agency_tag":"north","active":true}`, string(e.Before))
		assert.JSONEq(t, `{"label":"Two","agency_tag":"north","active":true}`, string(e.After))
		assert.WithinDuration(t, time.Now(), e.At, time.Minute)
	})

	t.Run("a page at a time", func(t *testing.T) {
		entries := list(audit.AuditFilter{ActorID: &firstID, Limit: 2, Offset: 1})
		require.Len(t, entries, 2)
		assert.Equal(t, "Two", auditFields(entries[0].After)["label"])
		assert.Equal(t, "One", auditFields(entries[1].After)["label"])
	})

	t.Run("one object", func(t *testing.T) {
		entries := list(audit.AuditFilter{ObjectType: audit.AuditVehicle, ObjectID: "aud-v"})
		require.Len(t, entries, 2)
		for _, e := range entries {
			assert.Equal(t, "aud-v", e.ObjectID)
		}
	})

	t.Run("one kind of object, from one admin", func(t *testing.T) {
		secondID := second.UserID
		entries := list(audit.AuditFilter{ObjectType: audit.AuditUser, ActorID: &secondID})
		require.Len(t, entries, 1)
		assert.Equal(t, audit.AuditPassword, entries[0].Action)
		assert.Nil(t, entries[0].Before, "a new password has no fields")
		assert.Nil(t, entries[0].After)
		assert.Equal(t, "Ana", entries[0].AccountName, "an account's row carries what it is called now")
		assert.Empty(t, list(audit.AuditFilter{ObjectType: audit.AuditVehicle, ActorID: &secondID}))
	})

	t.Run("an account's name is now's, until it is deleted", func(t *testing.T) {
		secondID := second.UserID
		_, err := store.UpdateUser(context.Background(), fx.UserID, "Ana Maria", "aud-ana@example.org", model.RoleDriver)
		require.NoError(t, err)
		entries := list(audit.AuditFilter{ActorID: &secondID})
		require.Len(t, entries, 1)
		assert.Equal(t, "Ana Maria", entries[0].AccountName)

		require.NoError(t, store.DeleteUser(context.Background(), fx.UserID))
		entries = list(audit.AuditFilter{ActorID: &secondID})
		require.Len(t, entries, 1)
		assert.Empty(t, entries[0].AccountName)
		for _, e := range list(audit.AuditFilter{ActorID: &firstID}) {
			assert.Empty(t, e.AccountName, "a vehicle's row has none")
		}
	})

	t.Run("a change the server made has no actor", func(t *testing.T) {
		require.NoError(t, store.UpdateVehicleInfo(context.Background(), "aud-v", "Three", "north"))
		entries := list(audit.AuditFilter{ObjectType: audit.AuditVehicle, ObjectID: "aud-v", Limit: 1})
		require.Len(t, entries, 1)
		assert.Nil(t, entries[0].ActorID)
		assert.Empty(t, entries[0].ActorEmail)
	})
}
