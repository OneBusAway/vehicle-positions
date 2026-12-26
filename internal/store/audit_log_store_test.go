package store_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

// failAtCommit makes a transaction that does event to a row of table that
// matches when fail as it commits, once every statement in it, the audit
// row's included, has run.
func failAtCommit(t *testing.T, store *Store, table, event, when string) {
	t.Helper()
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, `CREATE OR REPLACE FUNCTION aud_test_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'test failure at commit'; END $$`)
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, fmt.Sprintf(`CREATE CONSTRAINT TRIGGER aud_test_fail AFTER %s ON %s DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (%s) EXECUTE FUNCTION aud_test_fail()`, event, table, when))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := store.Pool().Exec(context.Background(), `DROP TRIGGER IF EXISTS aud_test_fail ON `+table)
		require.NoError(t, err)
		_, err = store.Pool().Exec(context.Background(), `DROP FUNCTION IF EXISTS aud_test_fail()`)
		require.NoError(t, err)
	})
}

// wantAuditRow is the row a change should record; Before and After are JSON,
// "" for none.
type wantAuditRow struct {
	ObjectType, ObjectID, Action string
	Before, After                string
}

// auditedWrite is one store method an admin change, or a sign-in or sign-out,
// goes through.
type auditedWrite struct {
	name string
	// setup prepares what act needs beyond the fixture.
	setup func(t *testing.T, store *Store, fx *storetest.AuditFixture)
	act   func(ctx context.Context, store *Store, fx storetest.AuditFixture) error
	want  func(t *testing.T, store *Store, fx storetest.AuditFixture) wantAuditRow
	// commitFails names the row change failAtCommit fails the commit on:
	// table, event and condition.
	commitFails func(fx storetest.AuditFixture) (string, string, string)
}

func TestStore_ListAuditEntries_IncludesRepeatedLocalMidnight(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx := t.Context()
	_, err := store.Pool().Exec(ctx, `
		INSERT INTO audit_log (at, actor_email, actor_ip, object_type, object_id, action)
		VALUES ('2026-11-01T03:59:59Z', '', '', 'vehicle', 'aud-local-date', 'update'),
		       ('2026-11-01T04:15:00Z', '', '', 'vehicle', 'aud-local-date', 'update'),
		       ('2026-11-01T05:15:00Z', '', '', 'vehicle', 'aud-local-date', 'update'),
		       ('2026-11-02T05:00:00Z', '', '', 'vehicle', 'aud-local-date', 'update')
	`)
	require.NoError(t, err)

	day := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	f := audit.AuditFilter{
		ObjectType: audit.AuditVehicle, ObjectID: "aud-local-date",
		FromDate: &day, ThroughDate: &day, Timezone: "America/Havana", Limit: 10,
	}
	rows, err := store.ListAuditEntries(ctx, f)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, "2026-11-01T05:15:00Z", rows[0].At.UTC().Format(time.RFC3339))
	assert.Equal(t, "2026-11-01T04:15:00Z", rows[1].At.UTC().Format(time.RFC3339))

	f.FromDate = nil
	rows, err = store.ListAuditEntries(ctx, f)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	assert.Equal(t, "2026-11-01T03:59:59Z", rows[2].At.UTC().Format(time.RFC3339))
}

func userIDByEmail(t *testing.T, store *Store, email string) string {
	t.Helper()
	var id int64
	require.NoError(t, store.Pool().QueryRow(context.Background(), `SELECT id FROM users WHERE email = $1`, email).Scan(&id))
	return strconv.FormatInt(id, 10)
}

func apiKeyIDByName(t *testing.T, store *Store, name string) string {
	t.Helper()
	var id int64
	require.NoError(t, store.Pool().QueryRow(context.Background(), `SELECT id FROM api_keys WHERE name = $1`, name).Scan(&id))
	return strconv.FormatInt(id, 10)
}

// signingThrough is ctx's admin signing in or out through via rather than
// making a change.
func signingThrough(ctx context.Context, via string) context.Context {
	actor, _ := ctx.Value(audit.AuditActorKey).(audit.AuditActor)
	actor.Via = via
	return context.WithValue(ctx, audit.AuditActorKey, actor)
}

const anaBefore = `{"name":"Ana","email":"aud-ana@example.org","role":"driver","active":true}`

