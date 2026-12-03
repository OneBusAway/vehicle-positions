package store_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

func TestStore_ImportVehicles_RoundTrip(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	storetest.AddImportVehicle(t, store, "imp-old", "Old", true)
	storetest.AddImportVehicle(t, store, "imp-off", "Off", false)
	rows := []VehicleImportRow{
		{Line: 2, ID: "imp-new", Label: "New", AgencyTag: "north"},
		{Line: 3, ID: "imp-old", Label: "Old 2"},
		{Line: 4, ID: "imp-off", Label: "Off"},
	}

	plan, err := store.PlanVehicleImport(ctx, rows)
	require.NoError(t, err)
	assert.Equal(t, []ImportOutcome{
		{Status: ImportNew},
		{Status: ImportUpdate, Changes: []string{"label was Old"}},
		{Status: ImportUnchanged, Note: "stays deactivated"},
	}, plan)
	n, _, _ := storetest.CountImportRows(t, store)
	assert.Equal(t, 2, n, "a plan writes nothing")

	got, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), rows)
	require.NoError(t, err)
	assert.Equal(t, plan, got)

	v, err := store.GetVehicle(ctx, "imp-new")
	require.NoError(t, err)
	assert.Equal(t, VehicleResponse{ID: "imp-new", Label: "New", AgencyTag: "north", Active: true, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt}, *v)
	v, err = store.GetVehicle(ctx, "imp-old")
	require.NoError(t, err)
	assert.Equal(t, "Old 2", v.Label)
	v, err = store.GetVehicle(ctx, "imp-off")
	require.NoError(t, err)
	assert.False(t, v.Active, "an import never reactivates a vehicle")

	again, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), rows)
	require.NoError(t, err)
	assert.Equal(t, []ImportStatus{ImportUnchanged, ImportUnchanged, ImportUnchanged}, storetest.Statuses(again))
}

func TestStore_ImportVehicles_AllOrNothing(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	storetest.AddImportVehicle(t, store, "imp-old", "Old", true)
	rows := []VehicleImportRow{
		{Line: 2, ID: "imp-a", Label: "A"},
		{Line: 3, ID: "imp-old", Label: "Changed"},
		{Line: 4, ID: "imp-z-last", Label: "Last"},
	}

	t.Run("the last write fails", func(t *testing.T) {
		storetest.FailWrites(t, store, "BEFORE INSERT", "vehicles", "NEW.id = 'imp-z-last'", `RAISE EXCEPTION 'test failure';`)
		_, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), rows)
		require.Error(t, err)
		vehicles, _, _ := storetest.CountImportRows(t, store)
		assert.Equal(t, 1, vehicles, "no vehicle created")
		v, err := store.GetVehicle(ctx, "imp-old")
		require.NoError(t, err)
		assert.Equal(t, "Old", v.Label, "no vehicle updated")
	})

	t.Run("the last vehicle was created meanwhile", func(t *testing.T) {
		// The insert skips the row, as ON CONFLICT DO NOTHING does when
		// another admin created the id after the plan read it.
		storetest.FailWrites(t, store, "BEFORE INSERT", "vehicles", "NEW.id = 'imp-z-last'", `RETURN NULL;`)
		got, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), rows)
		require.NoError(t, err)
		assert.Equal(t, ImportOutcome{Status: ImportError, Reason: "vehicle id already exists"}, got[2])
		vehicles, _, _ := storetest.CountImportRows(t, store)
		assert.Equal(t, 1, vehicles)
		v, err := store.GetVehicle(ctx, "imp-old")
		require.NoError(t, err)
		assert.Equal(t, "Old", v.Label)
	})

	t.Run("the last vehicle was removed meanwhile", func(t *testing.T) {
		storetest.FailWrites(t, store, "BEFORE UPDATE", "vehicles", "NEW.id = 'imp-old'", `RETURN NULL;`)
		got, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), []VehicleImportRow{rows[0], rows[1]})
		require.NoError(t, err)
		assert.Equal(t, ImportOutcome{Status: ImportError, Reason: "vehicle not found"}, got[1])
		vehicles, _, _ := storetest.CountImportRows(t, store)
		assert.Equal(t, 1, vehicles, "the vehicle before it isn't created")
	})
}

// TestStore_ImportVehicles_WritesInIDOrder: an import writes its vehicles in id
// order, which the audit log shows, and answers in the file's. Ids that differ
// only in case are two vehicles.
func TestStore_ImportVehicles_WritesInIDOrder(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	storetest.AddImportVehicle(t, store, "imp-off", "Off", false)
	storetest.AddImportVehicle(t, store, "imp-Bus", "Upper", true)
	storetest.AddImportVehicle(t, store, "imp-same", "Same", true)
	rows := []VehicleImportRow{
		{Line: 2, ID: "imp-off", Label: "Off 2", AgencyTag: "north"},
		{Line: 3, ID: "imp-bus", Label: "Lower"},
		{Line: 4, ID: "imp-same", Label: "Same"},
		{Line: 5, ID: "imp-Bus", Label: "Upper 2"},
		{Line: 6, ID: "imp-a", Label: "A", AgencyTag: "south"},
	}
	want := []ImportOutcome{
		{Status: ImportUpdate, Changes: []string{"label was Off", "agency tag was empty"}, Note: "stays deactivated"},
		{Status: ImportNew},
		{Status: ImportUnchanged},
		{Status: ImportUpdate, Changes: []string{"label was Upper"}},
		{Status: ImportNew},
	}
	mark := storetest.LastAuditID(t, store)

	got, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), rows)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	for _, row := range rows {
		v, err := store.GetVehicle(ctx, row.ID)
		require.NoError(t, err)
		assert.Equal(t, []string{row.Label, row.AgencyTag}, []string{v.Label, v.AgencyTag}, row.ID)
		assert.Equal(t, row.ID != "imp-off", v.Active, row.ID)
	}

	audited := storetest.AuditRowsAfter(t, store, mark)
	wantAudit := []wantAuditRow{
		{audit.AuditVehicle, "imp-Bus", audit.AuditUpdate, `{"label":"Upper","agency_tag":"","active":true}`, `{"label":"Upper 2","agency_tag":"","active":true}`},
		{audit.AuditVehicle, "imp-a", audit.AuditCreate, "", `{"label":"A","agency_tag":"south","active":true}`},
		{audit.AuditVehicle, "imp-bus", audit.AuditCreate, "", `{"label":"Lower","agency_tag":"","active":true}`},
		{audit.AuditVehicle, "imp-off", audit.AuditUpdate, `{"label":"Off","agency_tag":"","active":false}`, `{"label":"Off 2","agency_tag":"north","active":false}`},
	}
	require.Len(t, audited, len(wantAudit), "the unchanged vehicle has no row")
	for i, w := range wantAudit {
		a := audited[i]
		assert.Equal(t, []string{w.ObjectType, w.ObjectID, w.Action}, []string{a.ObjectType, a.ObjectID, a.Action}, "row %d", i)
		assertAuditJSON(t, w.Before, a.Before, "before")
		assertAuditJSON(t, w.After, a.After, "after")
	}
}

