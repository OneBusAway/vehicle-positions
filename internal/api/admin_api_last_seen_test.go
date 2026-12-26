package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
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

func TestHandleListUsers_FiltersRecordedSignIns(t *testing.T) {
	st := storetest.New(t)
	emails := []string{
		"activity-fixture-recent@example.com", "activity-fixture-older@example.com",
		"activity-fixture-never@example.com", "activity-fixture-admin@example.com",
	}
	storetest.CleanupTestUsers(t, st, emails...)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, st, emails...) })
	_, err := st.Pool().Exec(t.Context(), `
		INSERT INTO users (name, email, password_hash, role, last_seen_at) VALUES
		('Recent', $1, 'unused', 'driver', NOW()),
		('Older', $2, 'unused', 'driver', NOW() - INTERVAL '31 days'),
		('Never', $3, 'unused', 'driver', NULL),
		('Admin', $4, 'unused', 'admin', NULL)
	`, emails[0], emails[1], emails[2], emails[3])
	require.NoError(t, err)

	for i, seen := range []string{"recent", "older", "never"} {
		t.Run(seen, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?q=activity-fixture-&role=driver&limit=1&seen="+seen, nil)
			HandleListUsers(st).ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var body userListResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Len(t, body.Users, 1)
			assert.Equal(t, emails[i], body.Users[0].Email)
			assert.False(t, body.HasMore)
		})
	}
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
