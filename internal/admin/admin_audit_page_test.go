package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newAuditMux(t *testing.T, log audit.AuditLogLister) *http.ServeMux {
	t.Helper()
	ui := newTestAdminUI(t)
	ui.auditLog = log
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	return mux
}

// TestRequireAdminPage_NamesTheAuditActor is the same check for the admin
// pages' gate.
func TestRequireAdminPage_NamesTheAuditActor(t *testing.T) {
	next := &authtest.ActorRecorder{}
	req := httptest.NewRequest(http.MethodPost, "/admin/vehicles", nil)
	req.AddCookie(admintest.CookieFor(t, "admin"))
	w := httptest.NewRecorder()

	requireAdminPage(authtest.TestSecret, authtest.NewFakeRevocations(), false)(next).ServeHTTP(w, req)

	require.True(t, next.Called)
	// httptest's requests come from 192.0.2.1.
	assert.Equal(t, audit.AuditActor{UserID: 9, Email: "admin@test.com", IP: "192.0.2.1"}, next.Actor)
}

func TestAuditDetails(t *testing.T) {
	vehicle := map[string]any{"label": "Old", "agency_tag": "", "active": true}
	tests := []struct {
		name          string
		before, after map[string]any
		want          []auditDetail
	}{
		{
			name:  "a create lists every field it set",
			after: vehicle,
			want:  []auditDetail{{Label: "Label", To: "Old"}, {Label: "Agency tag", To: "none"}, {Label: "Status", To: "Active"}},
		},
		{
			name:   "a delete lists every field it removed",
			before: map[string]any{"name": "Ana", "email": "ana@example.org", "role": "driver", "active": false},
			want:   []auditDetail{{Label: "Name", From: "Ana"}, {Label: "Email", From: "ana@example.org"}, {Label: "Role", From: "Driver"}, {Label: "Status", From: "Deactivated"}},
		},
		{
			name:   "an edit lists only the fields it changed",
			before: vehicle,
			after:  map[string]any{"label": "New", "agency_tag": "", "active": false},
			want:   []auditDetail{{Label: "Label", From: "Old", To: "New"}, {Label: "Status", From: "Active", To: "Deactivated"}},
		},
		{
			name:   "a trip's status in words",
			before: map[string]any{"status": "active"},
			after:  map[string]any{"status": "completed"},
			want:   []auditDetail{{Label: "Status", From: "Running", To: "Ended"}},
		},
		{
			name:  "a sign-in to the admin site",
			after: map[string]any{"via": "admin"},
			want:  []auditDetail{{Label: "Through", To: "Admin site"}},
		},
		{
			name:  "a sign-in through the API",
			after: map[string]any{"via": "api"},
			want:  []auditDetail{{Label: "Through", To: "API"}},
		},
		{
			name:  "an assignment names the vehicle",
			after: map[string]any{"vehicle_id": "v-12"},
			want:  []auditDetail{{Label: "Vehicle", To: "v-12"}},
		},
		{
			name: "a new password has none",
			want: []auditDetail{},
		},
		{
			name: "a new rider notice, in words and on the page's clock",
			after: map[string]any{
				"header": "Stop moved", "effect": "STOP_MOVED", "cause": "UNKNOWN_CAUSE", "description": "Across the road.",
				"covers": "stop ST1", "starts_at": "2026-12-07T03:00:00Z",
			},
			want: []auditDetail{
				{Label: "Header", To: "Stop moved"}, {Label: "Effect", To: "Stop moved"}, {Label: "Covers", To: "stop ST1"},
				{Label: "From", To: "7 Dec 2026 06:00"}, {Label: "Description", To: "Across the road."}, {Label: "Cause", To: "Not given"},
			},
		},
		{
			name:   "a rider notice given an end, then ended by hand",
			before: map[string]any{"header": "Stop moved", "starts_at": "2026-12-07T03:00:00Z"},
			after:  map[string]any{"header": "Stop moved", "starts_at": "2026-12-07T03:00:00Z", "ends_at": "2026-12-09T15:00:00Z", "ended_at": "2026-12-08T21:30:00Z"},
			want:   []auditDetail{{Label: "Until", To: "9 Dec 2026 18:00"}, {Label: "Ended", To: "9 Dec 2026 00:30"}},
		},
	}
	nairobi, err := time.LoadLocation("Africa/Nairobi")
	require.NoError(t, err)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, auditDetails(tc.before, tc.after, nairobi))
		})
	}
}

