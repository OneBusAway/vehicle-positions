package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// getAuditAPI sends GET /api/v1/admin/audit with query to the handler over
// log, as role: the claims auth.RequireAuth would have put on the context.
func getAuditAPI(t *testing.T, log audit.AuditLogLister, role, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit"+query, nil)
	req = req.WithContext(auth.ContextWithClaims(req.Context(), jwt.MapClaims{"sub": "9", "role": role}))
	w := httptest.NewRecorder()
	HandleListAuditEntries(log, nil)(w, req)
	return w
}

// auditAPIEntries is two rows as the store returns them: an admin's edit of
// a vehicle, and an account the server created, which has no actor and no
// before.
func auditAPIEntries() []audit.AuditEntry {
	actor := int64(5)
	nairobi := time.FixedZone("EAT", 3*60*60)
	return []audit.AuditEntry{
		{
			ID: 12, At: time.Date(2026, 11, 23, 11, 14, 3, 0, nairobi), ActorID: &actor,
			ActorEmail: "ops@example.org", ActorIP: "203.0.113.24",
			ObjectType: audit.AuditVehicle, ObjectID: "bus-1", Action: audit.AuditUpdate,
			Before: json.RawMessage(`{"label": "Bus One", "active": true, "agency_tag": ""}`),
			After:  json.RawMessage(`{"label": "Bus 1", "active": true, "agency_tag": ""}`),
		},
		{
			ID: 11, At: time.Date(2026, 11, 23, 8, 0, 0, 0, time.UTC),
			ObjectType: audit.AuditUser, ObjectID: "1", Action: audit.AuditCreate,
			After:       json.RawMessage(`{"name": "Ops", "role": "admin", "email": "ops@example.org", "active": true}`),
			AccountName: "Ops",
		},
	}
}

// TestListAuditEntries_Entries pins each entry's fields for an admin: the
// time in UTC, the actor or nulls for the server, the object, the action,
// and before and after as the JSON objects the log stored, null where the
// row has none.
func TestListAuditEntries_Entries(t *testing.T) {
	w := getAuditAPI(t, &apitest.FakeAuditLog{Entries: auditAPIEntries()}, model.RoleAdmin, "")

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.JSONEq(t, `{
		"count": 2,
		"has_more": false,
		"entries": [
			{
				"id": 12, "at": "2026-11-23T08:14:03Z",
				"actor_id": 5, "actor_email": "ops@example.org", "actor_ip": "203.0.113.24",
				"object_type": "vehicle", "object_id": "bus-1", "action": "update",
				"before": {"label": "Bus One", "active": true, "agency_tag": ""},
				"after": {"label": "Bus 1", "active": true, "agency_tag": ""}
			},
			{
				"id": 11, "at": "2026-11-23T08:00:00Z",
				"actor_id": null, "actor_email": "", "actor_ip": "",
				"object_type": "user", "object_id": "1", "action": "create",
				"before": null,
				"after": {"name": "Ops", "role": "admin", "email": "ops@example.org", "active": true}
			}
		]
	}`, w.Body.String())
}

