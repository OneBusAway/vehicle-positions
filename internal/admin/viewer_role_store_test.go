package admin

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStore_AuditLog_ViewerRole: making an account a viewer, and taking the
// role away again, is recorded like any account change, through the same
// path the form and the API use, and the page names the roles. Ana's vehicle
// goes with the change to viewer, recorded as an unassignment.
func TestStore_AuditLog_ViewerRole(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	fx := storetest.NewAuditFixture(t, store)
	ctx := storetest.AsTestAdmin()
	mark := storetest.LastAuditID(t, store)

	vic, err := store.CreateUser(ctx, "Vic", "aud-vic@example.org", "a-password", model.RoleViewer)
	require.NoError(t, err)
	_, err = store.UpdateUser(ctx, fx.UserID, "Ana", "aud-ana@example.org", model.RoleViewer)
	require.NoError(t, err)
	_, err = store.UpdateUser(ctx, fx.UserID, "Ana", "aud-ana@example.org", model.RoleAdmin)
	require.NoError(t, err)

	rows := storetest.AuditRowsAfter(t, store, mark)
	require.Len(t, rows, 4)
	ana := strconv.FormatInt(fx.UserID, 10)
	for i, want := range []struct {
		id, action, before, after string
	}{
		{strconv.FormatInt(vic.ID, 10), audit.AuditCreate, "", `{"name":"Vic","email":"aud-vic@example.org","role":"viewer","active":true}`},
		{ana, audit.AuditUpdate, `{"name":"Ana","email":"aud-ana@example.org","role":"driver","active":true}`, `{"name":"Ana","email":"aud-ana@example.org","role":"viewer","active":true}`},
		{ana, audit.AuditUnassign, `{"vehicle_id":"aud-v"}`, ""},
		{ana, audit.AuditUpdate, `{"name":"Ana","email":"aud-ana@example.org","role":"viewer","active":true}`, `{"name":"Ana","email":"aud-ana@example.org","role":"admin","active":true}`},
	} {
		row := rows[i]
		require.NotNil(t, row.ActorID)
		assert.Equal(t, storetest.TestAuditActor.UserID, *row.ActorID)
		assert.Equal(t, audit.AuditUser, row.ObjectType)
		assert.Equal(t, want.id, row.ObjectID)
		assert.Equal(t, want.action, row.Action)
		for _, side := range []struct{ want, got string }{{want.before, row.Before}, {want.after, row.After}} {
			if side.want == "" {
				assert.Empty(t, side.got)
			} else {
				assert.JSONEq(t, side.want, side.got)
			}
		}
	}

	entries, err := store.ListAuditEntries(context.Background(), audit.AuditFilter{ObjectType: audit.AuditUser, ObjectID: ana, Limit: 3})
	require.NoError(t, err)
	require.Len(t, entries, 3)
	assert.Equal(t, []auditDetail{{Label: "Role", From: "Viewer", To: "Admin"}}, newAuditRow(entries[0], time.UTC, time.Now()).Details)
	assert.Equal(t, []auditDetail{{Label: "Role", From: "Driver", To: "Viewer"}}, newAuditRow(entries[2], time.UTC, time.Now()).Details)
}