// auditedWrites is every store method an admin change, or a sign-in or
// sign-out, goes through, but the CSV imports, which
// TestStore_AuditLog_Imports covers.
var auditedWrites = []auditedWrite{
	{
		name: "add a vehicle",
		act: func(ctx context.Context, s *Store, _ storetest.AuditFixture) error {
			created, err := s.CreateVehicle(ctx, "aud-new", "New", "south")
			if err == nil && !created {
				return fmt.Errorf("aud-new was not created")
			}
			return err
		},
		want: func(*testing.T, *Store, storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditVehicle, "aud-new", audit.AuditCreate, "", `{"label":"New","agency_tag":"south","active":true}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) {
			return "vehicles", "INSERT", "NEW.id = 'aud-new'"
		},
	},
	{
		name: "add a vehicle through the API",
		act: func(ctx context.Context, s *Store, _ storetest.AuditFixture) error {
			_, err := s.UpsertVehicle(ctx, "aud-new", "New", "south")
			return err
		},
		want: func(*testing.T, *Store, storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditVehicle, "aud-new", audit.AuditCreate, "", `{"label":"New","agency_tag":"south","active":true}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) {
			return "vehicles", "INSERT", "NEW.id = 'aud-new'"
		},
	},
	{
		name: "edit and reactivate a vehicle through the API",
		setup: func(t *testing.T, s *Store, _ *storetest.AuditFixture) {
			_, err := s.Pool().Exec(context.Background(), `UPDATE vehicles SET active = false WHERE id = 'aud-v'`)
			require.NoError(t, err)
		},
		act: func(ctx context.Context, s *Store, _ storetest.AuditFixture) error {
			_, err := s.UpsertVehicle(ctx, "aud-v", "Renamed", "north")
			return err
		},
		want: func(*testing.T, *Store, storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditVehicle, "aud-v", audit.AuditUpdate,
				`{"label":"Old","agency_tag":"north","active":false}`, `{"label":"Renamed","agency_tag":"north","active":true}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) { return "vehicles", "UPDATE", "NEW.id = 'aud-v'" },
	},
	{
		name: "edit a vehicle",
		act: func(ctx context.Context, s *Store, _ storetest.AuditFixture) error {
			return s.UpdateVehicleInfo(ctx, "aud-v", "Renamed", "south")
		},
		want: func(*testing.T, *Store, storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditVehicle, "aud-v", audit.AuditUpdate,
				`{"label":"Old","agency_tag":"north","active":true}`, `{"label":"Renamed","agency_tag":"south","active":true}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) { return "vehicles", "UPDATE", "NEW.id = 'aud-v'" },
	},
	{
		name: "deactivate a vehicle",
		act: func(ctx context.Context, s *Store, _ storetest.AuditFixture) error {
			return s.SetVehicleActive(ctx, "aud-v", false)
		},
		want: func(*testing.T, *Store, storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditVehicle, "aud-v", audit.AuditDeactivate,
				`{"label":"Old","agency_tag":"north","active":true}`, `{"label":"Old","agency_tag":"north","active":false}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) { return "vehicles", "UPDATE", "NEW.id = 'aud-v'" },
	},
	{
		name: "activate a vehicle",
		setup: func(t *testing.T, s *Store, _ *storetest.AuditFixture) {
			_, err := s.Pool().Exec(context.Background(), `UPDATE vehicles SET active = false WHERE id = 'aud-v'`)
			require.NoError(t, err)
		},
		act: func(ctx context.Context, s *Store, _ storetest.AuditFixture) error {
			return s.SetVehicleActive(ctx, "aud-v", true)
		},
		want: func(*testing.T, *Store, storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditVehicle, "aud-v", audit.AuditActivate,
				`{"label":"Old","agency_tag":"north","active":false}`, `{"label":"Old","agency_tag":"north","active":true}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) { return "vehicles", "UPDATE", "NEW.id = 'aud-v'" },
	},
	{
		name: "deactivate a vehicle through the API",
		act: func(ctx context.Context, s *Store, _ storetest.AuditFixture) error {
			return s.DeactivateVehicle(ctx, "aud-v")
		},
		want: func(*testing.T, *Store, storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditVehicle, "aud-v", audit.AuditDeactivate,
				`{"label":"Old","agency_tag":"north","active":true}`, `{"label":"Old","agency_tag":"north","active":false}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) { return "vehicles", "UPDATE", "NEW.id = 'aud-v'" },
	},
	{
		name: "create an account",
		act: func(ctx context.Context, s *Store, _ storetest.AuditFixture) error {
			_, err := s.CreateUser(ctx, "Bo", "AUD-Bo@example.org", "a-password", model.RoleAdmin)
			return err
		},
		want: func(t *testing.T, s *Store, _ storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditUser, userIDByEmail(t, s, "aud-bo@example.org"), audit.AuditCreate, "",
				`{"name":"Bo","email":"aud-bo@example.org","role":"admin","active":true}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) {
			return "users", "INSERT", "NEW.email = 'aud-bo@example.org'"
		},
	},
	{
		name: "edit an account",
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			_, err := s.UpdateUser(ctx, fx.UserID, "Ana Maria", "aud-ana@example.org", model.RoleAdmin)
			return err
		},
		want: func(_ *testing.T, _ *Store, fx storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditUser, storetest.IDText(fx.UserID), audit.AuditUpdate, anaBefore,
				`{"name":"Ana Maria","email":"aud-ana@example.org","role":"admin","active":true}`}
		},
		commitFails: func(fx storetest.AuditFixture) (string, string, string) {
			return "users", "UPDATE", "NEW.id = " + storetest.IDText(fx.UserID)
		},
	},
	{
		name: "set a password",
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			return s.SetUserPasswordAndRevokeSessions(ctx, fx.UserID, "a-new-password")
		},
		want: func(_ *testing.T, _ *Store, fx storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditUser, storetest.IDText(fx.UserID), audit.AuditPassword, "", ""}
		},
		commitFails: func(fx storetest.AuditFixture) (string, string, string) {
			return "users", "UPDATE", "NEW.id = " + storetest.IDText(fx.UserID)
		},
	},
	{
		name: "deactivate an account",
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			return s.SetUserActiveAndRevokeSessions(ctx, fx.UserID, false)
		},
		want: func(_ *testing.T, _ *Store, fx storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditUser, storetest.IDText(fx.UserID), audit.AuditDeactivate, anaBefore,
				`{"name":"Ana","email":"aud-ana@example.org","role":"driver","active":false}`}
		},
		commitFails: func(fx storetest.AuditFixture) (string, string, string) {
			return "users", "UPDATE", "NEW.id = " + storetest.IDText(fx.UserID)
		},
	},
	{
		name: "delete an account",
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			return s.DeleteUser(ctx, fx.UserID)
		},
		want: func(_ *testing.T, _ *Store, fx storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditUser, storetest.IDText(fx.UserID), audit.AuditDelete, anaBefore, ""}
		},
		commitFails: func(fx storetest.AuditFixture) (string, string, string) {
			return "users", "DELETE", "OLD.id = " + storetest.IDText(fx.UserID)
		},
	},
	{
		name: "assign a vehicle",
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			_, err := s.CreateAssignment(ctx, fx.UserID, "aud-v2")
			return err
		},
		want: func(_ *testing.T, _ *Store, fx storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditUser, storetest.IDText(fx.UserID), audit.AuditAssign, "", `{"vehicle_id":"aud-v2"}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) {
			return "user_vehicles", "INSERT", "NEW.vehicle_id = 'aud-v2'"
		},
	},
	{
		name: "remove a vehicle",
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			return s.DeleteAssignment(ctx, fx.UserID, "aud-v")
		},
		want: func(_ *testing.T, _ *Store, fx storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditUser, storetest.IDText(fx.UserID), audit.AuditUnassign, `{"vehicle_id":"aud-v"}`, ""}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) {
			return "user_vehicles", "DELETE", "OLD.vehicle_id = 'aud-v'"
		},
	},
	{
		name: "end a trip",
		setup: func(t *testing.T, s *Store, fx *storetest.AuditFixture) {
			trip, err := s.StartTrip(context.Background(), fx.UserID, "aud-v", "route-1", "")
			require.NoError(t, err)
			fx.TripID = trip.ID
		},
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			_, err := s.EndTripByID(ctx, fx.TripID)
			return err
		},
		want: func(_ *testing.T, _ *Store, fx storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditTrip, storetest.IDText(fx.TripID), audit.AuditEnd, `{"status":"active"}`, `{"status":"completed"}`}
		},
		commitFails: func(fx storetest.AuditFixture) (string, string, string) {
			return "trips", "UPDATE", "NEW.id = " + storetest.IDText(fx.TripID)
		},
	},
	{
		name: "create an API key",
		act: func(ctx context.Context, s *Store, _ storetest.AuditFixture) error {
			_, err := s.CreateAPIKey(ctx, "aud-new-key", HashOpaqueToken("aud-new-key-raw"))
			return err
		},
		want: func(t *testing.T, s *Store, _ storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditAPIKey, apiKeyIDByName(t, s, "aud-new-key"), audit.AuditCreate, "", `{"name":"aud-new-key","active":true}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) {
			return "api_keys", "INSERT", "NEW.name = 'aud-new-key'"
		},
	},
	{
		name: "deactivate an API key",
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			return s.DeactivateAPIKey(ctx, fx.KeyID)
		},
		want: func(_ *testing.T, _ *Store, fx storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditAPIKey, storetest.IDText(fx.KeyID), audit.AuditDeactivate, `{"name":"aud-key","active":true}`, `{"name":"aud-key","active":false}`}
		},
		commitFails: func(fx storetest.AuditFixture) (string, string, string) {
			return "api_keys", "UPDATE", "NEW.id = " + storetest.IDText(fx.KeyID)
		},
	},
	{
		name: "sign in to the admin UI",
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			_, err := s.RecordSignIn(signingThrough(ctx, audit.AuditViaAdmin), fx.User())
			return err
		},
		want: func(*testing.T, *Store, storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditSession, storetest.IDText(storetest.TestAuditActor.UserID), audit.AuditSignIn, "", `{"via":"admin"}`}
		},
		// The row is the only write.
		commitFails: func(storetest.AuditFixture) (string, string, string) {
			return "audit_log", "INSERT", "NEW.action = '" + audit.AuditSignIn + "'"
		},
	},
	{
		name: "sign in through the API",
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			_, err := s.CreateRefreshToken(signingThrough(ctx, audit.AuditViaAPI), "aud-hash", fx.User(), time.Now().Add(time.Hour))
			return err
		},
		want: func(*testing.T, *Store, storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditSession, storetest.IDText(storetest.TestAuditActor.UserID), audit.AuditSignIn, "", `{"via":"api"}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) {
			return "refresh_tokens", "INSERT", "NEW.token_hash = 'aud-hash'"
		},
	},
	{
		name: "sign out",
		act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
			return s.RevokeToken(signingThrough(ctx, audit.AuditViaAdmin), "aud-jti", fx.UserID, time.Now().Add(time.Hour))
		},
		want: func(*testing.T, *Store, storetest.AuditFixture) wantAuditRow {
			return wantAuditRow{audit.AuditSession, storetest.IDText(storetest.TestAuditActor.UserID), audit.AuditSignOut, "", `{"via":"admin"}`}
		},
		commitFails: func(storetest.AuditFixture) (string, string, string) {
			return "revoked_tokens", "INSERT", "NEW.jti = 'aud-jti'"
		},
	},
}

// TestStore_AuditLog_RecordsEveryAdminChange checks each change an admin can
// make, and each sign-in and sign-out, records one row, against the admin on
// the context, and that the row and the change are one: a change whose row
// cannot be written does not happen, and a row is not left behind by a change
// that fails as it commits.
func TestStore_AuditLog_RecordsEveryAdminChange(t *testing.T) {
	store := storetest.NewAuditTestStore(t)

	for _, w := range auditedWrites {
		setup := func(t *testing.T) storetest.AuditFixture {
			t.Helper()
			fx := storetest.NewAuditFixture(t, store)
			if w.setup != nil {
				w.setup(t, store, &fx)
			}
			return fx
		}

		t.Run(w.name+": records the change", func(t *testing.T) {
			fx := setup(t)
			mark := storetest.LastAuditID(t, store)

			require.NoError(t, w.act(storetest.AsTestAdmin(), store, fx))

			rows := storetest.AuditRowsAfter(t, store, mark)
			require.Len(t, rows, 1)
			got, want := rows[0], w.want(t, store, fx)
			require.NotNil(t, got.ActorID)
			assert.Equal(t, storetest.TestAuditActor.UserID, *got.ActorID)
			assert.Equal(t, storetest.TestAuditActor.Email, got.ActorEmail)
			assert.Equal(t, storetest.TestAuditActor.IP, got.ActorIP)
			assert.Equal(t, want.ObjectType, got.ObjectType)
			assert.Equal(t, want.ObjectID, got.ObjectID)
			assert.Equal(t, want.Action, got.Action)
			assertAuditJSON(t, want.Before, got.Before, "before")
			assertAuditJSON(t, want.After, got.After, "after")
		})

		t.Run(w.name+": no change without its row", func(t *testing.T) {
			fx := setup(t)
			// Every audit row is refused: the fixture is made by now, so the
			// only one left to write is the change's.
			storetest.FailWrites(t, store, "BEFORE INSERT", "audit_log", "true", `RAISE EXCEPTION 'test failure';`)
			before := storetest.AuditFixtureState(t, store)

			require.Error(t, w.act(storetest.AsTestAdmin(), store, fx))

			assert.Equal(t, before, storetest.AuditFixtureState(t, store), "the change was rolled back with its row")
		})

		t.Run(w.name+": no row without its change", func(t *testing.T) {
			fx := setup(t)
			table, event, when := w.commitFails(fx)
			failAtCommit(t, store, table, event, when)
			before := storetest.AuditFixtureState(t, store)

			err := w.act(storetest.AsTestAdmin(), store, fx)
			require.ErrorContains(t, err, "test failure at commit")

			assert.Equal(t, before, storetest.AuditFixtureState(t, store), "the row was rolled back with the change")
		})
	}
}

func assertAuditJSON(t *testing.T, want, got, field string) {
	t.Helper()
	if want == "" {
		assert.Empty(t, got, "%s should be NULL", field)
		return
	}
	assert.JSONEq(t, want, got, field)
}

// TestStore_AuditLog_Imports checks a CSV import records a row for each
// vehicle and account it writes, and each vehicle it assigns, and that a file
// that fails part way leaves no row for the rows before the failure.
func TestStore_AuditLog_Imports(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx := storetest.AsTestAdmin()

	t.Run("vehicles", func(t *testing.T) {
		storetest.NewAuditFixture(t, store)
		mark := storetest.LastAuditID(t, store)

		_, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), []VehicleImportRow{
			{Line: 2, ID: "aud-new", Label: "New", AgencyTag: "south"},
			{Line: 3, ID: "aud-v", Label: "Renamed", AgencyTag: "north"},
			{Line: 4, ID: "aud-v2", Label: "Spare", AgencyTag: ""},
		})
		require.NoError(t, err)

		rows := storetest.AuditRowsAfter(t, store, mark)
		require.Len(t, rows, 2, "the unchanged vehicle has no row")
		assert.Equal(t, []string{"aud-new " + audit.AuditCreate, "aud-v " + audit.AuditUpdate},
			[]string{rows[0].ObjectID + " " + rows[0].Action, rows[1].ObjectID + " " + rows[1].Action})
		assert.JSONEq(t, `{"label":"Old","agency_tag":"north","active":true}`, rows[1].Before)
		assert.JSONEq(t, `{"label":"Renamed","agency_tag":"north","active":true}`, rows[1].After)
		for _, r := range rows {
			require.NotNil(t, r.ActorID)
			assert.Equal(t, storetest.TestAuditActor.UserID, *r.ActorID)
		}
	})

	t.Run("drivers", func(t *testing.T) {
		fx := storetest.NewAuditFixture(t, store)
		mark := storetest.LastAuditID(t, store)

		outcomes, err := store.ImportDrivers(ctx, storetest.NewTestPreview(t), []DriverImportRow{
			{Line: 2, Email: "aud-cy@example.org", Name: "Cy", VehicleIDs: []string{"aud-v2"}},
			{Line: 3, Email: "aud-ana@example.org", Name: "Ana Maria", VehicleIDs: []string{"aud-v2"}},
		}, func() string { return "abcd-efgh-jkmn" })
		require.NoError(t, err)
		require.Equal(t, []ImportStatus{ImportNew, ImportUpdate}, storetest.Statuses(outcomes))
		cy := storetest.IDText(outcomes[0].UserID)

		want := []wantAuditRow{
			{audit.AuditUser, cy, audit.AuditCreate, "", `{"name":"Cy","email":"aud-cy@example.org","role":"driver","active":true}`},
			{audit.AuditUser, cy, audit.AuditAssign, "", `{"vehicle_id":"aud-v2"}`},
			{audit.AuditUser, storetest.IDText(fx.UserID), audit.AuditUpdate, anaBefore, `{"name":"Ana Maria","email":"aud-ana@example.org","role":"driver","active":true}`},
			{audit.AuditUser, storetest.IDText(fx.UserID), audit.AuditAssign, "", `{"vehicle_id":"aud-v2"}`},
		}
		rows := storetest.AuditRowsAfter(t, store, mark)
		require.Len(t, rows, len(want))
		for i, w := range want {
			got := rows[i]
			assert.Equal(t, []string{w.ObjectType, w.ObjectID, w.Action}, []string{got.ObjectType, got.ObjectID, got.Action}, "row %d", i)
			assertAuditJSON(t, w.Before, got.Before, "before")
			assertAuditJSON(t, w.After, got.After, "after")
		}
	})

	t.Run("a file that fails part way leaves no row", func(t *testing.T) {
		storetest.NewAuditFixture(t, store)
		storetest.FailWrites(t, store, "BEFORE INSERT", "vehicles", "NEW.id = 'aud-z-last'", `RAISE EXCEPTION 'test failure';`)
		before := storetest.AuditFixtureState(t, store)

		_, err := store.ImportVehicles(ctx, storetest.NewTestPreview(t), []VehicleImportRow{
			{Line: 2, ID: "aud-new", Label: "New"},
			{Line: 3, ID: "aud-v", Label: "Renamed", AgencyTag: "north"},
			{Line: 4, ID: "aud-z-last", Label: "Last"},
		})
		require.Error(t, err)

		assert.Equal(t, before, storetest.AuditFixtureState(t, store), "the rows for the vehicles before the failure were rolled back")
	})
}

// TestStore_AuditLog_UnchangedSaveRecordsNothing checks a save that leaves
// every field as it was is not recorded: the log is of changes.
func TestStore_AuditLog_UnchangedSaveRecordsNothing(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	fx := storetest.NewAuditFixture(t, store)
	ctx := storetest.AsTestAdmin()
	mark := storetest.LastAuditID(t, store)

	require.NoError(t, store.UpdateVehicleInfo(ctx, "aud-v", "Old", "north"))
	require.NoError(t, store.SetVehicleActive(ctx, "aud-v", true))
	_, err := store.UpsertVehicle(ctx, "aud-v", "Old", "north")
	require.NoError(t, err)
	_, err = store.UpdateUser(ctx, fx.UserID, "Ana", "aud-ana@example.org", model.RoleDriver)
	require.NoError(t, err)
	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, fx.UserID, true))

	assert.Empty(t, storetest.AuditRowsAfter(t, store, mark))
}

// TestStore_AuditLog_ActorEmailAsItIsNow checks a row names the admin by
// their account's email when the change is made, not the one their session
// signed in with, which an email change since leaves behind. The session's
// stands in once the account is gone.
func TestStore_AuditLog_ActorEmailAsItIsNow(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	storetest.NewAuditFixture(t, store)
	ctx := context.Background()
	var adminID int64
	require.NoError(t, store.Pool().QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash, role) VALUES ('Boss', 'aud-boss@example.org', 'not-a-real-hash', 'admin') RETURNING id`,
	).Scan(&adminID))
	// Signed in before the account's email was changed to aud-boss@example.org.
	session := context.WithValue(ctx, audit.AuditActorKey, audit.AuditActor{UserID: adminID, Email: "aud-boss-old@example.org", IP: "192.0.2.20"})
	mark := storetest.LastAuditID(t, store)

	require.NoError(t, store.UpdateVehicleInfo(session, "aud-v", "One", "north"))
	_, err := store.Pool().Exec(ctx, `DELETE FROM users WHERE id = $1`, adminID)
	require.NoError(t, err)
	require.NoError(t, store.UpdateVehicleInfo(session, "aud-v", "Two", "north"))

	rows := storetest.AuditRowsAfter(t, store, mark)
	require.Len(t, rows, 2)
	for _, r := range rows {
		require.NotNil(t, r.ActorID)
		assert.Equal(t, adminID, *r.ActorID)
	}
	assert.Equal(t, "aud-boss@example.org", rows[0].ActorEmail)
	assert.Equal(t, "aud-boss-old@example.org", rows[1].ActorEmail, "with the account gone, the session's email names it")
}

