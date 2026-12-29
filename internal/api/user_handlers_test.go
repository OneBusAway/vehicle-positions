package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nilUserPager answers with a nil slice. The real store never does, but the
// handler must not depend on that to keep "users" from encoding as null.
type nilUserPager struct{}

func (nilUserPager) ListUsersPage(context.Context, store.UserFilter) ([]store.UserResponse, error) {
	return nil, nil
}

type mockUserGetter struct {
	user *store.UserResponse
	err  error
}

func (m *mockUserGetter) GetUser(ctx context.Context, id int64) (*store.UserResponse, error) {
	return m.user, m.err
}

type mockUserCreator struct {
	user *store.UserResponse
	err  error
	name string
}

func (m *mockUserCreator) CreateUser(ctx context.Context, name, email, password, role string) (*store.UserResponse, error) {
	m.name = name
	return m.user, m.err
}

type mockUserDeleter struct {
	err error
}

func (m *mockUserDeleter) DeleteUser(ctx context.Context, id int64) error {
	return m.err
}

// putUser builds and runs a PUT /api/v1/admin/users/{id} request against
// HandleUpdateUser, returning the recorder for assertions.
func putUser(t *testing.T, store store.UserUpdater, id int64, body string) *httptest.ResponseRecorder {
	t.Helper()
	handler := HandleUpdateUser(store)
	idStr := strconv.FormatInt(id, 10)
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/"+idStr, bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", idStr)
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func newSampleUser() *store.UserResponse {
	return &store.UserResponse{
		ID:        1,
		Name:      "Alice",
		Email:     "alice@example.com",
		Role:      "admin",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
}

// --- List Users ---

// TestHandleListUsers_EmptyPage pins the whole body of an empty page: the
// three envelope keys and nothing else, with "users" as [] rather than null,
// whether the store hands back an empty slice or a nil one.
func TestHandleListUsers_EmptyPage(t *testing.T) {
	tests := []struct {
		name  string
		store store.UserPager
	}{
		{name: "empty slice from the store", store: &apitest.MockUserPager{Users: make([]store.UserResponse, 0)}},
		{name: "nil slice from the store", store: nilUserPager{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := HandleListUsers(tt.store)
			req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
			w := httptest.NewRecorder()
			handler(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, `{"count":0,"has_more":false,"users":[]}`, w.Body.String())
		})
	}
}

func TestHandleListUsers_WithUsers(t *testing.T) {
	users := []store.UserResponse{
		{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "admin"},
		{ID: 2, Name: "Bob", Email: "bob@example.com", Role: "driver"},
	}
	handler := HandleListUsers(&apitest.MockUserPager{Users: users})
	req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp userListResponse
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, 2, resp.Count)
	assert.False(t, resp.HasMore)
	require.Len(t, resp.Users, 2)
	assert.Equal(t, "Alice", resp.Users[0].Name)
	assert.Equal(t, "Bob", resp.Users[1].Name)
}

// TestHandleListUsers_HasMore pins the truncation signal at its boundary.
// The handler asks the store for one row past limit: getting it back sets
// has_more and the row is trimmed off the page, while exactly limit rows is a
// complete last page.
func TestHandleListUsers_HasMore(t *testing.T) {
	all := []store.UserResponse{
		{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "admin"},
		{ID: 2, Name: "Bob", Email: "bob@example.com", Role: "driver"},
		{ID: 3, Name: "Carol", Email: "carol@example.com", Role: "driver"},
	}

	tests := []struct {
		name        string
		rows        int
		wantHasMore bool
		wantNames   []string
	}{
		{name: "one row past the limit", rows: 3, wantHasMore: true, wantNames: []string{"Alice", "Bob"}},
		{name: "exactly the limit", rows: 2, wantHasMore: false, wantNames: []string{"Alice", "Bob"}},
		{name: "below the limit", rows: 1, wantHasMore: false, wantNames: []string{"Alice"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &apitest.MockUserPager{Users: all[:tt.rows]}
			handler := HandleListUsers(store)
			req := httptest.NewRequest("GET", "/api/v1/admin/users?limit=2", nil)
			w := httptest.NewRecorder()
			handler(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, int32(3), store.GotFilter.Limit, "store must be called with limit+1")

			var resp userListResponse
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
			assert.Equal(t, tt.wantHasMore, resp.HasMore)
			assert.Equal(t, len(tt.wantNames), resp.Count)
			gotNames := make([]string, 0, len(resp.Users))
			for _, u := range resp.Users {
				gotNames = append(gotNames, u.Name)
			}
			assert.Equal(t, tt.wantNames, gotNames, "the page keeps the first limit rows and drops the detection row")
		})
	}
}

