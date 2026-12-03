package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAPIKeyManager is the admin CRUD surface, recording what the handlers
// persist so tests can assert on the stored row rather than the response only.
type fakeAPIKeyManager struct {
	keys          []model.APIKey
	createErr     error
	listErr       error
	countErr      error
	deactivateErr error
	deactivated   []int64
}

func (f *fakeAPIKeyManager) CreateAPIKey(_ context.Context, name, keyHash string) (*model.APIKey, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	key := model.APIKey{
		ID:        int64(len(f.keys) + 1),
		Name:      name,
		KeyHash:   keyHash,
		Active:    true,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	f.keys = append(f.keys, key)
	return &key, nil
}

// ListAPIKeysPage pages over keys in the order they are held, which the tests
// treat as newest first, the order the real query returns.
func (f *fakeAPIKeyManager) ListAPIKeysPage(_ context.Context, limit, offset int) ([]model.APIKey, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	start := min(offset, len(f.keys))
	end := min(start+limit, len(f.keys))
	keys := make([]model.APIKey, 0, end-start)
	return append(keys, f.keys[start:end]...), nil
}

func (f *fakeAPIKeyManager) CountActiveAPIKeys(_ context.Context) (int, error) {
	if f.countErr != nil {
		return 0, f.countErr
	}
	active := 0
	for _, k := range f.keys {
		if k.Active {
			active++
		}
	}
	return active, nil
}

func (f *fakeAPIKeyManager) DeactivateAPIKey(_ context.Context, id int64) error {
	if f.deactivateErr != nil {
		return f.deactivateErr
	}
	f.deactivated = append(f.deactivated, id)
	return nil
}

// createAPIKeyRequestWith posts a raw body to handleCreateAPIKey under the
// given Content-Type.
func createAPIKeyRequestWith(store store.APIKeyManager, contentType, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/api-keys", strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	handleCreateAPIKey(store)(w, req)
	return w
}

func TestHandleCreateAPIKey_Validation(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
		wantStatus  int
		wantError   string
	}{
		{
			name:        "name at the length limit",
			contentType: "application/json",
			body:        `{"name":"` + strings.Repeat("a", httpx.MaxFieldLength) + `"}`,
			wantStatus:  http.StatusCreated,
		},
		{
			name:        "name past the length limit",
			contentType: "application/json",
			body:        `{"name":"` + strings.Repeat("a", httpx.MaxFieldLength+1) + `"}`,
			wantStatus:  http.StatusBadRequest,
			wantError:   "name must be at most 255 characters",
		},
		{
			name:        "name at the length limit in Devanagari",
			contentType: "application/json",
			body:        `{"name":"` + strings.Repeat("ब", httpx.MaxFieldLength) + `"}`,
			wantStatus:  http.StatusCreated,
		},
		{
			name:        "name past the length limit in Devanagari",
			contentType: "application/json",
			body:        `{"name":"` + strings.Repeat("ब", httpx.MaxFieldLength+1) + `"}`,
			wantStatus:  http.StatusBadRequest,
			wantError:   "name must be at most 255 characters",
		},
		{
			name:        "name at the length limit in escaped characters",
			contentType: "application/json",
			body:        `{"name":"` + strings.Repeat(`\ud83d\ude8c`, httpx.MaxFieldLength) + `"}`,
			wantStatus:  http.StatusCreated,
		},
		{
			name:        "empty name",
			contentType: "application/json",
			body:        `{"name":""}`,
			wantStatus:  http.StatusBadRequest,
			wantError:   "name is required",
		},
		{
			name:        "missing content type",
			contentType: "",
			body:        `{"name":"feed"}`,
			wantStatus:  http.StatusUnsupportedMediaType,
			wantError:   "Content-Type must be application/json",
		},
		{
			name:        "non-JSON content type",
			contentType: "text/plain",
			body:        `{"name":"feed"}`,
			wantStatus:  http.StatusUnsupportedMediaType,
			wantError:   "Content-Type must be application/json",
		},
		{
			name:        "unknown field",
			contentType: "application/json",
			body:        `{"name":"feed","active":true}`,
			wantStatus:  http.StatusBadRequest,
			wantError:   "unknown field",
		},
		{
			name:        "trailing data",
			contentType: "application/json",
			body:        `{"name":"feed"}{"name":"second"}`,
			wantStatus:  http.StatusBadRequest,
			wantError:   "no trailing data",
		},
		{
			name:        "empty body",
			contentType: "application/json",
			body:        ``,
			wantStatus:  http.StatusBadRequest,
			wantError:   "invalid JSON",
		},
		{
			name:        "malformed JSON",
			contentType: "application/json",
			body:        `{"name":`,
			wantStatus:  http.StatusBadRequest,
			wantError:   "invalid JSON",
		},
		{
			name:        "wrong field type",
			contentType: "application/json",
			body:        `{"name":42}`,
			wantStatus:  http.StatusBadRequest,
			wantError:   `field "name" has invalid type`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := createAPIKeyRequestWith(&fakeAPIKeyManager{}, tc.contentType, tc.body)

			require.Equal(t, tc.wantStatus, w.Code)
			if tc.wantError != "" {
				assert.Contains(t, decodeError(t, w), tc.wantError)
			}
		})
	}
}