// TestStore_AuditLog_RefusedChangeRecordsNothing checks a change the store
// refuses leaves no row.
func TestStore_AuditLog_RefusedChangeRecordsNothing(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx := storetest.AsTestAdmin()

	tests := []struct {
		name  string
		setup func(t *testing.T, fx *storetest.AuditFixture)
		act   func(fx storetest.AuditFixture) error
		want  error
	}{
		{
			name: "an email another account has",
			setup: func(t *testing.T, _ *storetest.AuditFixture) {
				_, err := store.Pool().Exec(context.Background(), `INSERT INTO users (name, email, password_hash) VALUES ('Bo', 'aud-bo@example.org', 'x')`)
				require.NoError(t, err)
			},
			act: func(fx storetest.AuditFixture) error {
				_, err := store.UpdateUser(ctx, fx.UserID, "Ana", "aud-bo@example.org", model.RoleDriver)
				return err
			},
			want: ErrDuplicateEmail,
		},
		{
			name: "deleting an account with trips",
			setup: func(t *testing.T, fx *storetest.AuditFixture) {
				_, err := store.StartTrip(context.Background(), fx.UserID, "aud-v", "route-1", "")
				require.NoError(t, err)
			},
			act:  func(fx storetest.AuditFixture) error { return store.DeleteUser(ctx, fx.UserID) },
			want: ErrUserHasTrips,
		},
		{
			name: "removing the vehicle of a running trip",
			setup: func(t *testing.T, fx *storetest.AuditFixture) {
				_, err := store.StartTrip(context.Background(), fx.UserID, "aud-v", "route-1", "")
				require.NoError(t, err)
			},
			act:  func(fx storetest.AuditFixture) error { return store.DeleteAssignment(ctx, fx.UserID, "aud-v") },
			want: ErrAssignmentInUse,
		},
		{
			name: "ending a trip already ended",
			setup: func(t *testing.T, fx *storetest.AuditFixture) {
				trip, err := store.StartTrip(context.Background(), fx.UserID, "aud-v", "route-1", "")
				require.NoError(t, err)
				_, err = store.EndTripByID(context.Background(), trip.ID)
				require.NoError(t, err)
				fx.TripID = trip.ID
			},
			act: func(fx storetest.AuditFixture) error {
				_, err := store.EndTripByID(ctx, fx.TripID)
				return err
			},
			want: ErrTripNotActive,
		},
		{
			name: "an unknown API key",
			act:  func(fx storetest.AuditFixture) error { return store.DeactivateAPIKey(ctx, fx.KeyID+1_000_000) },
			want: ErrAPIKeyNotFound,
		},
		{
			name: "an unknown account",
			act:  func(fx storetest.AuditFixture) error { return store.DeleteUser(ctx, fx.UserID+1_000_000) },
			want: ErrUserNotFound,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := storetest.NewAuditFixture(t, store)
			if tc.setup != nil {
				tc.setup(t, &fx)
			}
			before := storetest.AuditFixtureState(t, store)

			require.ErrorIs(t, tc.act(fx), tc.want)

			assert.Equal(t, before, storetest.AuditFixtureState(t, store))
		})
	}
}