// TestHandleListUsers_PagingParams covers the limit/offset contract on the
// users endpoint: the defaults, the values that reach the store (limit
// widened by the one row that detects has_more), and the boundary pair at
// exactly the maximum and one past it. The shared parsing
// is exercised exhaustively in TestHandleListVehicles_PagingParams; this
// table pins that this endpoint is wired to the same rules.
func TestHandleListUsers_PagingParams(t *testing.T) {
	const limitError = "limit must be between 1 and 200"
	offsetError := fmt.Sprintf("offset must be between 0 and %d", httpx.MaxListOffset)

	tests := []struct {
		name       string
		query      string
		wantStatus int
		wantError  string
		wantLimit  int32
		wantOffset int32
	}{
		{name: "absent params use the defaults", query: "", wantStatus: http.StatusOK, wantLimit: httpx.DefaultListLimit},
		{name: "explicit limit and offset", query: "?limit=10&offset=20", wantStatus: http.StatusOK, wantLimit: 10, wantOffset: 20},
		{name: "limit at the maximum", query: "?limit=200", wantStatus: http.StatusOK, wantLimit: httpx.MaxListLimit},
		{name: "limit one past the maximum", query: "?limit=201", wantStatus: http.StatusBadRequest, wantError: limitError},
		{name: "limit zero", query: "?limit=0", wantStatus: http.StatusBadRequest, wantError: limitError},
		{name: "limit non-numeric", query: "?limit=abc", wantStatus: http.StatusBadRequest, wantError: limitError},
		{name: "offset negative", query: "?offset=-1", wantStatus: http.StatusBadRequest, wantError: offsetError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &apitest.MockUserPager{Users: make([]store.UserResponse, 0)}
			handler := HandleListUsers(store)
			req := httptest.NewRequest("GET", "/api/v1/admin/users"+tt.query, nil)
			w := httptest.NewRecorder()
			handler(w, req)

			require.Equal(t, tt.wantStatus, w.Code)
			if tt.wantStatus != http.StatusOK {
				assert.Equal(t, tt.wantError, apitest.DecodeErrorResponse(t, w))
				return
			}
			assert.Equal(t, tt.wantLimit+1, store.GotFilter.Limit, "limit passed to the store, plus the has_more detection row")
			assert.Equal(t, tt.wantOffset, store.GotFilter.Offset, "offset passed to the store")
		})
	}
}

// TestHandleListUsers_PagesResults verifies limit/offset actually narrow the
// response rather than only being validated.
func TestHandleListUsers_PagesResults(t *testing.T) {
	users := []store.UserResponse{
		{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "admin"},
		{ID: 2, Name: "Bob", Email: "bob@example.com", Role: "driver"},
		{ID: 3, Name: "Carol", Email: "carol@example.com", Role: "driver"},
	}
	handler := HandleListUsers(&apitest.MockUserPager{Users: users})
	req := httptest.NewRequest("GET", "/api/v1/admin/users?limit=2&offset=1", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp userListResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	require.Len(t, resp.Users, 2)
	assert.Equal(t, "Bob", resp.Users[0].Name)
	assert.Equal(t, "Carol", resp.Users[1].Name)
}

func TestHandleListUsers_NoPasswordInResponse(t *testing.T) {
	users := []store.UserResponse{
		{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "admin"},
	}
	handler := HandleListUsers(&apitest.MockUserPager{Users: users})
	req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), "password_hash", "password_hash must never appear in list response")
	assert.NotContains(t, w.Body.String(), "password", "password must never appear in list response")
}

func TestHandleListUsers_DBError(t *testing.T) {
	handler := HandleListUsers(&apitest.MockUserPager{Err: fmt.Errorf("database down")})
	req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", apitest.DecodeErrorResponse(t, w))
}

// --- Get User ---

func TestHandleGetUser_Found(t *testing.T) {
	handler := HandleGetUser(&mockUserGetter{user: newSampleUser()})
	req := httptest.NewRequest("GET", "/api/v1/admin/users/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var result store.UserResponse
	err := json.NewDecoder(w.Body).Decode(&result)
	require.NoError(t, err)
	assert.Equal(t, "Alice", result.Name)
	assert.Equal(t, "alice@example.com", result.Email)
}

func TestHandleGetUser_NoPasswordInResponse(t *testing.T) {
	handler := HandleGetUser(&mockUserGetter{user: newSampleUser()})
	req := httptest.NewRequest("GET", "/api/v1/admin/users/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), "password_hash", "password_hash must never appear in get response")
	assert.NotContains(t, w.Body.String(), "password", "password must never appear in get response")
}

func TestHandleGetUser_NotFound(t *testing.T) {
	handler := HandleGetUser(&mockUserGetter{err: store.ErrUserNotFound})
	req := httptest.NewRequest("GET", "/api/v1/admin/users/999", nil)
	req.SetPathValue("id", "999")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, "user not found", apitest.DecodeErrorResponse(t, w))
}

func TestHandleGetUser_InvalidID(t *testing.T) {
	handler := HandleGetUser(&mockUserGetter{})

	tests := []struct {
		name string
		id   string
	}{
		{"non-numeric", "abc"},
		{"zero", "0"},
		{"negative", "-1"},
		{"empty", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/api/v1/admin/users/"+tc.id, nil)
			req.SetPathValue("id", tc.id)
			w := httptest.NewRecorder()
			handler(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Equal(t, "invalid user id", apitest.DecodeErrorResponse(t, w))
		})
	}
}

func TestHandleGetUser_DBError(t *testing.T) {
	handler := HandleGetUser(&mockUserGetter{err: fmt.Errorf("database down")})
	req := httptest.NewRequest("GET", "/api/v1/admin/users/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", apitest.DecodeErrorResponse(t, w))
}

// --- Create User ---

func TestHandleCreateUser_HappyPath(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{user: newSampleUser()})
	body := `{"name":"Alice","email":"alice@example.com","password":"securepass","role":"admin"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusCreated, w.Code)

	var result store.UserResponse
	err := json.NewDecoder(w.Body).Decode(&result)
	require.NoError(t, err)
	assert.Equal(t, "Alice", result.Name)
	assert.Equal(t, "alice@example.com", result.Email)
	assert.Equal(t, "admin", result.Role)
}

func TestHandleCreateUser_NoPasswordInResponse(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{user: newSampleUser()})
	body := `{"name":"Alice","email":"alice@example.com","password":"securepass","role":"admin"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusCreated, w.Code)

	var raw map[string]any
	err := json.NewDecoder(w.Body).Decode(&raw)
	require.NoError(t, err)
	_, hasPassword := raw["password"]
	_, hasPasswordHash := raw["password_hash"]
	assert.False(t, hasPassword, "password must not be in response")
	assert.False(t, hasPasswordHash, "password_hash must not be in response")
}