// TestHandleCreateAPIKey_ReturnsRawKeyOnce checks the one moment the raw key
// is visible: the 201 body carries it, and only its hash is persisted.
func TestHandleCreateAPIKey_ReturnsRawKeyOnce(t *testing.T) {
	st := &fakeAPIKeyManager{}

	w := createAPIKeyRequestWith(st, "application/json", `{"name":"transit-app"}`)
	require.Equal(t, http.StatusCreated, w.Code)

	var resp createAPIKeyResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))

	assert.Len(t, resp.Key, 64, "the response carries a freshly generated raw key")
	assert.Equal(t, "transit-app", resp.Name)
	assert.True(t, resp.Active)
	assert.Nil(t, resp.LastUsedAt, "a new key has never been used")

	require.Len(t, st.keys, 1)
	assert.Equal(t, store.HashAPIKey(resp.Key), st.keys[0].KeyHash, "only the hash is stored")
	assert.NotContains(t, st.keys[0].KeyHash, resp.Key)
}

func TestHandleCreateAPIKey_StoreError(t *testing.T) {
	w := createAPIKeyRequestWith(&fakeAPIKeyManager{createErr: errors.New("insert failed")}, "application/json", `{"name":"feed"}`)

	require.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", decodeError(t, w))
}

func TestHandleCreateAPIKey_OversizedBodyRejected(t *testing.T) {
	w := createAPIKeyRequestWith(&fakeAPIKeyManager{}, "application/json", `{"name":"`+strings.Repeat("a", 4<<10)+`"}`)

	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Equal(t, "request body too large", decodeError(t, w))
}

func listAPIKeys(store store.APIKeyManager) *httptest.ResponseRecorder {
	return listAPIKeysAt(store, "/api/v1/admin/api-keys")
}

func listAPIKeysAt(store store.APIKeyManager, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	handleListAPIKeys(store)(w, req)
	return w
}

// TestHandleListAPIKeys_NeverLeaksHash is the counterpart to the `json:"-"`
// tag on APIKey.KeyHash: the listing must expose metadata only.
func TestHandleListAPIKeys_NeverLeaksHash(t *testing.T) {
	const hash = "df1a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8"
	lastUsed := time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	store := &fakeAPIKeyManager{keys: []model.APIKey{
		{ID: 1, Name: "transit-app", KeyHash: hash, Active: true, LastUsedAt: &lastUsed},
		{ID: 2, Name: "revoked", KeyHash: hash + "00", Active: false},
	}}

	w := listAPIKeys(store)
	require.Equal(t, http.StatusOK, w.Code)

	body := w.Body.String()
	assert.NotContains(t, body, "key_hash")
	assert.NotContains(t, body, hash)

	keys := decodeAPIKeyList(t, w).APIKeys
	require.Len(t, keys, 2)
	assert.Equal(t, "transit-app", keys[0].Name)
	assert.Equal(t, lastUsed, keys[0].LastUsedAt.UTC())
	assert.False(t, keys[1].Active)
	assert.Nil(t, keys[1].LastUsedAt, "a key that was never used serializes as null")
}