// TestAuditPage_Rows checks each row says what changed, to what, by whom and
// from where, and links to the object's history and the admin's changes.
func TestAuditPage_Rows(t *testing.T) {
	admin := int64(7)
	at := time.Date(2026, 11, 20, 14, 5, 0, 0, time.UTC)
	log := &apitest.FakeAuditLog{Entries: []audit.AuditEntry{
		{
			ID: 3, At: at, ActorID: &admin, ActorEmail: "ops@example.org", ActorIP: "198.51.100.9",
			ObjectType: audit.AuditVehicle, ObjectID: "v-12", Action: audit.AuditUpdate,
			Before: apitest.FieldsJSON(t, audit.VehicleAudit{Label: "Old", AgencyTag: "north", Active: true}),
			After:  apitest.FieldsJSON(t, audit.VehicleAudit{Label: "Renamed", AgencyTag: "north", Active: true}),
		},
		{
			ID: 2, At: at, ObjectType: audit.AuditUser, ObjectID: "5", Action: audit.AuditCreate,
			After: apitest.FieldsJSON(t, audit.UserAudit{Name: "Administrator", Email: "boot@example.org", Role: model.RoleAdmin, Active: true}),
		},
		{
			ID: 1, At: at, ActorID: &admin, ActorEmail: "ops@example.org", ActorIP: "198.51.100.9",
			ObjectType: audit.AuditUser, ObjectID: "6", Action: audit.AuditPassword,
		},
		{
			ID: 1, At: at, ActorID: &admin, ActorEmail: "ops@example.org", ActorIP: "198.51.100.9",
			ObjectType: audit.AuditUser, ObjectID: "7", Action: audit.AuditPassword, AccountName: "Joseph Kamau",
		},
		{
			ID: 0, At: at, ActorID: &admin, ActorEmail: "ops@example.org", ActorIP: "198.51.100.9",
			ObjectType: audit.AuditTrip, ObjectID: "12", Action: audit.AuditEnd,
			Before: apitest.FieldsJSON(t, audit.TripAudit{Status: "active"}), After: apitest.FieldsJSON(t, audit.TripAudit{Status: "completed"}),
		},
	}}
	body := getAdminPage(t, newAuditMux(t, log), "/admin/audit")

	assert.Contains(t, body, `Edited vehicle <a href="/admin/audit?id=v-12&amp;type=vehicle">Renamed</a>`)
	assert.Contains(t, body, `<span class="muted">Label</span> Old &rarr; Renamed`)
	assert.NotContains(t, body, `<span class="muted">Agency tag</span>`, "an unchanged field is not listed")
	assert.Contains(t, body, `<a href="/admin/audit?actor=7">ops@example.org</a><span class="sub num">198.51.100.9</span>`)
	assert.Contains(t, body, `14:05<span class="sub">`+formatDay(at, time.UTC, time.Now())+`</span>`, "times are on the page's clock, UTC with no schedule")

	assert.Contains(t, body, `Created account <a href="/admin/audit?id=5&amp;type=user">Administrator</a>`)
	assert.Contains(t, body, `<span class="muted">Server</span>`, "a change the server made has no admin")

	assert.Contains(t, body, `Set a new password for <a href="/admin/audit?id=7&amp;type=user">Joseph Kamau</a>`, "a row with no fields names the account as it is called now")
	assert.Contains(t, body, `Set a new password for <a href="/admin/audit?id=6&amp;type=user">account 6</a>`, "and by its id once it is deleted")

	assert.Contains(t, body, `Ended trip <a href="/admin/audit?id=12&amp;type=trip">12</a>`)
	assert.Contains(t, body, `<span class="muted">Status</span> Running &rarr; Ended`)
}

func TestAuditPage_WebhookRows(t *testing.T) {
	log := &apitest.FakeAuditLog{Entries: []audit.AuditEntry{
		{ObjectType: audit.AuditAlertWebhook, ObjectID: "all", Action: audit.AuditRetryAll},
		{ObjectType: audit.AuditAlertWebhook, ObjectID: "test", Action: audit.AuditTest},
	}}
	mux := newAuditMux(t, log)

	body := getAdminPage(t, mux, "/admin/audit")
	assert.Contains(t, body, `Retried <a href="/admin/audit?id=all&amp;type=alert_webhook">all failed alert webhooks</a>`)
	assert.Contains(t, body, `Sent <a href="/admin/audit?id=test&amp;type=alert_webhook">test alert webhook</a>`)

	body = getAdminPage(t, mux, "/admin/audit?type=alert_webhook&id=all")
	assert.Contains(t, body, "History of all failed alert webhooks")
}