// TestStore_AuditLog_RowsCannotBeChanged checks the table refuses an UPDATE:
// a row records what happened, and nothing rewrites it.
func TestStore_AuditLog_RowsCannotBeChanged(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	storetest.NewAuditFixture(t, store)
	_, err := store.CreateVehicle(storetest.AsTestAdmin(), "aud-new", "New", "")
	require.NoError(t, err)
	last := storetest.LastAuditID(t, store)

	_, err = store.Pool().Exec(context.Background(), `UPDATE audit_log SET actor_email = 'someone-else@example.org' WHERE id = $1`, last)
	require.ErrorContains(t, err, "audit_log rows cannot be changed")

	rows := storetest.AuditRowsAfter(t, store, last-1)
	require.Len(t, rows, 1)
	assert.Equal(t, storetest.TestAuditActor.Email, rows[0].ActorEmail)
}

// finishesWhileHeld runs act while another transaction holds what lock
// takes, as an admin change holds its audit read until it commits, and
// reports whether act finished before that transaction ended. act's error is
// checked once the hold is let go.
func finishesWhileHeld(t *testing.T, store *Store, lock func(context.Context, *db.Queries) error, act func(context.Context) error) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(storetest.AsTestAdmin(), 30*time.Second)
	defer cancel()

	holder, err := dedicatedConn(t).Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	require.NoError(t, lock(ctx, db.New(holder)))
	var pid int
	require.NoError(t, holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))

	done := make(chan error, 1)
	go func() { done <- act(ctx) }()
	require.Eventually(t, func() bool { return len(done) == 1 || blockedBehind(store, pid, 1) == 1 },
		5*time.Second, 10*time.Millisecond, "neither finished nor waited for the held row")
	finished := len(done) == 1

	require.NoError(t, holder.Rollback(ctx))
	require.NoError(t, <-done)
	return finished
}