// importResult is what an import running beside another answered.
type importResult struct {
	outcomes []ImportOutcome
	err      error
}

// TestStore_ImportVehicles_OppositeOrdersQueue: two imports that list the same
// vehicles in opposite orders queue behind each other. Written in file order,
// each would hold its first vehicle while it waited for the other's, and
// Postgres would abort one of them.
func TestStore_ImportVehicles_OppositeOrdersQueue(t *testing.T) {
	const exists = "vehicle id already exists"
	tests := []struct {
		name string
		// The vehicles that exist before the imports.
		existing []string
		// What the second import's rows for imp-v2, the gate and imp-v1 get,
		// and which import's labels are left.
		second []ImportStatus
		reason string
		label  string
	}{
		{"vehicles both update", []string{"imp-v1", "imp-v2"}, []ImportStatus{ImportUpdate, ImportUpdate, ImportUpdate}, "", "second"},
		{"vehicles both create", nil, []ImportStatus{ImportNew, ImportUpdate, ImportError}, exists, "first"},
		{"one of each", []string{"imp-v1"}, []ImportStatus{ImportError, ImportUpdate, ImportUpdate}, exists, "first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := storetest.NewImportTestStore(t)
			for _, id := range append([]string{"imp-v1-gate"}, tt.existing...) {
				storetest.AddImportVehicle(t, store, id, "old", true)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			run := func(label string, ids ...string) chan importResult {
				rows := make([]VehicleImportRow, len(ids))
				for i, id := range ids {
					rows[i] = VehicleImportRow{Line: i + 2, ID: id, Label: label}
				}
				done := make(chan importResult, 1)
				go func() {
					got, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), rows)
					done <- importResult{got, err}
				}()
				return done
			}

			// The gate, which comes between the two by id, is held, so the
			// first import stops there holding imp-v1.
			holder, release := holdVehicle(t, store, "imp-v1-gate")
			first := run("first", "imp-v1", "imp-v1-gate", "imp-v2")
			require.Eventually(t, func() bool { return len(first) == 1 || blockedBehind(store, holder, 1) == 1 },
				5*time.Second, 10*time.Millisecond, "the first import neither finished nor waited")
			second := run("second", "imp-v2", "imp-v1-gate", "imp-v1")
			// The second waits for imp-v1, or at the gate too.
			require.Eventually(t, func() bool {
				return len(second) == 1 || blockedBehind(store, holder, 1)+blockedBehind(store, holder, 2) >= 2
			}, 5*time.Second, 10*time.Millisecond, "the second import neither finished nor waited")
			release()

			got := <-first
			require.NoError(t, got.err)
			assert.False(t, ImportFailed(got.outcomes), "%+v", got.outcomes)
			got = <-second
			require.NoError(t, got.err)
			assert.Equal(t, tt.second, storetest.Statuses(got.outcomes))
			for _, o := range got.outcomes {
				if o.Status == ImportError {
					assert.Equal(t, tt.reason, o.Reason)
				}
			}
			for _, id := range []string{"imp-v1", "imp-v1-gate", "imp-v2"} {
				v, err := store.GetVehicle(ctx, id)
				require.NoError(t, err)
				assert.Equal(t, tt.label, v.Label, id)
			}
		})
	}
}