func TestHandleCreateUser_TrimsName(t *testing.T) {
	users := &mockUserCreator{user: newSampleUser()}
	body := `{"name":"  Alice ","email":"alice@example.com","password":"securepass","role":"admin"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	HandleCreateUser(users)(w, req)

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.Equal(t, "Alice", users.name)
}

func TestHandleCreateUser_Validation(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{})

	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "missing name",
			body:    `{"email":"a@b.com","password":"securepass","role":"driver"}`,
			wantErr: "name is required",
		},
		{
			name:    "name of only spaces",
			body:    `{"name":"   ","email":"a@b.com","password":"securepass","role":"driver"}`,
			wantErr: "name is required",
		},
		{
			name:    "missing email",
			body:    `{"name":"Alice","password":"securepass","role":"driver"}`,
			wantErr: "email is required",
		},
		{
			name:    "email with a display name",
			body:    `{"name":"Alice","email":"Alice <a@b.com>","password":"securepass","role":"driver"}`,
			wantErr: "email is not valid",
		},
		{
			name:    "missing password",
			body:    `{"name":"Alice","email":"a@b.com","role":"driver"}`,
			wantErr: "password is required",
		},
		{
			name:    "short password",
			body:    `{"name":"Alice","email":"a@b.com","password":"short","role":"driver"}`,
			wantErr: "password must be at least 8 characters",
		},
		{
			name:    "invalid role",
			body:    `{"name":"Alice","email":"a@b.com","password":"securepass","role":"superadmin"}`,
			wantErr: "role must be 'driver', 'admin' or 'viewer'",
		},
		{
			name:    "empty role",
			body:    `{"name":"Alice","email":"a@b.com","password":"securepass","role":""}`,
			wantErr: "role must be 'driver', 'admin' or 'viewer'",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(tc.body)))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Equal(t, tc.wantErr, apitest.DecodeErrorResponse(t, w))
		})
	}
}

func TestHandleCreateUser_DuplicateEmail(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{err: store.ErrDuplicateEmail})
	body := `{"name":"Alice","email":"alice@example.com","password":"securepass","role":"admin"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "email already exists", apitest.DecodeErrorResponse(t, w))
}

func TestHandleCreateUser_WrongContentType(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{})
	body := `{"name":"Alice","email":"a@b.com","password":"securepass","role":"driver"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	assert.Equal(t, "Content-Type must be application/json", apitest.DecodeErrorResponse(t, w))
}

func TestHandleCreateUser_NoContentType(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{})
	body := `{"name":"Alice","email":"a@b.com","password":"securepass","role":"driver"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	assert.Equal(t, "Content-Type must be application/json", apitest.DecodeErrorResponse(t, w))
}

func TestHandleCreateUser_UnknownFieldRejected(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{})
	body := `{"name":"Alice","email":"a@b.com","password":"securepass","role":"driver","extra":"field"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeErrorResponse(t, w), "unknown field")
}

func TestHandleCreateUser_TrailingJSONRejected(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{})
	body := `{"name":"Alice","email":"a@b.com","password":"securepass","role":"driver"}{"extra":true}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeErrorResponse(t, w), "single JSON object")
}

func TestHandleCreateUser_EmptyBody(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{})
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte("")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeErrorResponse(t, w), "invalid JSON")
}

func TestHandleCreateUser_MalformedJSON(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{})
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte("{bad json")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeErrorResponse(t, w), "invalid JSON")
}

func TestHandleCreateUser_DBError(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{err: fmt.Errorf("database down")})
	body := `{"name":"Alice","email":"alice@example.com","password":"securepass","role":"admin"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", apitest.DecodeErrorResponse(t, w))
}

func TestHandleCreateUser_ContentTypeWithCharsetAccepted(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{user: newSampleUser()})
	body := `{"name":"Alice","email":"alice@example.com","password":"securepass","role":"admin"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusCreated, w.Code)
}

