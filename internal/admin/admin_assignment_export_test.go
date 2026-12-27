package admin

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAssignmentExport_RegisteredForAdminsAndViewers(t *testing.T) {
	ui := newTestAdminUI(t)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	page := getAdminPage(t, mux, "/admin/users")
	assert.Contains(t, page, `href="/admin/users/assignments.csv"`)

	rec := requestAdminPage(t, mux, "/admin/users/assignments.csv")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/csv; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Equal(t, `attachment; filename="vehicle-assignments.csv"`, rec.Header().Get("Content-Disposition"))
	rows, err := csv.NewReader(rec.Body).ReadAll()
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"driver_email", "driver_name", "driver_active", "vehicle_id", "vehicle_label", "agency_tag", "vehicle_active"}}, rows)

	req := httptest.NewRequest(http.MethodGet, "/admin/users/assignments.csv", nil)
	req.AddCookie(admintest.CookieFor(t, model.RoleViewer))
	viewer := httptest.NewRecorder()
	mux.ServeHTTP(viewer, req)
	require.Equal(t, http.StatusOK, viewer.Code)
	viewerRows, err := csv.NewReader(viewer.Body).ReadAll()
	require.NoError(t, err)
	assert.Equal(t, rows, viewerRows)

	req = httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.AddCookie(admintest.CookieFor(t, model.RoleViewer))
	viewer = httptest.NewRecorder()
	mux.ServeHTTP(viewer, req)
	require.Equal(t, http.StatusOK, viewer.Code)
	assert.Contains(t, viewer.Body.String(), `href="/admin/users/assignments.csv"`)
}

func TestAssignmentExport_UsesSavedRoster(t *testing.T) {
	st := storetest.NewImportTestStore(t)
	ctx := context.Background()
	driver := storetest.AddImportUser(t, st, "+Night, Crew", "imp-crew@example.org", model.RoleDriver)
	admin := storetest.AddImportUser(t, st, "Relief", "imp-relief@example.org", model.RoleAdmin)
	storetest.AddImportUser(t, st, "Unassigned", "imp-unassigned@example.org", model.RoleDriver)
	_, err := st.UpsertVehicle(ctx, "imp-10", "Coach, Pool", "north")
	require.NoError(t, err)
	_, err = st.UpsertVehicle(ctx, "imp-20", "Standby", "north")
	require.NoError(t, err)
	_, err = st.CreateAssignment(ctx, driver, "imp-20")
	require.NoError(t, err)
	_, err = st.CreateAssignment(ctx, driver, "imp-10")
	require.NoError(t, err)
	_, err = st.CreateAssignment(ctx, admin, "imp-10")
	require.NoError(t, err)
	require.NoError(t, st.SetVehicleActive(ctx, "imp-20", false))
	require.NoError(t, st.SetUserActiveAndRevokeSessions(ctx, driver, false))

	ui := newTestAdminUI(t)
	ui.roster = st
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	rec := requestAdminPage(t, mux, "/admin/users/assignments.csv")
	require.Equal(t, http.StatusOK, rec.Code)
	rows, err := csv.NewReader(rec.Body).ReadAll()
	require.NoError(t, err)

	var fixtureRows [][]string
	for _, row := range rows {
		if strings.HasPrefix(row[0], "imp-") {
			fixtureRows = append(fixtureRows, row)
		}
	}
	assert.Equal(t, [][]string{
		{"imp-crew@example.org", "'+Night, Crew", "false", "imp-10", "Coach, Pool", "north", "true"},
		{"imp-crew@example.org", "'+Night, Crew", "false", "imp-20", "Standby", "north", "false"},
		{"imp-relief@example.org", "Relief", "true", "imp-10", "Coach, Pool", "north", "true"},
	}, fixtureRows)
	assert.NotContains(t, rec.Body.String(), "original-pass")
}