// TestStore_ImportVehicles_QueuesWithADriverImport: a driver import locks the
// vehicles it assigns in id order, and so does a vehicle import that lists them
// in another.
func TestStore_ImportVehicles_QueuesWithADriverImport(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	for _, id := range []string{"imp-v1", "imp-v1-gate", "imp-v2"} {
		storetest.AddImportVehicle(t, store, id, "old", true)
	}
	ana := storetest.AddImportUser(t, store, "Ana", "imp-ana@example.org", model.RoleDriver)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Another confirm of its preview, not yet committed, stops the driver
	// import as its transaction opens, before it locks a vehicle.
	preview := storetest.NewTestPreview(t)
	confirm, err := dedicatedConn(t).Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = confirm.Rollback(context.Background()) })
	_, err = confirm.Exec(ctx, "INSERT INTO import_confirmations (signature, expires_at) VALUES ($1, $2)", preview.Signature, preview.Expires)
	require.NoError(t, err)
	var confirmPID int
	require.NoError(t, confirm.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&confirmPID))
	drivers := make(chan importResult, 1)
	go func() {
		rows := []DriverImportRow{{Line: 2, Email: "imp-ana@example.org", Name: "Ana", VehicleIDs: []string{"imp-v1", "imp-v2"}}}
		got, err := store.ImportDrivers(ctx, preview, rows, storetest.NoPassword)
		drivers <- importResult{got, err}
	}()
	require.Eventually(t, func() bool { return len(drivers) == 1 || blockedBehind(store, confirmPID, 1) == 1 },
		5*time.Second, 10*time.Millisecond, "the driver import neither finished nor waited")

	// The vehicle import stops at the gate holding one of the two vehicles,
	// and the driver import then goes on until it wants that one.
	holder, release := holdVehicle(t, store, "imp-v1-gate")
	vehicles := make(chan importResult, 1)
	go func() {
		rows := []VehicleImportRow{{Line: 2, ID: "imp-v2", Label: "new"}, {Line: 3, ID: "imp-v1-gate", Label: "new"}, {Line: 4, ID: "imp-v1", Label: "new"}}
		got, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), rows)
		vehicles <- importResult{got, err}
	}()
	require.Eventually(t, func() bool { return len(vehicles) == 1 || blockedBehind(store, holder, 1) == 1 },
		5*time.Second, 10*time.Millisecond, "the vehicle import neither finished nor waited")
	require.NoError(t, confirm.Rollback(ctx))
	require.Eventually(t, func() bool { return len(drivers) == 1 || blockedBehind(store, holder, 2) == 1 },
		5*time.Second, 10*time.Millisecond, "the driver import neither finished nor waited")
	release()

	got := <-vehicles
	require.NoError(t, got.err)
	assert.Equal(t, []ImportStatus{ImportUpdate, ImportUpdate, ImportUpdate}, storetest.Statuses(got.outcomes))
	got = <-drivers
	require.NoError(t, got.err)
	assert.Equal(t, []ImportStatus{ImportUpdate}, storetest.Statuses(got.outcomes))
	assert.ElementsMatch(t, []string{"imp-v1", "imp-v2"}, storetest.AssignedVehicles(t, store, ana))
}

func TestStore_ImportDrivers_RoundTrip(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	storetest.AddImportVehicle(t, store, "imp-v1", "V1", true)
	storetest.AddImportVehicle(t, store, "imp-v2", "V2", true)
	rows := []DriverImportRow{{Line: 2, Email: "imp-ana@example.org", Name: "Ana", VehicleIDs: []string{"imp-v1", "imp-v2"}}}

	plan, err := store.PlanDriverImport(ctx, rows)
	require.NoError(t, err)
	assert.Equal(t, []ImportOutcome{{Status: ImportNew}}, plan)
	_, users, _ := storetest.CountImportRows(t, store)
	assert.Equal(t, 0, users, "a plan writes nothing")

	got, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), rows, func() string { return "abcd-efgh-jkmn" })
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, ImportNew, got[0].Status)
	assert.Equal(t, "abcd-efgh-jkmn", got[0].Password)
	require.NotZero(t, got[0].UserID)

	u := storetest.ReadImportedUser(t, store, got[0].UserID)
	assert.Equal(t, "Ana", u.Name)
	assert.Equal(t, "imp-ana@example.org", u.Email)
	assert.Equal(t, model.RoleDriver, u.Role)
	assert.True(t, u.Active)
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(u.Hash), []byte("abcd-efgh-jkmn")))
	assert.ElementsMatch(t, []string{"imp-v1", "imp-v2"}, storetest.AssignedVehicles(t, store, got[0].UserID))

	again, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), rows, storetest.NoPassword)
	require.NoError(t, err)
	assert.Equal(t, []ImportOutcome{{Status: ImportUnchanged, UserID: got[0].UserID}}, again)
}

func TestStore_ImportDrivers_ChangesOnlyNameAndAssignments(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	storetest.AddImportVehicle(t, store, "imp-v1", "V1", true)
	storetest.AddImportVehicle(t, store, "imp-v2", "V2", true)
	bo := storetest.AddImportUser(t, store, "Bo", "Imp-Bo@Example.org", model.RoleDriver)
	_, err := store.CreateAssignment(ctx, bo, "imp-v1")
	require.NoError(t, err)
	cy := storetest.AddImportUser(t, store, "Cy", "imp-cy@example.org", model.RoleDriver)
	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, cy, false))
	beforeBo, beforeCy := storetest.ReadImportedUser(t, store, bo), storetest.ReadImportedUser(t, store, cy)

	rows := []DriverImportRow{
		{Line: 2, Email: "imp-bo@example.org", Name: "Bo Bell", VehicleIDs: []string{"imp-v1", "imp-v2"}},
		{Line: 3, Email: "imp-cy@example.org", Name: "Cy"},
	}
	want := []ImportOutcome{
		{Status: ImportUpdate, Changes: []string{"name was Bo", "adds imp-v2"}},
		{Status: ImportUnchanged, Note: "stays deactivated", Deactivated: true},
	}
	plan, err := store.PlanDriverImport(ctx, rows)
	require.NoError(t, err)
	assert.Equal(t, want, plan)

	got, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), rows, storetest.NoPassword)
	require.NoError(t, err)
	want[0].UserID, want[1].UserID = bo, cy
	assert.Equal(t, want, got)

	afterBo := storetest.ReadImportedUser(t, store, bo)
	assert.Equal(t, "Bo Bell", afterBo.Name)
	afterBo.Name = beforeBo.Name
	assert.Equal(t, beforeBo, afterBo, "the email as stored, the password, the role, the active flag and the sessions stay")
	assert.ElementsMatch(t, []string{"imp-v1", "imp-v2"}, storetest.AssignedVehicles(t, store, bo))
	assert.Equal(t, beforeCy, storetest.ReadImportedUser(t, store, cy))
	_, users, _ := storetest.CountImportRows(t, store)
	assert.Equal(t, 2, users, "the mixed-case email matched its account rather than making a second one")
}