// The audit log's reads of the old fields, each as an admin change takes it.
func lockVehicleForAudit(ctx context.Context, q *db.Queries, _ storetest.AuditFixture) error {
	_, err := q.GetVehicleForUpdate(ctx, "aud-v")
	return err
}

func lockUserForAudit(ctx context.Context, q *db.Queries, fx storetest.AuditFixture) error {
	_, err := q.GetUserForUpdate(ctx, fx.UserID)
	return err
}

func lockAPIKeyForAudit(ctx context.Context, q *db.Queries, fx storetest.AuditFixture) error {
	_, err := q.GetAPIKeyForUpdate(ctx, fx.KeyID)
	return err
}

// writeWhileAuditHeld is a write made while an admin change holds its audit
// read of an object.
type writeWhileAuditHeld struct {
	name string
	lock func(ctx context.Context, q *db.Queries, fx storetest.AuditFixture) error
	act  func(ctx context.Context, store *Store, fx storetest.AuditFixture) error
}

// finishes runs w on a new fixture and reports whether it finished while the
// audit read was still held.
func (w writeWhileAuditHeld) finishes(t *testing.T, store *Store) bool {
	t.Helper()
	fx := storetest.NewAuditFixture(t, store)
	return finishesWhileHeld(t, store,
		func(ctx context.Context, q *db.Queries) error { return w.lock(ctx, q, fx) },
		func(ctx context.Context) error { return w.act(ctx, store, fx) })
}

