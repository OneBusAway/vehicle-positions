package store_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStore_AuditLog_SignOutRecordedOnce: the second sign-out of a token adds
// nothing to the revocation list, so it records nothing either, whether it
// comes after the first or at the same time.
func TestStore_AuditLog_SignOutRecordedOnce(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	fx := storetest.NewAuditFixture(t, store)
	ctx := signingThrough(storetest.AsTestAdmin(), audit.AuditViaAPI)
	signOut := func(jti string) error {
		return store.RevokeToken(ctx, jti, fx.UserID, time.Now().Add(time.Hour))
	}

	t.Run("one after the other", func(t *testing.T) {
		mark := storetest.LastAuditID(t, store)
		require.NoError(t, signOut("aud-twice"))
		require.NoError(t, signOut("aud-twice"))
		rows := storetest.AuditRowsAfter(t, store, mark)
		require.Len(t, rows, 1)
		assert.Equal(t, audit.AuditSignOut, rows[0].Action)
	})

	t.Run("at the same time", func(t *testing.T) {
		mark := storetest.LastAuditID(t, store)
		const tabs = 6
		errs := make(chan error, tabs)
		for range tabs {
			go func() { errs <- signOut("aud-tabs") }()
		}
		for range tabs {
			require.NoError(t, <-errs)
		}
		assert.Len(t, storetest.AuditRowsAfter(t, store, mark), 1)
	})
}

// TestStore_AuditLog_OtherSessionsRecordNothing: a driver signs in and out
// with no row, and so even while none can be written. Neither does an actor
// that is making a change, not signing in or out.
func TestStore_AuditLog_OtherSessionsRecordNothing(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	driver := &model.User{ID: 7, Email: "aud-ana@example.org", Role: model.RoleDriver}
	for name, ctx := range map[string]context.Context{
		"a driver":                 audit.WithSessionActor(req, driver, audit.AuditViaAPI, false),
		"an admin making a change": storetest.AsTestAdmin(),
	} {
		t.Run(name, func(t *testing.T) {
			fx := storetest.NewAuditFixture(t, store)
			storetest.FailWrites(t, store, "BEFORE INSERT", "audit_log", "true", `RAISE EXCEPTION 'test failure';`)
			mark := storetest.LastAuditID(t, store)

			_, err := store.CreateRefreshToken(ctx, "aud-hash", storetest.CheckedUser(t, store, fx.UserID), time.Now().Add(time.Hour))
			require.NoError(t, err)
			require.NoError(t, store.RevokeToken(ctx, "aud-jti", fx.UserID, time.Now().Add(time.Hour)))

			assert.Empty(t, storetest.AuditRowsAfter(t, store, mark))
			assert.Equal(t, 1, storetest.CountRefreshRows(t, store, "aud-hash"))
			assert.Equal(t, 1, storetest.CountRevocationRows(t, store, "aud-jti"))
		})
	}
}

// TestStore_AuditLog_RenewalRecordsNothing: a token renewed is not a sign-in,
// even by an account whose sign-ins are recorded.
func TestStore_AuditLog_RenewalRecordsNothing(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	fx := storetest.NewAuditFixture(t, store)
	ctx := signingThrough(storetest.AsTestAdmin(), audit.AuditViaAPI)
	_, err := store.CreateRefreshToken(ctx, "aud-first", storetest.CheckedUser(t, store, fx.UserID), time.Now().Add(time.Hour))
	require.NoError(t, err)
	first, err := store.GetRefreshToken(ctx, "aud-first")
	require.NoError(t, err)
	mark := storetest.LastAuditID(t, store)

	_, rotated, err := store.RotateRefreshToken(ctx, first.ID, "aud-second", fx.UserID, time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.True(t, rotated)

	assert.Empty(t, storetest.AuditRowsAfter(t, store, mark))
}