func TestHandleCreateUser_BodyTooLarge(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{})
	body := `{"name":"` + strings.Repeat("A", 8<<10) + `","email":"a@b.com","password":"securepass","role":"driver"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Equal(t, "request body too large", apitest.DecodeErrorResponse(t, w))
}

// TestUserHandlers_LongestTextFits: the longest name and email fit in the
// body, even with every character in the longest form JSON has.
func TestUserHandlers_LongestTextFits(t *testing.T) {
	const domain = "@example.com"
	fields := `{"name":"` + strings.Repeat(`\ud83d\ude8c`, httpx.MaxFieldLength) +
		`","email":"` + strings.Repeat(`\ud83d\ude8c`, httpx.MaxFieldLength-len(domain)) + domain +
		`","password":"` + strings.Repeat("p", 72) + `","role":"driver"`

	t.Run("create", func(t *testing.T) {
		creator := &mockUserCreator{user: newSampleUser()}
		req := httptest.NewRequest("POST", "/api/v1/admin/users", strings.NewReader(fields+"}"))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		HandleCreateUser(creator)(w, req)

		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.Equal(t, strings.Repeat("🚌", httpx.MaxFieldLength), creator.name)
	})
	t.Run("update", func(t *testing.T) {
		updater := &apitest.MockUserUpdater{User: newSampleUser(), GetUserResp: &store.UserResponse{ID: 1, Role: "driver", Active: true}}
		w := putUser(t, updater, 1, fields+`,"active":true}`)
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	})
}

// --- Update User ---

func TestHandleUpdateUser_HappyPath(t *testing.T) {
	updated := &store.UserResponse{ID: 1, Name: "Alice Updated", Email: "alice2@example.com", Role: "driver"}
	handler := HandleUpdateUser(&apitest.MockUserUpdater{
		User:        updated,
		GetUserResp: &store.UserResponse{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "driver", Active: true},
	})
	body := `{"name":"Alice Updated","email":"alice2@example.com","role":"driver"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var result store.UserResponse
	err := json.NewDecoder(w.Body).Decode(&result)
	require.NoError(t, err)
	assert.Equal(t, "Alice Updated", result.Name)
	assert.Equal(t, "alice2@example.com", result.Email)
	assert.Equal(t, "driver", result.Role)
}

func TestHandleUpdateUser_NotFound(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{GetUserErr: store.ErrUserNotFound})
	body := `{"name":"Alice","email":"a@b.com","role":"driver"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/999", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "999")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, "user not found", apitest.DecodeErrorResponse(t, w))
}

func TestHandleUpdateUser_DuplicateEmail(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{
		Err:         store.ErrDuplicateEmail,
		GetUserResp: &store.UserResponse{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "driver", Active: true},
	})
	body := `{"name":"Alice","email":"taken@example.com","role":"driver"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "email already exists", apitest.DecodeErrorResponse(t, w))
}

func TestHandleUpdateUser_InvalidRole(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{})
	body := `{"name":"Alice","email":"a@b.com","role":"superadmin"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "role must be 'driver', 'admin' or 'viewer'", apitest.DecodeErrorResponse(t, w))
}

func TestHandleUpdateUser_WrongContentType(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{})
	body := `{"name":"Alice","email":"a@b.com","role":"driver"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "text/plain")
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	assert.Equal(t, "Content-Type must be application/json", apitest.DecodeErrorResponse(t, w))
}

func TestHandleUpdateUser_InvalidID(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{})
	body := `{"name":"Alice","email":"a@b.com","role":"driver"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/abc", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "abc")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "invalid user id", apitest.DecodeErrorResponse(t, w))
}

func TestHandleUpdateUser_MissingName(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{})
	body := `{"email":"a@b.com","role":"driver"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "name is required", apitest.DecodeErrorResponse(t, w))
}

func TestHandleUpdateUser_NameOfOnlySpaces(t *testing.T) {
	users := &apitest.MockUserUpdater{}
	w := putUser(t, users, 1, `{"name":"   ","email":"a@b.com","role":"driver"}`)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "name is required", apitest.DecodeErrorResponse(t, w))
	assert.Zero(t, users.UpdateUserCalls)
}

func TestHandleUpdateUser_TrimsName(t *testing.T) {
	users := &apitest.MockUserUpdater{User: newSampleUser(), GetUserResp: &store.UserResponse{ID: 1, Role: "driver", Active: true}}
	w := putUser(t, users, 1, `{"name":"  Alice ","email":"alice@example.com","role":"driver"}`)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "Alice", users.UpdatedName)
}

func TestHandleUpdateUser_MissingEmail(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{})
	body := `{"name":"Alice","role":"driver"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "email is required", apitest.DecodeErrorResponse(t, w))
}

func TestHandleUpdateUser_InvalidEmail(t *testing.T) {
	store := &apitest.MockUserUpdater{GetUserResp: newSampleUser()}
	rr := putUser(t, store, 1, `{"name":"Alice","email":"alice","role":"driver"}`)

	assert.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Equal(t, "email is not valid", apitest.DecodeErrorResponse(t, rr))
	assert.Empty(t, store.Calls, "nothing may be read or written for an invalid email")
}

func TestValidEmail(t *testing.T) {
	tests := []struct {
		email string
		want  bool
	}{
		{"driver@example.com", true},
		{"first.last+tag@example.co.uk", true},
		{"DRIVER@EXAMPLE.COM", true},
		{"driver@localhost", true},
		{"driver", false},
		{"@example.com", false},
		{"driver@", false},
		{"driver@@example.com", false},
		{"driver@example..com", false},
		{"a@example.com, b@example.com", false},
		{"   ", false},
		// ParseAddress accepts each of these and returns the bare address
		// inside, so only the comparison with the input refuses them.
		{"Driver <driver@example.com>", false},
		{"<driver@example.com>", false},
		{"driver@example.com (comment)", false},
		{" driver@example.com", false},
		{"driver@example.com ", false},
		{"driver@ example.com", false},
		// Nor any Postgres can't hold.
		{"a\x00@example.com", false},
		{"\"a\x00\"@example.com", false},
		{"a\xff@example.com", false},
		{"\"a\xff\"@example.com", false},
	}
	for _, tc := range tests {
		t.Run(tc.email, func(t *testing.T) {
			assert.Equal(t, tc.want, ValidEmail(tc.email))
		})
	}
}