func TestStore_ImportDrivers_NeverTouchesAnAdmin(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	storetest.AddImportVehicle(t, store, "imp-v1", "V1", true)
	admin := storetest.AddImportUser(t, store, "Admin", "Imp-Admin@example.org", model.RoleAdmin)
	before := storetest.ReadImportedUser(t, store, admin)
	rows := []DriverImportRow{{Line: 2, Email: "imp-admin@example.org", Name: "Renamed", VehicleIDs: []string{"imp-v1"}}}

	want := []ImportOutcome{{Status: ImportError, Reason: "this email belongs to an admin account"}}
	plan, err := store.PlanDriverImport(ctx, rows)
	require.NoError(t, err)
	assert.Equal(t, want, plan)
	got, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), rows, storetest.NoPassword)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, before, storetest.ReadImportedUser(t, store, admin))
	assert.Empty(t, storetest.AssignedVehicles(t, store, admin))
}

func TestStore_ImportDrivers_RowErrors(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	storetest.AddImportVehicle(t, store, "imp-off", "Off", false)

	plan, err := store.PlanDriverImport(ctx, []DriverImportRow{
		{Line: 2, Email: "imp-eve@example.org", Name: "Eve", VehicleIDs: []string{"imp-off", "imp-missing"}},
	})
	require.NoError(t, err)
	assert.Equal(t, []ImportOutcome{
		{Status: ImportError, Reason: "vehicle imp-off is inactive; vehicle imp-missing not found"},
	}, plan)
}

// A request that ends while passwords hash writes nothing.
func TestStore_ImportDrivers_CanceledWhileHashing(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), []DriverImportRow{{Line: 2, Email: "imp-ana@example.org", Name: "Ana"}}, func() string {
		cancel()
		return "abcd-efgh-jkmn"
	})
	require.ErrorIs(t, err, context.Canceled)
	_, users, _ := storetest.CountImportRows(t, store)
	assert.Equal(t, 0, users)
}

// The preview is recorded in the import's own transaction, so an import that
// fails, on a database error or on a row, leaves it to be confirmed again.
func TestStore_Import_FailedImportLeavesPreviewUsable(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	preview := storetest.NewTestPreview(t)
	rows := []VehicleImportRow{{Line: 2, ID: "imp-a", Label: "A"}, {Line: 3, ID: "imp-last", Label: "Last"}}

	t.Run("a write fails", func(t *testing.T) {
		storetest.FailWrites(t, store, "BEFORE INSERT", "vehicles", "NEW.id = 'imp-last'", `RAISE EXCEPTION 'test failure';`)
		_, err := store.ImportVehicles(ctx, preview, rows)
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrPreviewImported)
	})
	t.Run("a row fails", func(t *testing.T) {
		storetest.FailWrites(t, store, "BEFORE INSERT", "vehicles", "NEW.id = 'imp-last'", `RETURN NULL;`)
		got, err := store.ImportVehicles(ctx, preview, rows)
		require.NoError(t, err)
		assert.Equal(t, ImportError, got[1].Status)
	})

	got, err := store.ImportVehicles(ctx, preview, rows)
	require.NoError(t, err)
	assert.Equal(t, []ImportStatus{ImportNew, ImportNew}, storetest.Statuses(got))
}

// Records are kept an hour past their preview's expiry, then dropped by the
// next import.
func TestStore_Import_OldConfirmationsDropped(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	stale, kept := storetest.NewTestPreview(t), storetest.NewTestPreview(t)
	for _, c := range []struct {
		sig     []byte
		expires time.Time
	}{
		{stale.Signature, time.Now().Add(-ImportPreviewLifetime - time.Minute)},
		{kept.Signature, time.Now().Add(-ImportPreviewLifetime + time.Minute)},
	} {
		_, err := store.Pool().Exec(ctx, `INSERT INTO import_confirmations (signature, expires_at) VALUES ($1, $2)`, c.sig, c.expires)
		require.NoError(t, err)
	}

	_, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), []VehicleImportRow{{Line: 2, ID: "imp-a", Label: "A"}})
	require.NoError(t, err)
	recorded := func(sig []byte) bool {
		var n int
		require.NoError(t, store.Pool().QueryRow(ctx, `SELECT count(*) FROM import_confirmations WHERE signature = $1`, sig).Scan(&n))
		return n == 1
	}
	assert.False(t, recorded(stale.Signature))
	assert.True(t, recorded(kept.Signature))
}

