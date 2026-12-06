package admin

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func TestStore_ImportDrivers_AllOrNothing(t *testing.T) {
	st := storetest.NewImportTestStore(t)
	ctx := context.Background()
	storetest.AddImportVehicle(t, st, "imp-v1", "V1", true)
	storetest.AddImportVehicle(t, st, "imp-v2", "V2", true)
	storetest.AddImportVehicle(t, st, "imp-off", "Off", false)
	bo := storetest.AddImportUser(t, st, "Bo", "imp-bo@example.org", model.RoleDriver)
	before := storetest.ReadImportedUser(t, st, bo)
	rows := func(last store.DriverImportRow) []store.DriverImportRow {
		return []store.DriverImportRow{
			{Line: 2, Email: "imp-ana@example.org", Name: "Ana", VehicleIDs: []string{"imp-v1"}},
			{Line: 3, Email: "imp-bo@example.org", Name: "Bo Bell", VehicleIDs: []string{"imp-v1"}},
			last,
		}
	}
	nothingWritten := func(t *testing.T) {
		t.Helper()
		_, users, assignments := storetest.CountImportRows(t, st)
		assert.Equal(t, 1, users, "no account created")
		assert.Equal(t, 0, assignments, "no vehicle assigned")
		assert.Equal(t, before, storetest.ReadImportedUser(t, st, bo), "no account changed")
	}

	t.Run("a bad last row", func(t *testing.T) {
		got, err := st.ImportDrivers(ctx, storetest.NewTestPreview(t), rows(store.DriverImportRow{Line: 4, Email: "imp-cy@example.org", Name: "Cy", VehicleIDs: []string{"imp-off"}}), storetest.NoPassword)
		require.NoError(t, err)
		assert.Equal(t, []store.ImportStatus{store.ImportNew, store.ImportUpdate, store.ImportError}, storetest.Statuses(got))
		nothingWritten(t)
	})

	t.Run("the last write fails", func(t *testing.T) {
		storetest.FailWrites(t, st, "BEFORE INSERT", "user_vehicles", "NEW.vehicle_id = 'imp-v2'", `RAISE EXCEPTION 'test failure';`)
		_, err := st.ImportDrivers(ctx, storetest.NewTestPreview(t), rows(store.DriverImportRow{Line: 4, Email: "imp-cy@example.org", Name: "Cy", VehicleIDs: []string{"imp-v2"}}), generateDriverPassword)
		require.Error(t, err)
		nothingWritten(t)
	})

	t.Run("the last email was taken meanwhile", func(t *testing.T) {
		storetest.FailWrites(t, st, "BEFORE INSERT", "users", "NEW.email = 'imp-cy@example.org'",
			`RAISE unique_violation USING CONSTRAINT = 'users_email_lower_key';`)
		got, err := st.ImportDrivers(ctx, storetest.NewTestPreview(t), rows(store.DriverImportRow{Line: 4, Email: "imp-cy@example.org", Name: "Cy"}), generateDriverPassword)
		require.NoError(t, err)
		assert.Equal(t, store.ImportOutcome{Status: store.ImportError, Reason: "email already exists"}, got[2])
		nothingWritten(t)
	})

	t.Run("the last vehicle was assigned meanwhile", func(t *testing.T) {
		storetest.FailWrites(t, st, "BEFORE INSERT", "user_vehicles", "NEW.vehicle_id = 'imp-v2'",
			`RAISE unique_violation USING CONSTRAINT = 'user_vehicles_pkey';`)
		got, err := st.ImportDrivers(ctx, storetest.NewTestPreview(t), rows(store.DriverImportRow{Line: 4, Email: "imp-cy@example.org", Name: "Cy", VehicleIDs: []string{"imp-v2"}}), generateDriverPassword)
		require.NoError(t, err)
		assert.Equal(t, store.ImportOutcome{Status: store.ImportError, Reason: "vehicle imp-v2 was assigned meanwhile; preview the file again"}, got[2])
		nothingWritten(t)
	})

	t.Run("an account was removed between the two plans", func(t *testing.T) {
		gone := storetest.AddImportUser(t, st, "Gone", "imp-gone@example.org", model.RoleDriver)
		got, err := st.ImportDrivers(ctx, storetest.NewTestPreview(t), rows(store.DriverImportRow{Line: 4, Email: "imp-gone@example.org", Name: "Gone"}), func() string {
			_, err := st.Pool().Exec(ctx, `DELETE FROM users WHERE id = $1`, gone)
			require.NoError(t, err)
			return "abcd-efgh-jkmn"
		})
		require.NoError(t, err)
		assert.Equal(t, store.ImportOutcome{Status: store.ImportError, Reason: "an account with this email was removed meanwhile; preview the file again"}, got[2])
		nothingWritten(t)
	})

	// Last, since it leaves Bo an admin.
	t.Run("an account became an admin between the two plans", func(t *testing.T) {
		got, err := st.ImportDrivers(ctx, storetest.NewTestPreview(t), rows(store.DriverImportRow{Line: 4, Email: "imp-cy@example.org", Name: "Cy"}), func() string {
			_, err := st.Pool().Exec(ctx, `UPDATE users SET role = 'admin' WHERE id = $1`, bo)
			require.NoError(t, err)
			return "abcd-efgh-jkmn"
		})
		require.NoError(t, err)
		assert.Equal(t, store.ImportOutcome{Status: store.ImportError, Reason: "this email belongs to an admin account"}, got[1])
		_, users, assignments := storetest.CountImportRows(t, st)
		assert.Equal(t, 1, users, "no account created")
		assert.Equal(t, 0, assignments, "no vehicle assigned")
		assert.Equal(t, "Bo", storetest.ReadImportedUser(t, st, bo).Name)
	})
}

