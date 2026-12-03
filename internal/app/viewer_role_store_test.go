package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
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

// TestViewer_ThroughTheServer is the whole path against the database: a
// viewer signs in to the admin and through the API, reads both, and every
// change it tries, on a page, in the admin API or as a driver, is refused
// with nothing saved and nothing recorded.
func TestViewer_ThroughTheServer(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	_, err := store.CreateUser(ctx, "Vic", "aud-vic@example.org", "a-password", model.RoleViewer)
	require.NoError(t, err)
	_, err = store.CreateVehicle(ctx, "aud-v", "Bus 7", "")
	require.NoError(t, err)

	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return nil }, reportertest.Settings)
	h, err := newHandler(serverStore{store, &noopStore{}}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(),
		adminUIConfig{enabled: true, stalenessThreshold: 5 * time.Minute}, false, "", nil, nil, nil,
		alerting.NewAlertWatcher(store, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now))
	require.NoError(t, err)
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// The admin's sign-in form.
	req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader("email=aud-vic%40example.org&password=a-password"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := serve(req)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	require.Len(t, w.Result().Cookies(), 1)
	session := w.Result().Cookies()[0]

	// The JSON API's sign-in.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"aud-vic@example.org","password":"a-password"}`))
	req.Header.Set("Content-Type", "application/json")
	w = serve(req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var login auth.LoginResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&login))
	bearer := "Bearer " + login.AccessToken

	// Signed in, and the sign-ins recorded, so from here nothing should be.
	before := storetest.AuditFixtureState(t, store)

	req = httptest.NewRequest(http.MethodGet, "/admin/vehicles", nil)
	req.AddCookie(session)
	w = serve(req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Bus 7")
	assert.Empty(t, writeControls(w.Body.String()))

	req = httptest.NewRequest(http.MethodPost, "/admin/vehicles", strings.NewReader("id=aud-new&label=New"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(session)
	w = serve(req)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), "Your account can look but not change")

	// The JSON API, with the token its sign-in gave.
	for _, tc := range []struct {
		method, path, body string
		want               int
		wantError          string
	}{
		{http.MethodGet, "/api/v1/admin/vehicles/aud-v", "", http.StatusOK, ""},
		{http.MethodPost, "/api/v1/admin/vehicles", `{"id":"aud-api","label":"API"}`, http.StatusForbidden, "admin access required"},
		{http.MethodDelete, "/api/v1/admin/vehicles/aud-v", "", http.StatusForbidden, "admin access required"},
		{http.MethodPost, "/api/v1/trips/start", `{"vehicle_id":"aud-v","route_id":"R1"}`, http.StatusForbidden, "forbidden"},
		{http.MethodPost, "/api/v1/locations", `{"vehicle_id":"aud-v","latitude":47.6,"longitude":-122.3,"timestamp":1}`, http.StatusForbidden, "forbidden"},
	} {
		req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", bearer)
		w = serve(req)
		assert.Equal(t, tc.want, w.Code, "%s %s: %s", tc.method, tc.path, w.Body.String())
		if tc.wantError != "" {
			assert.Equal(t, tc.wantError, apitest.DecodeError(t, w), "%s %s", tc.method, tc.path)
		}
	}

	assert.Equal(t, before, storetest.AuditFixtureState(t, store), "nothing a viewer tried was saved or recorded")
	exists, err := store.VehicleExists(ctx, "aud-new")
	require.NoError(t, err)
	assert.False(t, exists)
}