// TestStore_ImportDrivers_RenameKeepsAChangeMadeMeanwhile: the plans read an
// account without locking it, so another admin can change it before the
// import renames it. The rename leaves that change as it is: an account made
// a viewer or an admin is not the import's to touch, and a new email stays.
func TestStore_ImportDrivers_RenameKeepsAChangeMadeMeanwhile(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	tests := []struct {
		name   string
		change string
		// reason is the row's error, "" when the import goes through.
		reason string
		role   string
		email  string
	}{
		{name: "made a viewer", change: "role = 'viewer'",
			reason: "this account was made a viewer meanwhile; preview the file again",
			role:   model.RoleViewer, email: "aud-ana@example.org"},
		{name: "made an admin", change: "role = 'admin'",
			reason: "this account was made an admin meanwhile; preview the file again",
			role:   model.RoleAdmin, email: "aud-ana@example.org"},
		{name: "given a new email", change: "email = 'aud-ana2@example.org'",
			role: model.RoleDriver, email: "aud-ana2@example.org"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := storetest.NewAuditFixture(t, store)
			ctx, cancel := context.WithTimeout(storetest.AsTestAdmin(), 30*time.Second)
			defer cancel()

			// The other admin's change, made and not yet committed.
			holder, err := dedicatedConn(t).Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			_, err = holder.Exec(ctx, "UPDATE users SET "+tt.change+" WHERE id = $1", fx.UserID)
			require.NoError(t, err)
			var pid int
			require.NoError(t, holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))

			// Both plans read Ana as the driver she was: renamed, and given aud-v2.
			rows := []DriverImportRow{{Line: 2, Email: "aud-ana@example.org", Name: "Ana Maria", VehicleIDs: []string{"aud-v2"}}}
			type result struct {
				outcomes []ImportOutcome
				err      error
			}
			mark := storetest.LastAuditID(t, store)
			done := make(chan result, 1)
			go func() {
				got, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), rows, storetest.NoPassword)
				done <- result{got, err}
			}()
			require.Eventually(t, func() bool { return len(done) == 1 || blockedBehind(store, pid, 1) == 1 },
				5*time.Second, 10*time.Millisecond, "the import neither finished nor waited")
			assert.Empty(t, done, "the rename went ahead while the change was open")
			require.NoError(t, holder.Commit(ctx))
			got := <-done
			require.NoError(t, got.err)

			u, err := store.GetUser(context.Background(), fx.UserID)
			require.NoError(t, err)
			assert.Equal(t, tt.role, u.Role)
			assert.Equal(t, tt.email, u.Email)
			written := storetest.AuditRowsAfter(t, store, mark)
			if tt.reason != "" {
				assert.Equal(t, []ImportOutcome{{Status: ImportError, Reason: tt.reason}}, got.outcomes)
				assert.Equal(t, "Ana", u.Name)
				assert.Equal(t, []string{"aud-v"}, storetest.AssignedVehicles(t, store, fx.UserID))
				assert.Empty(t, written)
				return
			}
			require.Len(t, got.outcomes, 1)
			assert.Equal(t, ImportUpdate, got.outcomes[0].Status)
			assert.Equal(t, "Ana Maria", u.Name)
			assert.ElementsMatch(t, []string{"aud-v", "aud-v2"}, storetest.AssignedVehicles(t, store, fx.UserID))
			require.Len(t, written, 2)
			assert.Equal(t, audit.AuditUpdate, written[0].Action)
			assert.JSONEq(t, `{"name":"Ana","email":"aud-ana2@example.org","role":"driver","active":true}`, written[0].Before)
			assert.JSONEq(t, `{"name":"Ana Maria","email":"aud-ana2@example.org","role":"driver","active":true}`, written[0].After)
			assert.Equal(t, audit.AuditAssign, written[1].Action)
		})
	}
}

// TestStore_ImportDrivers_UpdateRefusesAnAccountChangedMeanwhile: a row that
// only adds a vehicle reads the account again under the lock, as a rename
// does, so an account made an admin while the import ran gets no vehicle. An
// account removed meanwhile fails its row, rename or not, rather than the
// whole import.
func TestStore_ImportDrivers_UpdateRefusesAnAccountChangedMeanwhile(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	const removed = "an account with this email was removed meanwhile; preview the file again"
	tests := []struct {
		name   string
		change string
		// rowName is the file's name for Ana: "Ana" only adds aud-v2.
		rowName string
		reason  string
	}{
		{name: "made an admin, a row that only adds a vehicle", change: "UPDATE users SET role = 'admin' WHERE id = $1",
			rowName: "Ana", reason: "this account was made an admin meanwhile; preview the file again"},
		{name: "removed, a row that only adds a vehicle", change: "DELETE FROM users WHERE id = $1",
			rowName: "Ana", reason: removed},
		{name: "removed, a row that renames", change: "DELETE FROM users WHERE id = $1",
			rowName: "Ana Maria", reason: removed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fx := storetest.NewAuditFixture(t, store)
			ctx, cancel := context.WithTimeout(storetest.AsTestAdmin(), 30*time.Second)
			defer cancel()

			// The other admin's change, made and not yet committed.
			holder, err := dedicatedConn(t).Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			_, err = holder.Exec(ctx, tt.change, fx.UserID)
			require.NoError(t, err)
			var pid int
			require.NoError(t, holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))

			// Both plans read Ana as the driver she was, and give her aud-v2.
			rows := []DriverImportRow{{Line: 2, Email: "aud-ana@example.org", Name: tt.rowName, VehicleIDs: []string{"aud-v2"}}}
			type result struct {
				outcomes []ImportOutcome
				err      error
			}
			mark := storetest.LastAuditID(t, store)
			done := make(chan result, 1)
			go func() {
				got, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), rows, storetest.NoPassword)
				done <- result{got, err}
			}()
			require.Eventually(t, func() bool { return len(done) == 1 || blockedBehind(store, pid, 1) == 1 },
				5*time.Second, 10*time.Millisecond, "the import neither finished nor waited")
			assert.Empty(t, done, "the import went ahead while the change was open")
			require.NoError(t, holder.Commit(ctx))
			got := <-done
			require.NoError(t, got.err)

			assert.Equal(t, []ImportOutcome{{Status: ImportError, Reason: tt.reason}}, got.outcomes)
			assert.Empty(t, storetest.AuditRowsAfter(t, store, mark))
			assigned, err := store.ListAssignmentsByVehicle(context.Background(), "aud-v2")
			require.NoError(t, err)
			assert.Empty(t, assigned)
		})
	}
}