func TestHandleUpdateUser_TrailingJSONRejected(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{})
	body := `{"name":"Alice","email":"a@b.com","role":"driver"}{"extra":true}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeErrorResponse(t, w), "single JSON object")
}

func TestHandleUpdateUser_UnknownFieldRejected(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{})
	body := `{"name":"Alice","email":"a@b.com","role":"driver","sneaky":"field"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, apitest.DecodeErrorResponse(t, w), "unknown field")
}

func TestHandleUpdateUser_DBError(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{
		Err:         errors.New("database down"),
		GetUserResp: &store.UserResponse{ID: 1, Name: "Alice", Email: "a@b.com", Role: "driver", Active: true},
	})
	body := `{"name":"Alice","email":"a@b.com","role":"driver"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", apitest.DecodeErrorResponse(t, w))
}

func TestHandleUpdateUser_BodyTooLarge(t *testing.T) {
	handler := HandleUpdateUser(&apitest.MockUserUpdater{})
	body := `{"name":"` + strings.Repeat("A", 8<<10) + `","email":"a@b.com","role":"driver"}`
	req := httptest.NewRequest("PUT", "/api/v1/admin/users/1", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Equal(t, "request body too large", apitest.DecodeErrorResponse(t, w))
}

func TestHandleUpdateUser_PasswordOptional(t *testing.T) {
	t.Run("blank password leaves the hash alone", func(t *testing.T) {
		store := &apitest.MockUserUpdater{
			User:        &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver"},
			GetUserResp: &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver", Active: true},
		}
		rr := putUser(t, store, 1, `{"name":"N","email":"n@test.com","role":"driver"}`)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Empty(t, store.PasswordUpdates)
	})
	t.Run("new password is applied after the profile update", func(t *testing.T) {
		store := &apitest.MockUserUpdater{
			User:        &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver"},
			GetUserResp: &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver", Active: true},
		}
		rr := putUser(t, store, 1, `{"name":"N","email":"n@test.com","role":"driver","password":"newlongpassword"}`)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Equal(t, "newlongpassword", store.PasswordUpdates[1])
		assert.NotContains(t, rr.Body.String(), "newlongpassword")
		assert.Equal(t, []string{"getUser", "profile", "password"}, store.Calls)
	})
	t.Run("short password is rejected before any write", func(t *testing.T) {
		store := &apitest.MockUserUpdater{User: &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver"}}
		rr := putUser(t, store, 1, `{"name":"N","email":"n@test.com","role":"driver","password":"short"}`)
		require.Equal(t, http.StatusBadRequest, rr.Code)
		assert.Contains(t, rr.Body.String(), "password must be at least 8 characters")
		assert.Empty(t, store.PasswordUpdates)
		assert.Zero(t, store.UpdateUserCalls, "profile must not be updated when the password is rejected")
	})
	t.Run("password over bcrypt's 72-byte limit is rejected before any write", func(t *testing.T) {
		store := &apitest.MockUserUpdater{User: &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver"}}
		body := `{"name":"N","email":"n@test.com","role":"driver","password":"` + strings.Repeat("a", 73) + `"}`
		rr := putUser(t, store, 1, body)
		require.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
		assert.Contains(t, rr.Body.String(), "password must be at most 72 bytes")
		assert.Empty(t, store.Calls, "neither the profile nor the password may be written")
	})
}

// --- Delete User ---

func TestHandleDeleteUser_HappyPath(t *testing.T) {
	handler := HandleDeleteUser(&mockUserDeleter{})
	req := httptest.NewRequest("DELETE", "/api/v1/admin/users/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, w.Body.String(), "204 No Content must have no response body")
}

func TestHandleDeleteUser_NotFound(t *testing.T) {
	handler := HandleDeleteUser(&mockUserDeleter{err: store.ErrUserNotFound})
	req := httptest.NewRequest("DELETE", "/api/v1/admin/users/999", nil)
	req.SetPathValue("id", "999")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, "user not found", apitest.DecodeErrorResponse(t, w))
}

func TestHandleDeleteUser_InvalidID(t *testing.T) {
	handler := HandleDeleteUser(&mockUserDeleter{})
	req := httptest.NewRequest("DELETE", "/api/v1/admin/users/abc", nil)
	req.SetPathValue("id", "abc")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "invalid user id", apitest.DecodeErrorResponse(t, w))
}

func TestHandleDeleteUser_DBError(t *testing.T) {
	handler := HandleDeleteUser(&mockUserDeleter{err: fmt.Errorf("database down")})
	req := httptest.NewRequest("DELETE", "/api/v1/admin/users/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", apitest.DecodeErrorResponse(t, w))
}

func TestHandleDeleteUser_UserHasTrips(t *testing.T) {
	handler := HandleDeleteUser(&mockUserDeleter{err: store.ErrUserHasTrips})
	req := httptest.NewRequest("DELETE", "/api/v1/admin/users/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "cannot delete a user who has trips; deactivate the user instead", apitest.DecodeErrorResponse(t, w))
}

// TestHandleDeleteUser_LastActiveAdmin: the delete is refused as the update
// refuses to deactivate or demote that account, with the same status.
func TestHandleDeleteUser_LastActiveAdmin(t *testing.T) {
	handler := HandleDeleteUser(&mockUserDeleter{err: store.ErrLastActiveAdmin})
	req := httptest.NewRequest("DELETE", "/api/v1/admin/users/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Equal(t, "cannot delete the last active admin", apitest.DecodeErrorResponse(t, w))
}

// TestHandleListUsers_FilterParams covers validation for the search, role
// and activity filters. Every case asserts the filter passed to the store,
// or the exact error message, so a case can't pass for the wrong reason. The
// 255/256 pair is the boundary guard on q's length cap.
func TestHandleListUsers_FilterParams(t *testing.T) {
	qError := fmt.Sprintf("q must be at most %d characters", httpx.MaxFieldLength)
	const roleError = `role must be "", "driver", "admin" or "viewer"`

	tests := []struct {
		name       string
		query      string
		wantStatus int
		wantError  string
		wantQ      string
		wantRole   string
		wantSeen   string
	}{
		{name: "no filters", query: "", wantStatus: http.StatusOK},
		{name: "search term", query: "?q=amina", wantStatus: http.StatusOK, wantQ: "amina"},
		{name: "spaces around the search term", query: "?q=+amina+", wantStatus: http.StatusOK, wantQ: "amina"},
		{name: "empty q does not filter", query: "?q=", wantStatus: http.StatusOK},
		{name: "role driver", query: "?role=driver", wantStatus: http.StatusOK, wantRole: "driver"},
		{name: "role admin", query: "?role=admin", wantStatus: http.StatusOK, wantRole: "admin"},
		{name: "empty role means all roles", query: "?role=", wantStatus: http.StatusOK},
		{name: "unknown role", query: "?role=superuser", wantStatus: http.StatusBadRequest, wantError: roleError},
		{name: "role is case-sensitive", query: "?role=Driver", wantStatus: http.StatusBadRequest, wantError: roleError},
		{name: "both filters", query: "?q=amina&role=driver", wantStatus: http.StatusOK, wantQ: "amina", wantRole: "driver"},
		{name: "sign-in activity", query: "?seen=never", wantStatus: http.StatusOK, wantSeen: model.UserSeenNever},
		{name: "invalid activity", query: "?seen=all", wantStatus: http.StatusBadRequest, wantError: "seen must be never, recent or older"},
		{
			name:       "q at the maximum length",
			query:      "?q=" + strings.Repeat("a", httpx.MaxFieldLength),
			wantStatus: http.StatusOK,
			wantQ:      strings.Repeat("a", httpx.MaxFieldLength),
		},
		{
			name:       "q one past the maximum length",
			query:      "?q=" + strings.Repeat("a", httpx.MaxFieldLength+1),
			wantStatus: http.StatusBadRequest,
			wantError:  qError,
		},
		{
			name:       "q at the maximum length in Devanagari",
			query:      "?q=" + url.QueryEscape(strings.Repeat("ब", httpx.MaxFieldLength)),
			wantStatus: http.StatusOK,
			wantQ:      strings.Repeat("ब", httpx.MaxFieldLength),
		},
		{
			name:       "q one past the maximum length in Devanagari",
			query:      "?q=" + url.QueryEscape(strings.Repeat("ब", httpx.MaxFieldLength+1)),
			wantStatus: http.StatusBadRequest,
			wantError:  qError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &apitest.MockUserPager{}
			handler := HandleListUsers(store)
			req := httptest.NewRequest("GET", "/api/v1/admin/users"+tt.query, nil)
			w := httptest.NewRecorder()
			handler(w, req)

			require.Equal(t, tt.wantStatus, w.Code)
			if tt.wantStatus != http.StatusOK {
				assert.Equal(t, tt.wantError, apitest.DecodeErrorResponse(t, w))
				return
			}
			assert.Equal(t, tt.wantQ, store.GotFilter.Q, "q passed to the store")
			assert.Equal(t, tt.wantRole, store.GotFilter.Role, "role passed to the store")
			assert.Equal(t, tt.wantSeen, store.GotFilter.Seen, "seen passed to the store")
		})
	}
}

// TestHandleListUsers_IncludesInactive pins that the endpoint still lists
// deactivated users, which it has always done — the admin page's active-only
// filter must not leak into the API.
func TestHandleListUsers_IncludesInactive(t *testing.T) {
	store := &apitest.MockUserPager{Users: []store.UserResponse{
		{ID: 1, Name: "Active", Email: "active@example.com", Role: "driver", Active: true},
		{ID: 2, Name: "Retired", Email: "retired@example.com", Role: "driver", Active: false},
	}}

	handler := HandleListUsers(store)
	req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.False(t, store.GotFilter.ActiveOnly, "the API must not narrow to active users only")
	var resp userListResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Len(t, resp.Users, 2)
}

// TestHandleUpdateUser_PasswordResetFailureIs500 makes the failure loud. An
// admin told the reset succeeded, while the stolen token still refreshes, is
// worse off than one told it failed. That the password and the revocation
// land together or not at all is the store's job, tested against Postgres in
// TestStore_SetUserPasswordAndRevokeSessions_RollsBackOnRevokeFailure.
func TestHandleUpdateUser_PasswordResetFailureIs500(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:        newSampleUser(),
		PasswordErr: errors.New("database unavailable"),
		GetUserResp: &store.UserResponse{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "admin", Active: true},
	}
	rr := putUser(t, store, 1, `{"name":"Alice","email":"alice@example.com","role":"admin","password":"new-password"}`)

	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.Equal(t, "internal server error", apitest.DecodeErrorResponse(t, rr))
}

// TestHandleUpdateUser_PasswordResetUnknownUserIs404 covers a user deleted
// between the profile update and the password reset.
func TestHandleUpdateUser_PasswordResetUnknownUserIs404(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:        newSampleUser(),
		PasswordErr: store.ErrUserNotFound,
		GetUserResp: &store.UserResponse{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "admin", Active: true},
	}
	rr := putUser(t, store, 1, `{"name":"Alice","email":"alice@example.com","role":"admin","password":"new-password"}`)

	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.Equal(t, "user not found", apitest.DecodeErrorResponse(t, rr))
}

// --- Update User: active field ---

func TestHandleUpdateUser_ActiveDeactivate(t *testing.T) {
	st := &apitest.MockUserUpdater{
		User:        &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver", Active: true},
		GetUserResp: &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver", Active: true},
	}
	rr := putUser(t, st, 1, `{"name":"N","email":"n@test.com","role":"driver","active":false}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Equal(t, false, st.ActiveUpdates[1])
	var resp store.UserResponse
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&resp))
	assert.False(t, resp.Active)
}

