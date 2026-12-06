package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seenAt is a sign-in time, in UTC as the store hands it over.
var seenAt = time.Date(2026, 11, 20, 10, 30, 0, 0, time.UTC)

// userFields decodes a user object's fields raw, so a test can tell a null
// field from one that is missing.
func userFields(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &fields))
	return fields
}

// TestHandleListUsers_LastSeenAt: each user in the list carries last_seen_at,
// null for one who has never signed in.
func TestHandleListUsers_LastSeenAt(t *testing.T) {
	store := &apitest.MockUserPager{Users: []store.UserResponse{
		{ID: 1, Name: "Never", Email: "never@example.com", Role: "driver", Active: true},
		{ID: 2, Name: "Seen", Email: "seen@example.com", Role: "driver", Active: true, LastSeenAt: &seenAt},
	}}
	rec := httptest.NewRecorder()
	HandleListUsers(store).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body struct {
		Users []json.RawMessage `json:"users"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Users, 2)
	assert.Equal(t, "null", string(userFields(t, body.Users[0])["last_seen_at"]))
	assert.Equal(t, `"2026-11-20T10:30:00Z"`, string(userFields(t, body.Users[1])["last_seen_at"]))
}

// TestHandleGetUser_LastSeenAt: one user carries last_seen_at too.
func TestHandleGetUser_LastSeenAt(t *testing.T) {
	for want, user := range map[string]*store.UserResponse{
		"null":                   {ID: 1, Name: "Never", Email: "never@example.com", Role: "driver", Active: true},
		`"2026-11-20T10:30:00Z"`: {ID: 2, Name: "Seen", Email: "seen@example.com", Role: "driver", Active: true, LastSeenAt: &seenAt},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users/1", nil)
		req.SetPathValue("id", "1")
		rec := httptest.NewRecorder()
		HandleGetUser(&mockUserGetter{user: user}).ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, want, string(userFields(t, rec.Body.Bytes())["last_seen_at"]), user.Name)
	}
}