// TestAuditPage_Filters checks the page asks the store for what its query
// names, a page at a time, and refuses a filter that names nothing.
func TestAuditPage_Filters(t *testing.T) {
	t.Run("narrowed and paged", func(t *testing.T) {
		log := &apitest.FakeAuditLog{}
		getAdminPage(t, newAuditMux(t, log), "/admin/audit?type=vehicle&id=v-12&actor=7&page=2")

		require.Len(t, log.Asked, 1)
		got := log.Asked[0]
		require.NotNil(t, got.ActorID)
		assert.Equal(t, int64(7), *got.ActorID)
		got.ActorID = nil
		assert.Equal(t, audit.AuditFilter{ObjectType: audit.AuditVehicle, ObjectID: "v-12", Limit: adminPageSize + 1, Offset: adminPageSize}, got)
	})

	t.Run("unfiltered", func(t *testing.T) {
		log := &apitest.FakeAuditLog{}
		getAdminPage(t, newAuditMux(t, log), "/admin/audit")
		require.Len(t, log.Asked, 1)
		assert.Equal(t, audit.AuditFilter{Limit: adminPageSize + 1}, log.Asked[0])
	})

	t.Run("dates carried between pages and chips", func(t *testing.T) {
		log := &apitest.FakeAuditLog{Entries: make([]audit.AuditEntry, adminPageSize+1)}
		body := getAdminPage(t, newAuditMux(t, log), "/admin/audit?actor=7&from=2025-11-20&through=2025-11-22")
		require.Len(t, log.Asked, 1)
		assert.Equal(t, "UTC", log.Asked[0].Timezone)
		assert.Contains(t, body, `name="from" value="2025-11-20"`)
		assert.Contains(t, body, `name="through" value="2025-11-22"`)
		assert.Contains(t, body, `href="/admin/audit?actor=7&amp;from=2025-11-20&amp;page=2&amp;through=2025-11-22"`)
		assert.Contains(t, body, `href="/admin/audit?from=2025-11-20&amp;through=2025-11-22&amp;type=session"`)
		assert.Contains(t, body, `href="/admin/audit?actor=7">Clear dates`)
	})

	for query, want := range map[string]string{
		"type=driver": "type must be vehicle, user, trip, api_key, session, notice or alert_webhook",
		"id=v-12":     "id needs a type",
		"actor=ops":   "actor must be a user id",
		"actor=0":     "actor must be a user id",
		"actor=-7":    "actor must be a user id",
		"from=bad":    "from must be a date in YYYY-MM-DD form",
	} {
		t.Run("refuses "+query, func(t *testing.T) {
			log := &apitest.FakeAuditLog{}
			w := requestAdminPage(t, newAuditMux(t, log), "/admin/audit?"+query)
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, w.Body.String(), want)
			assert.Empty(t, log.Asked, "nothing is read for a bad filter")
		})
	}
}