// TestStore_AuditLog_ReadLetsReferencesThrough inserts a row that points at a
// vehicle or an account while an admin change holds its audit read of it. The
// insert's foreign key takes KEY SHARE on that row, which FOR UPDATE made
// wait for the admin's commit and FOR NO KEY UPDATE does not.
func TestStore_AuditLog_ReadLetsReferencesThrough(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	for _, w := range []writeWhileAuditHeld{
		{
			name: "an offline upload from the vehicle",
			lock: lockVehicleForAudit,
			act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
				_, err := s.SaveLocationHistory(ctx, fx.UserID, "aud-v", []*model.LocationReport{{
					VehicleID: "aud-v", Latitude: 47.6, Longitude: -122.3, Timestamp: time.Now().Unix(), DriverID: storetest.IDText(fx.UserID),
				}})
				return err
			},
		},
		{
			name: "a trip start by the driver",
			lock: lockUserForAudit,
			act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
				_, err := s.StartTrip(ctx, fx.UserID, "aud-v", "route-1", "")
				return err
			},
		},
		{
			name: "an assignment for the driver",
			lock: lockUserForAudit,
			act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
				_, err := s.CreateAssignment(ctx, fx.UserID, "aud-v2")
				return err
			},
		},
	} {
		t.Run(w.name, func(t *testing.T) {
			assert.True(t, w.finishes(t, store), "waited for the admin's change to commit")
		})
	}
}

// TestStore_AuditLog_ReadHoldsOffASecondChange makes an admin change to an
// object while another holds its audit read of it. The second must wait, so
// the before it records is what the first left.
func TestStore_AuditLog_ReadHoldsOffASecondChange(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	for _, w := range []writeWhileAuditHeld{
		{
			name: "a vehicle",
			lock: lockVehicleForAudit,
			act: func(ctx context.Context, s *Store, _ storetest.AuditFixture) error {
				return s.UpdateVehicleInfo(ctx, "aud-v", "New", "north")
			},
		},
		{
			name: "an account",
			lock: lockUserForAudit,
			act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
				_, err := s.UpdateUser(ctx, fx.UserID, "Ana B", "aud-ana@example.org", model.RoleDriver)
				return err
			},
		},
		{
			name: "an API key",
			lock: lockAPIKeyForAudit,
			act: func(ctx context.Context, s *Store, fx storetest.AuditFixture) error {
				return s.DeactivateAPIKey(ctx, fx.KeyID)
			},
		},
	} {
		t.Run(w.name, func(t *testing.T) {
			assert.False(t, w.finishes(t, store), "changed the row while another change held it")
		})
	}
}