// TestStore_ImportDrivers_OppositeOrdersQueue: an import locks the accounts it
// updates in id order, whatever order its file lists them in, so two imports
// that update Ana and Bo in opposite orders queue behind each other. Locked in
// file order, each would hold one account while it waited for the other's,
// and Postgres would abort one of them.
func TestStore_ImportDrivers_OppositeOrdersQueue(t *testing.T) {
	tests := []struct {
		name string
		// The names each import gives Ana and Bo; a row that keeps the name
		// only adds the import's vehicle.
		first, second [2]string
	}{
		{name: "rows that rename", first: [2]string{"Ana 1", "Bo 1"}, second: [2]string{"Ana 2", "Bo 2"}},
		{name: "rows that only add a vehicle", first: [2]string{"Ana", "Bo"}, second: [2]string{"Ana", "Bo"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := storetest.NewImportTestStore(t)
			storetest.AddImportVehicle(t, store, "imp-v1", "V1", true)
			storetest.AddImportVehicle(t, store, "imp-v2", "V2", true)
			ana := storetest.AddImportUser(t, store, "Ana", "imp-ana@example.org", model.RoleDriver)
			bo := storetest.AddImportUser(t, store, "Bo", "imp-bo@example.org", model.RoleDriver)
			require.Less(t, ana, bo, "Ana's account is the one locked first")
			first := []DriverImportRow{
				{Line: 2, Email: "imp-bo@example.org", Name: tt.first[1], VehicleIDs: []string{"imp-v1"}},
				{Line: 3, Email: "imp-ana@example.org", Name: tt.first[0], VehicleIDs: []string{"imp-v1"}},
			}
			second := []DriverImportRow{
				{Line: 2, Email: "imp-ana@example.org", Name: tt.second[0], VehicleIDs: []string{"imp-v2"}},
				{Line: 3, Email: "imp-bo@example.org", Name: tt.second[1], VehicleIDs: []string{"imp-v2"}},
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			// Bo's row held, as a token refresh holds it (LockUser), so the
			// first import stops at Bo holding whatever it locked before him.
			holder, err := dedicatedConn(t).Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			_, err = holder.Exec(ctx, "SELECT id FROM users WHERE id = $1 FOR UPDATE", bo)
			require.NoError(t, err)
			var pid int
			require.NoError(t, holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))

			type result struct {
				outcomes []ImportOutcome
				err      error
			}
			run := func(rows []DriverImportRow) chan result {
				done := make(chan result, 1)
				go func() {
					got, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), rows, storetest.NoPassword)
					done <- result{got, err}
				}()
				return done
			}
			firstDone := run(first)
			require.Eventually(t, func() bool { return len(firstDone) == 1 || blockedBehind(store, pid, 1) == 1 },
				5*time.Second, 10*time.Millisecond, "the first import neither finished nor waited")
			secondDone := run(second)
			// The second waits on an account the first holds, or on Bo too.
			require.Eventually(t, func() bool {
				return len(secondDone) == 1 || blockedBehind(store, pid, 1)+blockedBehind(store, pid, 2) >= 2
			}, 5*time.Second, 10*time.Millisecond, "the second import neither finished nor waited")
			require.NoError(t, holder.Commit(ctx))

			for _, done := range []chan result{firstDone, secondDone} {
				got := <-done
				require.NoError(t, got.err)
				assert.Equal(t, []ImportStatus{ImportUpdate, ImportUpdate}, storetest.Statuses(got.outcomes))
			}
			assert.ElementsMatch(t, []string{"imp-v1", "imp-v2"}, storetest.AssignedVehicles(t, store, ana))
			assert.ElementsMatch(t, []string{"imp-v1", "imp-v2"}, storetest.AssignedVehicles(t, store, bo))
			assert.Equal(t, tt.second[0], storetest.ReadImportedUser(t, store, ana).Name, "the second import, which waited, wrote last")
			assert.Equal(t, tt.second[1], storetest.ReadImportedUser(t, store, bo).Name)
		})
	}
}

// TestStore_ImportDrivers_NewAccountsInOppositeOrdersQueue: two imports that
// create the same drivers in opposite orders queue behind each other, and the
// second is told the accounts exist. Created in file order, each would hold its
// first email while it waited for the other's, and Postgres would abort one of
// them.
func TestStore_ImportDrivers_NewAccountsInOppositeOrdersQueue(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	storetest.AddImportVehicle(t, store, "imp-v1", "V1", true)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := func(emails ...string) chan importResult {
		rows := make([]DriverImportRow, len(emails))
		for i, email := range emails {
			rows[i] = DriverImportRow{Line: i + 2, Email: email, Name: email, VehicleIDs: []string{"imp-v1"}}
		}
		done := make(chan importResult, 1)
		go func() {
			made := 0
			got, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), rows, func() string {
				made++
				return fmt.Sprintf("password %d", made)
			})
			done <- importResult{got, err}
		}()
		return done
	}
	const ana, gate, zed = "imp-ana@example.org", "imp-gate@example.org", "imp-zed@example.org"

	// The gate's email, which comes between the two, is being taken by someone
	// else, so the first import stops there holding Ana's.
	holder, err := dedicatedConn(t).Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	_, err = holder.Exec(ctx, "INSERT INTO users (name, email, password_hash, role) VALUES ('Gate', $1, 'x', 'driver')", gate)
	require.NoError(t, err)
	var pid int
	require.NoError(t, holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))
	first := run(ana, gate, zed)
	require.Eventually(t, func() bool { return len(first) == 1 || blockedBehind(store, pid, 1) == 1 },
		5*time.Second, 10*time.Millisecond, "the first import neither finished nor waited")
	second := run(zed, gate, ana)
	// The second waits for Ana's email, or at the gate too.
	require.Eventually(t, func() bool {
		return len(second) == 1 || blockedBehind(store, pid, 1)+blockedBehind(store, pid, 2) >= 2
	}, 5*time.Second, 10*time.Millisecond, "the second import neither finished nor waited")
	require.NoError(t, holder.Rollback(ctx))

	got := <-first
	require.NoError(t, got.err)
	assert.Equal(t, []ImportStatus{ImportNew, ImportNew, ImportNew}, storetest.Statuses(got.outcomes))
	for i, email := range []string{ana, gate, zed} {
		u, err := store.GetUserByEmail(ctx, email)
		require.NoError(t, err)
		assert.Equal(t, u.ID, got.outcomes[i].UserID, "each row gets its own account, whatever order they are created in")
		assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(got.outcomes[i].Password)), "and its own password")
		assert.Equal(t, email, u.Name)
		assert.Equal(t, []string{"imp-v1"}, storetest.AssignedVehicles(t, store, u.ID))
	}
	got = <-second
	require.NoError(t, got.err)
	assert.Equal(t, []ImportStatus{ImportNew, ImportNew, ImportError}, storetest.Statuses(got.outcomes))
	assert.Equal(t, "email already exists", got.outcomes[2].Reason)
}