func TestHandleUpdateUser_ActiveReactivate(t *testing.T) {
	st := &apitest.MockUserUpdater{
		User:        &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver", Active: false},
		GetUserResp: &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver", Active: false},
	}
	rr := putUser(t, st, 1, `{"name":"N","email":"n@test.com","role":"driver","active":true}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Equal(t, true, st.ActiveUpdates[1])
	var resp store.UserResponse
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&resp))
	assert.True(t, resp.Active)
}

func TestHandleUpdateUser_ActiveOmittedLeavesUnchanged(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:        &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver", Active: true},
		GetUserResp: &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver", Active: true},
	}
	rr := putUser(t, store, 1, `{"name":"N","email":"n@test.com","role":"driver"}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Nil(t, store.ActiveUpdates, "active must not be toggled when the field is absent")
}

func TestHandleUpdateUser_ActiveErrorIs500(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:        newSampleUser(),
		ActiveErr:   errors.New("db unavailable"),
		GetUserResp: &store.UserResponse{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "driver", Active: true},
	}
	rr := putUser(t, store, 1, `{"name":"Alice","email":"alice@example.com","role":"admin","active":false}`)
	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.Equal(t, "internal server error", apitest.DecodeErrorResponse(t, rr))
}

func TestHandleUpdateUser_ActiveUnknownUserIs404(t *testing.T) {
	st := &apitest.MockUserUpdater{User: newSampleUser(), ActiveErr: store.ErrUserNotFound}
	// GetUserResp must still succeed for the guard check to reach the store call.
	st.GetUserResp = &store.UserResponse{ID: 1, Name: "Alice", Email: "alice@example.com", Role: "driver", Active: true}
	st.CountAdmins = 2
	rr := putUser(t, st, 1, `{"name":"Alice","email":"alice@example.com","role":"admin","active":false}`)
	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.Equal(t, "user not found", apitest.DecodeErrorResponse(t, rr))
}