// The whole path through the admin pages against the database: vehicles,
// then drivers assigned to them, each previewed and confirmed, and the new
// driver can sign in with the password the result page shows.
func TestAdminImport_DatabaseRoundTrip(t *testing.T) {
	store := storetest.NewImportTestStore(t)
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	limiter := auth.NewLoginRateLimiter()
	t.Cleanup(limiter.Stop)
	// The test session's admin isn't in the database, which the session check
	// would refuse; everything else is the real store.
	ui, err := NewAdminUI(sessionlessStore{databaseStore{store}, authtest.NewFakeRevocations()}, tracker, alerting.NewAlertWatcher(store, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), authtest.TestSecret, limiter, AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute})
	require.NoError(t, err)

	preview := uploadImport(t, ui, "vehicles", vehiclesHeader+"imp-101,Bus 101,north\nimp-102,Bus 102,north\n")
	require.Equal(t, http.StatusOK, preview.Code, pageText(preview))
	w := confirmImport(t, ui, "vehicles", confirmForm(t, preview.Body.String()))
	require.Equal(t, http.StatusOK, w.Code, pageText(w))
	vehicles, _, _ := storetest.CountImportRows(t, store)
	require.Equal(t, 2, vehicles)

	preview = uploadImport(t, ui, "drivers", driversHeader+"Imp-Ana@Example.org,Ana,imp-101 imp-102\n")
	require.Equal(t, http.StatusOK, preview.Code, pageText(preview))
	w = confirmImport(t, ui, "drivers", confirmForm(t, preview.Body.String()))
	require.Equal(t, http.StatusOK, w.Code, pageText(w))
	m := regexp.MustCompile(`class="pw">([^<]*)</span>`).FindStringSubmatch(w.Body.String())
	require.NotNil(t, m, "the result page shows the new driver's password")

	user, err := store.GetUserByEmail(context.Background(), "imp-ana@example.org")
	require.NoError(t, err)
	assert.Equal(t, model.RoleDriver, user.Role)
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(m[1])))
	assert.Contains(t, w.Body.String(), fmt.Sprintf(`href="/admin/driver-setup?user=%d"`, user.ID))
	assert.ElementsMatch(t, []string{"imp-101", "imp-102"}, storetest.AssignedVehicles(t, store, user.ID))

	// A file whose last row fails can't be imported, even with a signed
	// preview: nothing of it is written.
	require.NoError(t, store.SetVehicleActive(context.Background(), "imp-102", false))
	file := driversHeader + "imp-bo@example.org,Bo,imp-101\nimp-cy@example.org,Cy,imp-102\n"
	preview = uploadImport(t, ui, "drivers", file)
	require.Equal(t, http.StatusUnprocessableEntity, preview.Code)
	assert.Contains(t, pageText(preview), "vehicle imp-102 is inactive")
	w = confirmImport(t, ui, "drivers", signedForm("drivers", file, time.Now()))
	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	_, users, assignments := storetest.CountImportRows(t, store)
	assert.Equal(t, 1, users)
	assert.Equal(t, 2, assignments)
}

// A preview imports once: confirming it again within its hour doesn't bring
// back a driver or a vehicle deleted since the first import.
func TestStore_Import_PreviewImportedOnce(t *testing.T) {
	st := storetest.NewImportTestStore(t)
	ctx := context.Background()
	storetest.AddImportVehicle(t, st, "imp-v1", "V1", true)

	preview := storetest.NewTestPreview(t)
	drivers := []store.DriverImportRow{{Line: 2, Email: "imp-ana@example.org", Name: "Ana", VehicleIDs: []string{"imp-v1"}}}
	got, err := st.ImportDrivers(ctx, preview, drivers, generateDriverPassword)
	require.NoError(t, err)
	require.Equal(t, store.ImportNew, got[0].Status)
	_, err = st.Pool().Exec(ctx, `DELETE FROM user_vehicles WHERE user_id = $1`, got[0].UserID)
	require.NoError(t, err)
	_, err = st.Pool().Exec(ctx, `DELETE FROM users WHERE id = $1`, got[0].UserID)
	require.NoError(t, err)

	_, err = st.ImportDrivers(ctx, preview, drivers, generateDriverPassword)
	assert.ErrorIs(t, err, store.ErrPreviewImported)
	_, users, assignments := storetest.CountImportRows(t, st)
	assert.Equal(t, 0, users, "the deleted driver isn't made again")
	assert.Equal(t, 0, assignments)

	preview = storetest.NewTestPreview(t)
	vehicles := []store.VehicleImportRow{{Line: 2, ID: "imp-new", Label: "New"}}
	_, err = st.ImportVehicles(ctx, preview, vehicles)
	require.NoError(t, err)
	_, err = st.Pool().Exec(ctx, `DELETE FROM vehicles WHERE id = 'imp-new'`)
	require.NoError(t, err)
	_, err = st.ImportVehicles(ctx, preview, vehicles)
	assert.ErrorIs(t, err, store.ErrPreviewImported)
	n, _, _ := storetest.CountImportRows(t, st)
	assert.Equal(t, 1, n, "only imp-v1; the deleted vehicle isn't made again")
}

// sessionlessStore is the database with the session check answered by
// revocations, which knows the test session's admin.
type sessionlessStore struct {
	databaseStore
	revocations *authtest.FakeRevocations
}

func (s sessionlessStore) IsTokenRevoked(ctx context.Context, jti string) (bool, error) {
	return s.revocations.IsTokenRevoked(ctx, jti)
}

func (s sessionlessStore) IsUserActiveInRole(ctx context.Context, userID int64, role string, issuedAt time.Time) (bool, error) {
	return s.revocations.IsUserActiveInRole(ctx, userID, role, issuedAt)
}