// TestStore_ImportDrivers_PastTheListBound: a row listing a vehicle the account
// has had for longer than 1000 others, the bound of ListVehiclesByUser, changes
// nothing, as any vehicle it has does.
func TestStore_ImportDrivers_PastTheListBound(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	ana := storetest.AddImportUser(t, store, "Ana", "imp-ana@example.org", model.RoleDriver)
	storetest.AddImportVehicle(t, store, "imp-old", "Old", true)
	storetest.AddImportVehicle(t, store, "imp-new", "New", true)
	_, err := store.CreateAssignment(storetest.AsTestAdmin(), ana, "imp-old")
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, `UPDATE user_vehicles SET created_at = NOW() - interval '1 hour' WHERE user_id = $1`, ana)
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, `INSERT INTO vehicles (id, label, agency_tag) SELECT 'imp-many-' || i, '', '' FROM generate_series(1, 1000) i`)
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, `INSERT INTO user_vehicles (user_id, vehicle_id) SELECT $1, 'imp-many-' || i FROM generate_series(1, 1000) i`, ana)
	require.NoError(t, err)
	row := func(ids ...string) []DriverImportRow {
		return []DriverImportRow{{Line: 2, Email: "imp-ana@example.org", Name: "Ana", VehicleIDs: ids}}
	}

	plan, err := store.PlanDriverImport(ctx, row("imp-old"))
	require.NoError(t, err)
	assert.Equal(t, []ImportOutcome{{Status: ImportUnchanged}}, plan)
	got, err := store.ImportDrivers(storetest.AsTestAdmin(), storetest.NewTestPreview(t), row("imp-old"), storetest.NoPassword)
	require.NoError(t, err)
	assert.Equal(t, []ImportStatus{ImportUnchanged}, storetest.Statuses(got))

	// One it has not is still added.
	plan, err = store.PlanDriverImport(ctx, row("imp-old", "imp-new"))
	require.NoError(t, err)
	assert.Equal(t, []ImportOutcome{{Status: ImportUpdate, Changes: []string{"adds imp-new"}}}, plan)
	got, err = store.ImportDrivers(storetest.AsTestAdmin(), storetest.NewTestPreview(t), row("imp-old", "imp-new"), storetest.NoPassword)
	require.NoError(t, err)
	assert.Equal(t, []ImportStatus{ImportUpdate}, storetest.Statuses(got))
}

// queryCounter counts the queries a store runs, by their sqlc name.
type queryCounter struct {
	mu     sync.Mutex
	counts map[string]int
	// shared is the vehicles GetVehicleActiveForShare asked about, in order.
	shared []string
}

func (c *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	fields := strings.Fields(data.SQL)
	if len(fields) < 3 || fields[0] != "--" || fields[1] != "name:" {
		return ctx
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[fields[2]]++
	if fields[2] == "GetVehicleActiveForShare" {
		c.shared = append(c.shared, data.Args[0].(string))
	}
	return ctx
}

func (c *queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// reset forgets the queries counted so far.
func (c *queryCounter) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts, c.shared = make(map[string]int), nil
}

// newCountedStore is a store of its own on the test database, with its
// queries counted.
func newCountedStore(t *testing.T) (*Store, *queryCounter) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(storetest.TestDatabaseURL(t))
	require.NoError(t, err)
	counter := &queryCounter{counts: make(map[string]int)}
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return NewStoreOn(pool), counter
}