// TestListAuditEntries_SignIn pins a sign-in's fields: the account it is by is
// the object too, and after says which way in.
func TestListAuditEntries_SignIn(t *testing.T) {
	actor := int64(5)
	log := &apitest.FakeAuditLog{Entries: []audit.AuditEntry{{
		ID: 13, At: time.Date(2026, 11, 24, 8, 0, 0, 0, time.UTC), ActorID: &actor,
		ActorEmail: "ops@example.org", ActorIP: "203.0.113.24", AccountName: "Ops",
		ObjectType: audit.AuditSession, ObjectID: "5", Action: audit.AuditSignIn, After: apitest.FieldsJSON(t, audit.SessionAudit{Via: audit.AuditViaAPI}),
	}}}

	w := getAuditAPI(t, log, model.RoleAdmin, "?type=session")

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{
		"count": 1,
		"has_more": false,
		"entries": [{
			"id": 13, "at": "2026-11-24T08:00:00Z",
			"actor_id": 5, "actor_email": "ops@example.org", "actor_ip": "203.0.113.24",
			"object_type": "session", "object_id": "5", "action": "sign_in",
			"before": null,
			"after": {"via": "api"}
		}]
	}`, w.Body.String())
}

// TestListAuditEntries_LeavesOutTheAddressForAViewer: a viewer gets every
// entry an admin gets, without actor_ip at all, as a viewer's Audit log page
// leaves the address out.
func TestListAuditEntries_LeavesOutTheAddressForAViewer(t *testing.T) {
	log := &apitest.FakeAuditLog{Entries: auditAPIEntries()}
	admin := getAuditAPI(t, log, model.RoleAdmin, "")
	viewer := getAuditAPI(t, log, model.RoleViewer, "")
	require.Equal(t, http.StatusOK, viewer.Code, viewer.Body.String())

	var adminBody, viewerBody struct {
		Entries []map[string]any `json:"entries"`
	}
	require.NoError(t, json.Unmarshal(admin.Body.Bytes(), &adminBody))
	require.NoError(t, json.Unmarshal(viewer.Body.Bytes(), &viewerBody))
	require.Len(t, viewerBody.Entries, 2)
	for i, entry := range viewerBody.Entries {
		assert.NotContains(t, entry, "actor_ip")
		assert.Contains(t, adminBody.Entries[i], "actor_ip")
		delete(adminBody.Entries[i], "actor_ip")
		assert.Equal(t, adminBody.Entries[i], entry, "a viewer gets the rest of the entry as an admin does")
	}
	assert.NotContains(t, viewer.Body.String(), "203.0.113.24")
}

// TestListAuditEntries_Filters checks the API reads the Audit log page's
// filters and the admin lists' limit and offset, and asks the store for one
// row more than a page.
func TestListAuditEntries_Filters(t *testing.T) {
	actor := int64(7)
	tests := []struct {
		name  string
		query string
		want  audit.AuditFilter
	}{
		{name: "none", query: "", want: audit.AuditFilter{Limit: httpx.DefaultListLimit + 1}},
		{name: "one kind of object", query: "?type=api_key", want: audit.AuditFilter{ObjectType: audit.AuditAPIKey, Limit: httpx.DefaultListLimit + 1}},
		{name: "the sign-ins", query: "?type=session", want: audit.AuditFilter{ObjectType: audit.AuditSession, Limit: httpx.DefaultListLimit + 1}},
		{name: "one account's sign-ins", query: "?type=session&id=5", want: audit.AuditFilter{ObjectType: audit.AuditSession, ObjectID: "5", Limit: httpx.DefaultListLimit + 1}},
		{name: "one object", query: "?type=vehicle&id=bus-1", want: audit.AuditFilter{ObjectType: audit.AuditVehicle, ObjectID: "bus-1", Limit: httpx.DefaultListLimit + 1}},
		{name: "one admin", query: "?actor=7", want: audit.AuditFilter{ActorID: &actor, Limit: httpx.DefaultListLimit + 1}},
		{name: "a page", query: "?limit=20&offset=40", want: audit.AuditFilter{Limit: 21, Offset: 40}},
		{name: "the largest page", query: "?limit=200", want: audit.AuditFilter{Limit: httpx.MaxListLimit + 1}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := &apitest.FakeAuditLog{}
			w := getAuditAPI(t, log, model.RoleAdmin, tt.query)

			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Len(t, log.Asked, 1)
			assert.Equal(t, tt.want, log.Asked[0])
		})
	}
}

// TestListAuditEntries_BadQuery: a filter the page would refuse, or a limit
// or offset the other admin lists would, is a 400 with the reason, and the
// log is not read.
func TestListAuditEntries_BadQuery(t *testing.T) {
	tests := []struct {
		query string
		want  string
	}{
		{"?type=bus", "type must be vehicle, user, trip, api_key, session, notice or alert_webhook"},
		{"?id=bus-1", "id needs a type"},
		{"?actor=ops", "actor must be a user id"},
		{"?actor=0", "actor must be a user id"},
		{"?from=2025-02-29", "from must be a date in YYYY-MM-DD form"},
		{"?through=20/11/2025", "through must be a date in YYYY-MM-DD form"},
		{"?from=2025-11-21&through=2025-11-20", "from must be on or before through"},
		{"?limit=0", "limit must be between 1 and 200"},
		{"?limit=201", "limit must be between 1 and 200"},
		{"?offset=-1", "offset must be between 0 and 2147483647"},
	}

	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			log := &apitest.FakeAuditLog{}
			w := getAuditAPI(t, log, model.RoleAdmin, tt.query)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.JSONEq(t, `{"error":"`+tt.want+`"}`, w.Body.String())
			assert.Empty(t, log.Asked)
		})
	}
}

// TestListAuditEntries_HasMore: the extra row the store returns past limit
// sets has_more and is not sent.
func TestListAuditEntries_HasMore(t *testing.T) {
	entries := auditAPIEntries()

	w := getAuditAPI(t, &apitest.FakeAuditLog{Entries: entries}, model.RoleAdmin, "?limit=1")
	require.Equal(t, http.StatusOK, w.Code)
	var page auditListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	assert.True(t, page.HasMore)
	assert.Equal(t, 1, page.Count)
	require.Len(t, page.Entries, 1)
	assert.Equal(t, int64(12), page.Entries[0].ID, "the newest row, as the store returned it first")

	w = getAuditAPI(t, &apitest.FakeAuditLog{Entries: entries}, model.RoleAdmin, "?limit=2")
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	assert.False(t, page.HasMore, "a page that fits exactly has no more")
	assert.Equal(t, 2, page.Count)
}

// TestListAuditEntries_EmptyLog: no rows is an empty list, not null.
func TestListAuditEntries_EmptyLog(t *testing.T) {
	w := getAuditAPI(t, &apitest.FakeAuditLog{}, model.RoleAdmin, "")

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"count":0,"has_more":false,"entries":[]}`, w.Body.String())
}

type failingAuditLog struct{}

func (failingAuditLog) ListAuditEntries(context.Context, audit.AuditFilter) ([]audit.AuditEntry, error) {
	return nil, errors.New("connection refused")
}

func TestListAuditEntries_StoreError(t *testing.T) {
	w := getAuditAPI(t, failingAuditLog{}, model.RoleAdmin, "")

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.JSONEq(t, `{"error":"internal server error"}`, w.Body.String())
	assert.NotContains(t, w.Body.String(), "connection refused")
}