func TestHandleListAPIKeys_EmptyReturnsArray(t *testing.T) {
	w := listAPIKeys(&fakeAPIKeyManager{})

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"count":0,"has_more":false,"api_keys":[]}`, w.Body.String(), "an empty list must not serialize as null")
}

func TestHandleListAPIKeys_StoreError(t *testing.T) {
	w := listAPIKeys(&fakeAPIKeyManager{listErr: errors.New("query failed")})

	require.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", decodeError(t, w))
}

func deactivateAPIKey(store store.APIKeyManager, id string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/api-keys/"+id, nil)
	req.SetPathValue("id", id)
	w := httptest.NewRecorder()
	handleDeactivateAPIKey(store)(w, req)
	return w
}

func TestHandleDeactivateAPIKey_Success(t *testing.T) {
	store := &fakeAPIKeyManager{}

	w := deactivateAPIKey(store, "3")

	require.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, w.Body.String())
	assert.Equal(t, []int64{3}, store.deactivated)
}

func TestHandleDeactivateAPIKey_NotFound(t *testing.T) {
	w := deactivateAPIKey(&fakeAPIKeyManager{deactivateErr: store.ErrAPIKeyNotFound}, "404")

	require.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, "api key not found", decodeError(t, w))
}

func TestHandleDeactivateAPIKey_StoreError(t *testing.T) {
	w := deactivateAPIKey(&fakeAPIKeyManager{deactivateErr: errors.New("update failed")}, "1")

	require.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", decodeError(t, w))
}

func TestHandleDeactivateAPIKey_InvalidID(t *testing.T) {
	for _, id := range []string{"abc", "0", "-1", ""} {
		t.Run("id="+id, func(t *testing.T) {
			store := &fakeAPIKeyManager{}

			w := deactivateAPIKey(store, id)

			require.Equal(t, http.StatusBadRequest, w.Code)
			assert.Equal(t, "invalid api key id", decodeError(t, w))
			assert.Empty(t, store.deactivated, "a rejected id must never reach the store")
		})
	}
}

// decodeAPIKeyList decodes a 200 from the list endpoint.
func decodeAPIKeyList(t *testing.T, w *httptest.ResponseRecorder) apiKeyListResponse {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var page apiKeyListResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	return page
}

// TestHandleListAPIKeys_Paginates walks three keys two at a time: limit and
// offset choose the slice, and has_more says whether a key is left after it.
func TestHandleListAPIKeys_Paginates(t *testing.T) {
	store := &fakeAPIKeyManager{keys: []model.APIKey{
		{ID: 3, Name: "newest", Active: true},
		{ID: 2, Name: "middle", Active: true},
		{ID: 1, Name: "oldest", Active: true},
	}}
	names := func(page apiKeyListResponse) []string {
		out := make([]string, 0, len(page.APIKeys))
		for _, k := range page.APIKeys {
			out = append(out, k.Name)
		}
		return out
	}

	first := decodeAPIKeyList(t, listAPIKeysAt(store, "/api/v1/admin/api-keys?limit=2"))
	assert.Equal(t, []string{"newest", "middle"}, names(first))
	assert.Equal(t, 2, first.Count)
	assert.True(t, first.HasMore, "a key is left after the first two")

	last := decodeAPIKeyList(t, listAPIKeysAt(store, "/api/v1/admin/api-keys?limit=2&offset=2"))
	assert.Equal(t, []string{"oldest"}, names(last))
	assert.Equal(t, 1, last.Count)
	assert.False(t, last.HasMore)

	exact := decodeAPIKeyList(t, listAPIKeysAt(store, "/api/v1/admin/api-keys?limit=3"))
	assert.Equal(t, 3, exact.Count)
	assert.False(t, exact.HasMore, "a page that fits exactly has nothing more")
}

func TestHandleListAPIKeys_DefaultLimit(t *testing.T) {
	store := &fakeAPIKeyManager{keys: seedAPIKeys(httpx.DefaultListLimit + 1)}

	page := decodeAPIKeyList(t, listAPIKeys(store))

	assert.Equal(t, httpx.DefaultListLimit, page.Count)
	assert.True(t, page.HasMore)
}

func TestHandleListAPIKeys_BadPageParams(t *testing.T) {
	for _, target := range []string{
		"/api/v1/admin/api-keys?limit=0",
		fmt.Sprintf("/api/v1/admin/api-keys?limit=%d", httpx.MaxListLimit+1),
		"/api/v1/admin/api-keys?offset=-1",
		"/api/v1/admin/api-keys?limit=ten",
	} {
		w := listAPIKeysAt(&fakeAPIKeyManager{}, target)
		assert.Equal(t, http.StatusBadRequest, w.Code, target)
	}
}

// TestHandleListAPIKeys_ReachesEveryKey asks the real store for the oldest of
// 1001 keys, past the 1000 rows the endpoint used to stop at.
func TestHandleListAPIKeys_ReachesEveryKey(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearAPIKeys(t, store)
	t.Cleanup(func() { storetest.ClearAPIKeys(t, store) })

	// 1001 keys, one a minute apart, "Consumer 0001" the oldest.
	_, err := store.Pool().Exec(context.Background(), `
		INSERT INTO api_keys (name, key_hash, created_at, updated_at)
		SELECT 'Consumer ' || lpad(g::text, 4, '0'), md5(g::text) || md5('x' || g::text),
		       NOW() - (1002 - g) * INTERVAL '1 minute', NOW() - (1002 - g) * INTERVAL '1 minute'
		FROM generate_series(1, 1001) AS g`)
	require.NoError(t, err)

	beforeLast := decodeAPIKeyList(t, listAPIKeysAt(store, "/api/v1/admin/api-keys?limit=200&offset=800"))
	require.Equal(t, 200, beforeLast.Count)
	assert.Equal(t, "Consumer 0002", beforeLast.APIKeys[199].Name)
	assert.True(t, beforeLast.HasMore, "the oldest key is still to come")

	last := decodeAPIKeyList(t, listAPIKeysAt(store, "/api/v1/admin/api-keys?limit=200&offset=1000"))
	require.Equal(t, 1, last.Count)
	assert.Equal(t, "Consumer 0001", last.APIKeys[0].Name)
	assert.False(t, last.HasMore)
}