// TestStore_ImportDrivers_AsksAboutEachVehicleOnce: drivers who share a pool of
// vehicles list the same ones on every row, so a plan asks about a vehicle
// once, however many rows list it. Asked row by row, 200 drivers with 200
// vehicles are 40,000 queries, more than the preview has time for.
func TestStore_ImportDrivers_AsksAboutEachVehicleOnce(t *testing.T) {
	storetest.NewImportTestStore(t)
	store, counter := newCountedStore(t)
	ctx := context.Background()
	pool := []string{"imp-v3", "imp-v1", "imp-v2"}
	for _, id := range pool {
		storetest.AddImportVehicle(t, store, id, id, true)
	}
	bo := storetest.AddImportUser(t, store, "Bo", "imp-bo@example.org", model.RoleDriver)
	_, err := store.CreateAssignment(ctx, bo, "imp-v1")
	require.NoError(t, err)
	rows := []DriverImportRow{
		{Line: 2, Email: "imp-ana@example.org", Name: "Ana", VehicleIDs: pool},
		{Line: 3, Email: "imp-bo@example.org", Name: "Bo", VehicleIDs: pool},
		{Line: 4, Email: "imp-cy@example.org", Name: "Cy", VehicleIDs: pool},
	}
	once := []string{"imp-v1", "imp-v2", "imp-v3"}

	counter.reset()
	plan, err := store.PlanDriverImport(ctx, rows)
	require.NoError(t, err)
	require.Equal(t, []ImportStatus{ImportNew, ImportUpdate, ImportNew}, storetest.Statuses(plan))
	assert.Equal(t, once, counter.shared, "once each, in id order")

	counter.reset()
	got, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), rows, func() string { return "a-password" })
	require.NoError(t, err)
	require.Equal(t, []ImportStatus{ImportNew, ImportUpdate, ImportNew}, storetest.Statuses(got))
	assert.Equal(t, slices.Concat(once, once), counter.shared, "once for each of the import's two plans")
	assert.Equal(t, 8, counter.counts["AssignUserVehicle"])
	assert.Zero(t, counter.counts["GetUserByID"], "the import's own lock has each account's role already")
	for _, o := range got {
		assert.ElementsMatch(t, pool, storetest.AssignedVehicles(t, store, o.UserID))
	}
}

// TestStore_ImportDrivers_SharedVehicleProblems: a vehicle that can't be
// assigned fails every row that would assign it, and only those.
func TestStore_ImportDrivers_SharedVehicleProblems(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	ctx := context.Background()
	storetest.AddImportVehicle(t, store, "imp-on", "On", true)
	storetest.AddImportVehicle(t, store, "imp-off", "Off", true)
	bo := storetest.AddImportUser(t, store, "Bo", "imp-bo@example.org", model.RoleDriver)
	_, err := store.CreateAssignment(ctx, bo, "imp-off")
	require.NoError(t, err)
	require.NoError(t, store.SetVehicleActive(ctx, "imp-off", false))
	rows := []DriverImportRow{
		{Line: 2, Email: "imp-ana@example.org", Name: "Ana", VehicleIDs: []string{"imp-off", "imp-on", "imp-gone"}},
		{Line: 3, Email: "imp-bo@example.org", Name: "Bo", VehicleIDs: []string{"imp-off", "imp-on"}},
		{Line: 4, Email: "imp-cy@example.org", Name: "Cy", VehicleIDs: []string{"imp-gone"}},
	}

	plan, err := store.PlanDriverImport(ctx, rows)
	require.NoError(t, err)
	assert.Equal(t, []ImportOutcome{
		{Status: ImportError, Reason: "vehicle imp-off is inactive; vehicle imp-gone not found"},
		{Status: ImportUpdate, Changes: []string{"adds imp-on"}},
		{Status: ImportError, Reason: "vehicle imp-gone not found"},
	}, plan, "Bo has imp-off already, so his row has nothing to ask about it")
}

// TestStore_ImportDrivers_HoldsItsVehiclesActive: the import's plan is the one
// check of its vehicles, and holds them active until the import commits, so a
// deactivation waits rather than landing between the check and the assignment.
func TestStore_ImportDrivers_HoldsItsVehiclesActive(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	storetest.AddImportVehicle(t, store, "imp-v1", "V1", true)
	ana := storetest.AddImportUser(t, store, "Ana", "imp-ana@example.org", model.RoleDriver)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Ana's row held, so the import stops between its plan and its writes.
	holder, err := dedicatedConn(t).Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	_, err = holder.Exec(ctx, "SELECT id FROM users WHERE id = $1 FOR UPDATE", ana)
	require.NoError(t, err)
	var pid int
	require.NoError(t, holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))

	type result struct {
		outcomes []ImportOutcome
		err      error
	}
	imported := make(chan result, 1)
	go func() {
		rows := []DriverImportRow{{Line: 2, Email: "imp-ana@example.org", Name: "Ana", VehicleIDs: []string{"imp-v1"}}}
		got, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), rows, storetest.NoPassword)
		imported <- result{got, err}
	}()
	require.Eventually(t, func() bool { return len(imported) == 1 || blockedBehind(store, pid, 1) == 1 },
		5*time.Second, 10*time.Millisecond, "the import neither finished nor waited")
	deactivated := make(chan error, 1)
	go func() { deactivated <- store.SetVehicleActive(ctx, "imp-v1", false) }()
	require.Eventually(t, func() bool { return len(deactivated) == 1 || blockedBehind(store, pid, 2) == 1 },
		5*time.Second, 10*time.Millisecond, "the deactivation neither finished nor waited")
	assert.Empty(t, deactivated, "the deactivation went ahead while the import held the vehicle")
	require.NoError(t, holder.Commit(ctx))

	got := <-imported
	require.NoError(t, got.err)
	assert.Equal(t, []ImportStatus{ImportUpdate}, storetest.Statuses(got.outcomes))
	require.NoError(t, <-deactivated)
	assert.Equal(t, []string{"imp-v1"}, storetest.AssignedVehicles(t, store, ana))
}

// TestStore_ImportDrivers_VehicleCheckFails: a vehicle that could not be read
// fails the plan; it is not taken for one that can be assigned.
func TestStore_ImportDrivers_VehicleCheckFails(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	storetest.AddImportVehicle(t, store, "imp-v1", "V1", true)
	holder, err := dedicatedConn(t).Begin(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	_, err = holder.Exec(context.Background(), "SELECT id FROM vehicles WHERE id = 'imp-v1' FOR UPDATE")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	_, err = store.PlanDriverImport(ctx, []DriverImportRow{{Line: 2, Email: "imp-ana@example.org", Name: "Ana", VehicleIDs: []string{"imp-v1"}}})
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}