func TestHandleUpdateUser_ActiveWithPasswordOrdering(t *testing.T) {
	st := &apitest.MockUserUpdater{User: &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver", Active: true}}
	// Guard: target is a driver, so the admin-count branch is skipped.
	st.GetUserResp = &store.UserResponse{ID: 1, Name: "N", Email: "n@test.com", Role: "driver", Active: true}
	rr := putUser(t, st, 1, `{"name":"N","email":"n@test.com","role":"driver","password":"newlongpassword","active":false}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Equal(t, []string{"getUser", "profile", "password", "active"}, st.Calls, "getUser -> profile -> password -> active ordering")
}

// --- Update User: last-admin deactivation guard ---

func TestHandleUpdateUser_DeactivateLastAdminReturns422(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:        &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		GetUserResp: &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		CountAdmins: 1,
	}
	rr := putUser(t, store, 1, `{"name":"Admin","email":"admin@test.com","role":"admin","active":false}`)

	assert.Equal(t, http.StatusUnprocessableEntity, rr.Code)
	assert.Equal(t, "cannot deactivate the last active admin", apitest.DecodeErrorResponse(t, rr))
	assert.Nil(t, store.ActiveUpdates, "SetUserActiveAndRevokeSessions must not be called")
	assert.Zero(t, store.UpdateUserCalls, "UpdateUser must not be called when validation fails")
}

// TestHandleUpdateUser_DemoteLastAdminReturns422 covers the race the old
// code missed: submitting role:"driver" + active:false in one request would
// demote the admin before the deactivation guard ran, so GetUser saw a
// driver and skipped the check. The fix validates against the ORIGINAL
// state, catching demotions that would leave zero active admins. A request
// that does both is reported as a deactivation.
func TestHandleUpdateUser_DemoteLastAdminReturns422(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:        &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		GetUserResp: &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		CountAdmins: 1,
	}
	// Demote to driver AND deactivate in one request
	rr := putUser(t, store, 1, `{"name":"Admin","email":"admin@test.com","role":"driver","active":false}`)

	assert.Equal(t, http.StatusUnprocessableEntity, rr.Code)
	assert.Equal(t, "cannot deactivate the last active admin", apitest.DecodeErrorResponse(t, rr))
	assert.Zero(t, store.UpdateUserCalls, "no writes must happen when validation fails")
}

// TestHandleUpdateUser_DemoteLastAdminWithoutDeactivateReturns422 covers
// role demotion alone (no active:false): changing the sole admin to a driver
// still removes the last active admin.
func TestHandleUpdateUser_DemoteLastAdminWithoutDeactivateReturns422(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:        &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		GetUserResp: &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		CountAdmins: 1,
	}
	// Demote to driver but don't change active — still removes the last admin
	rr := putUser(t, store, 1, `{"name":"Admin","email":"admin@test.com","role":"driver"}`)

	assert.Equal(t, http.StatusUnprocessableEntity, rr.Code)
	assert.Equal(t, "cannot demote the last active admin", apitest.DecodeErrorResponse(t, rr))
	assert.Zero(t, store.UpdateUserCalls, "no writes must happen when validation fails")
}

func TestHandleUpdateUser_DeactivateAdminWithMultipleAdminsAllowed(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:        &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		GetUserResp: &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		CountAdmins: 2,
	}
	rr := putUser(t, store, 1, `{"name":"Admin","email":"admin@test.com","role":"admin","active":false}`)

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	active, ok := store.ActiveUpdates[1]
	require.True(t, ok, "SetUserActiveAndRevokeSessions must be called")
	assert.False(t, active)
}

func TestHandleUpdateUser_DeactivateDriverNotGuarded(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:        &store.UserResponse{ID: 2, Name: "Driver", Email: "driver@test.com", Role: "driver", Active: true},
		GetUserResp: &store.UserResponse{ID: 2, Name: "Driver", Email: "driver@test.com", Role: "driver", Active: true},
		CountAdmins: 1, // only one admin exists, but the target is a driver
	}
	rr := putUser(t, store, 2, `{"name":"Driver","email":"driver@test.com","role":"driver","active":false}`)

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	active, ok := store.ActiveUpdates[2]
	require.True(t, ok, "SetUserActiveAndRevokeSessions must be called")
	assert.False(t, active)
}

func TestHandleUpdateUser_ReactivateNotGuarded(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:        &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: false},
		GetUserResp: &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: false},
	}
	rr := putUser(t, store, 1, `{"name":"Admin","email":"admin@test.com","role":"admin","active":true}`)

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Equal(t, true, store.ActiveUpdates[1])
}

func TestHandleUpdateUser_DeactivateGuardGetUserError(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:       &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		GetUserErr: errors.New("db timeout"),
	}
	rr := putUser(t, store, 1, `{"name":"Admin","email":"admin@test.com","role":"admin","active":false}`)

	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.Equal(t, "internal server error", apitest.DecodeErrorResponse(t, rr))
}

func TestHandleUpdateUser_DeactivateGuardGetUserNotFound(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:       &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		GetUserErr: store.ErrUserNotFound,
	}
	rr := putUser(t, store, 1, `{"name":"Admin","email":"admin@test.com","role":"admin","active":false}`)

	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.Equal(t, "user not found", apitest.DecodeErrorResponse(t, rr))
}

func TestHandleUpdateUser_DeactivateGuardCountError(t *testing.T) {
	store := &apitest.MockUserUpdater{
		User:           &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		GetUserResp:    &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: true},
		CountAdminsErr: errors.New("db timeout"),
	}
	rr := putUser(t, store, 1, `{"name":"Admin","email":"admin@test.com","role":"admin","active":false}`)

	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.Equal(t, "internal server error", apitest.DecodeErrorResponse(t, rr))
}

func TestHandleUpdateUser_DeactivateAlreadyInactiveAdminAllowed(t *testing.T) {
	// An admin who is already inactive is not counted as "active", so
	// deactivating them again must not trigger the guard.
	store := &apitest.MockUserUpdater{
		User:        &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: false},
		GetUserResp: &store.UserResponse{ID: 1, Name: "Admin", Email: "admin@test.com", Role: "admin", Active: false},
		CountAdmins: 1,
	}
	rr := putUser(t, store, 1, `{"name":"Admin","email":"admin@test.com","role":"admin","active":false}`)

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	active, ok := store.ActiveUpdates[1]
	require.True(t, ok, "SetUserActiveAndRevokeSessions must be called")
	assert.False(t, active)
}

func TestHandleCreateUser_TypeMismatchSanitized(t *testing.T) {
	handler := HandleCreateUser(&mockUserCreator{user: newSampleUser()})
	req := httptest.NewRequest("POST", "/api/v1/admin/users", bytes.NewReader([]byte(`{"name":7}`)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Contains(t, resp["error"], `invalid JSON: field "name" has invalid type`)
	assert.NotContains(t, resp["error"], "Go struct field")
}