// TestAuditPage_HeadlineAndChips checks the headline names what is shown and
// the chip for it is marked: a chip shows a whole kind, so none is marked for
// one object's history or one admin's changes.
func TestAuditPage_HeadlineAndChips(t *testing.T) {
	admin := int64(7)
	vehicleRow := audit.AuditEntry{
		ID: 1, At: time.Now(), ActorID: &admin, ActorEmail: "ops@example.org",
		ObjectType: audit.AuditVehicle, ObjectID: "v-12", Action: audit.AuditDeactivate,
		Before: apitest.FieldsJSON(t, audit.VehicleAudit{Label: "Van 12", Active: true}),
		After:  apitest.FieldsJSON(t, audit.VehicleAudit{Label: "Van 12", Active: false}),
	}
	signInRow := audit.AuditEntry{
		ID: 3, At: time.Now(), ActorID: &admin, ActorEmail: "ops@example.org", AccountName: "Ana Diaz",
		ObjectType: audit.AuditSession, ObjectID: "7", Action: audit.AuditSignIn, After: apitest.FieldsJSON(t, audit.SessionAudit{Via: audit.AuditViaAdmin}),
	}
	tests := []struct {
		query    string
		entries  []audit.AuditEntry
		headline string
		current  string
	}{
		{"", []audit.AuditEntry{vehicleRow}, "Who changed what", "All"},
		{"?type=vehicle", []audit.AuditEntry{vehicleRow}, "Who changed what", "Vehicles"},
		{"?type=vehicle&id=v-12", []audit.AuditEntry{vehicleRow}, "History of Van 12", ""},
		{"?type=vehicle&id=v-99", nil, "History of vehicle v-99", ""},
		{"?type=trip&id=12", []audit.AuditEntry{{ID: 2, At: time.Now(), ObjectType: audit.AuditTrip, ObjectID: "12", Action: audit.AuditEnd}}, "History of trip 12", ""},
		{"?actor=7", []audit.AuditEntry{vehicleRow}, "What ops@example.org did", ""},
		{"?actor=8", nil, "What account 8 did", ""},
		{"?type=session", []audit.AuditEntry{signInRow}, "Who signed in", "Sign-ins"},
		{"?type=session&id=7", []audit.AuditEntry{signInRow}, "Sign-ins for Ana Diaz", ""},
		{"?type=session&id=9", nil, "Sign-ins for account 9", ""},
		{"?type=session&actor=7", []audit.AuditEntry{signInRow}, "What ops@example.org did", ""},
	}
	for _, tc := range tests {
		t.Run(tc.query, func(t *testing.T) {
			body := getAdminPage(t, newAuditMux(t, &apitest.FakeAuditLog{Entries: tc.entries}), "/admin/audit"+tc.query)
			assert.Contains(t, body, `<h2 class="h1">`+tc.headline+`</h2>`)
			for _, label := range []string{"All", "Vehicles", "Accounts", "Trips", "API keys", "Sign-ins"} {
				isCurrent := strings.Contains(body, `aria-current="true">`+label+`</a>`)
				assert.Equal(t, label == tc.current, isCurrent, "chip %s", label)
			}
		})
	}
}

// TestAuditPage_EmptyAndPaged checks the empty state, and that a full page
// links to the next with the filter kept.
func TestAuditPage_EmptyAndPaged(t *testing.T) {
	t.Run("nothing yet", func(t *testing.T) {
		body := getAdminPage(t, newAuditMux(t, &apitest.FakeAuditLog{}), "/admin/audit")
		assert.Contains(t, body, "Nothing yet")
	})

	t.Run("nothing for a filter", func(t *testing.T) {
		body := getAdminPage(t, newAuditMux(t, &apitest.FakeAuditLog{}), "/admin/audit?type=trip")
		assert.Contains(t, body, "Nothing here")
	})

	t.Run("a full page", func(t *testing.T) {
		entries := make([]audit.AuditEntry, adminPageSize+1)
		for i := range entries {
			entries[i] = audit.AuditEntry{ID: int64(100 - i), At: time.Now(), ObjectType: audit.AuditTrip, ObjectID: "1", Action: audit.AuditEnd}
		}
		body := getAdminPage(t, newAuditMux(t, &apitest.FakeAuditLog{Entries: entries}), "/admin/audit?type=trip")
		assert.Equal(t, adminPageSize, strings.Count(body, "Ended trip"), "one row past the page is read, not shown")
		assert.Contains(t, body, "50 entries shown, page 1")
		assert.Contains(t, body, `href="/admin/audit?page=2&amp;type=trip"`)
	})
}

// TestAdminSidebar_LinksToAuditLog checks the rail has the page on every admin
// page and marks it open only on its own.
func TestAdminSidebar_LinksToAuditLog(t *testing.T) {
	mux := newAuditMux(t, &apitest.FakeAuditLog{})
	for path, want := range map[string]admintest.RailState{
		"/admin/audit":     admintest.RailOpen,
		"/admin/dashboard": admintest.RailLinked,
	} {
		t.Run(path, func(t *testing.T) {
			body := getAdminPage(t, mux, path)
			assert.Equal(t, want, admintest.RailLink(body, "/admin/audit"))
			assert.Contains(t, body, `<span class="rail-label">Audit log</span>`)
		})
	}
}
