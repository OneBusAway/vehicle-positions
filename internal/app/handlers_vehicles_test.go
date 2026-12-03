package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockVehicleStore struct {
	vehicles map[string]*store.VehicleResponse
	err      error

	// Recorded by ListVehiclesPage so paging and filter tests can assert
	// what the handler asked the store for.
	gotFilter store.VehicleFilter
}

// pageSlice returns the limit/offset window of s, mirroring SQL LIMIT/OFFSET
// semantics (an offset past the end is an empty page, never nil). Shared by
// the in-memory paging doubles in this package.
func pageSlice[T any](s []T, limit, offset int32) []T {
	if int(offset) >= len(s) {
		return make([]T, 0)
	}
	end := int(offset) + int(limit)
	if end > len(s) {
		end = len(s)
	}
	return append(make([]T, 0, end-int(offset)), s[int(offset):end]...)
}

func newMockVehicleStore() *mockVehicleStore {
	return &mockVehicleStore{vehicles: make(map[string]*store.VehicleResponse)}
}

func (m *mockVehicleStore) ListVehicles(_ context.Context) ([]store.VehicleResponse, error) {
	if m.err != nil {
		return nil, m.err
	}
	result := make([]store.VehicleResponse, 0, len(m.vehicles))
	for _, v := range m.vehicles {
		result = append(result, *v)
	}
	return result, nil
}

// ListVehiclesPage orders by id so pages are deterministic; the real store
// orders by created_at DESC with an id tiebreaker. Only the totality of the
// order matters to the handler. Q and AgencyTag are recorded rather than
// applied — matching them is the store's job, tested against Postgres.
func (m *mockVehicleStore) ListVehiclesPage(_ context.Context, filter store.VehicleFilter) ([]store.VehicleResponse, error) {
	m.gotFilter = filter
	if m.err != nil {
		return nil, m.err
	}
	ids := make([]string, 0, len(m.vehicles))
	for id := range m.vehicles {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	all := make([]store.VehicleResponse, 0, len(ids))
	for _, id := range ids {
		v := m.vehicles[id]
		if !filter.IncludeInactive && !v.Active {
			continue
		}
		all = append(all, *v)
	}
	return pageSlice(all, filter.Limit, filter.Offset), nil
}

// nilVehiclePager answers with a nil slice. The real store never does, but
// the handler must not depend on that to keep "vehicles" from encoding as null.
type nilVehiclePager struct{}

func (nilVehiclePager) ListVehiclesPage(context.Context, store.VehicleFilter) ([]store.VehicleResponse, error) {
	return nil, nil
}

func (m *mockVehicleStore) GetVehicle(_ context.Context, id string) (*store.VehicleResponse, error) {
	if m.err != nil {
		return nil, m.err
	}
	v, ok := m.vehicles[id]
	if !ok {
		return nil, fmt.Errorf("get vehicle: %w", pgx.ErrNoRows)
	}
	return v, nil
}

func (m *mockVehicleStore) UpsertVehicle(_ context.Context, id, label, agencyTag string) (*store.VehicleResponse, error) {
	if m.err != nil {
		return nil, m.err
	}
	now := time.Now()
	if v, exists := m.vehicles[id]; exists {
		v.Label = label
		v.AgencyTag = agencyTag
		v.Active = true
		v.UpdatedAt = now
		return v, nil
	}
	v := &store.VehicleResponse{
		ID:        id,
		Label:     label,
		AgencyTag: agencyTag,
		Active:    true,
		CreatedAt: now,
		UpdatedAt: now,
	}
	m.vehicles[id] = v
	return v, nil
}

func (m *mockVehicleStore) DeactivateVehicle(_ context.Context, id string) error {
	if m.err != nil {
		return m.err
	}
	v, ok := m.vehicles[id]
	if !ok {
		return fmt.Errorf("deactivate vehicle: %w", pgx.ErrNoRows)
	}
	v.Active = false
	return nil
}

func postVehicle(handler http.HandlerFunc, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/v1/admin/vehicles", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func TestHandleListVehicles_WithVehicles(t *testing.T) {
	st := newMockVehicleStore()
	now := time.Now()
	st.vehicles["bus-1"] = &store.VehicleResponse{ID: "bus-1", Label: "Bus 1", Active: true, CreatedAt: now, UpdatedAt: now}
	st.vehicles["bus-2"] = &store.VehicleResponse{ID: "bus-2", Label: "Bus 2", Active: true, CreatedAt: now, UpdatedAt: now}

	handler := handleListVehicles(st)
	req := httptest.NewRequest("GET", "/api/v1/admin/vehicles", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var resp vehicleListResponse
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, 2, resp.Count)
	assert.False(t, resp.HasMore)
	assert.Len(t, resp.Vehicles, 2)
}

// TestHandleListVehicles_EmptyPage pins the whole body of an empty page: the
// three envelope keys and nothing else, with "vehicles" as [] rather than
// null, whether the store hands back an empty slice or a nil one.
func TestHandleListVehicles_EmptyPage(t *testing.T) {
	tests := []struct {
		name  string
		store store.VehiclePager
	}{
		{name: "empty slice from the store", store: newMockVehicleStore()},
		{name: "nil slice from the store", store: nilVehiclePager{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := handleListVehicles(tt.store)
			req := httptest.NewRequest("GET", "/api/v1/admin/vehicles", nil)
			w := httptest.NewRecorder()
			handler(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, `{"count":0,"has_more":false,"vehicles":[]}`, w.Body.String())
		})
	}
}

// TestHandleListVehicles_HasMore pins the truncation signal at its boundary.
// The handler asks the store for one row past limit: getting it back sets
// has_more and the row is trimmed off the page, while exactly limit rows is a
// complete last page.
func TestHandleListVehicles_HasMore(t *testing.T) {
	tests := []struct {
		name        string
		rows        int
		wantHasMore bool
		wantIDs     []string
	}{
		{name: "one row past the limit", rows: 3, wantHasMore: true, wantIDs: []string{"bus-1", "bus-2"}},
		{name: "exactly the limit", rows: 2, wantHasMore: false, wantIDs: []string{"bus-1", "bus-2"}},
		{name: "below the limit", rows: 1, wantHasMore: false, wantIDs: []string{"bus-1"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := newMockVehicleStore()
			now := time.Now()
			for i := 1; i <= tt.rows; i++ {
				id := fmt.Sprintf("bus-%d", i)
				st.vehicles[id] = &store.VehicleResponse{ID: id, Label: id, Active: true, CreatedAt: now, UpdatedAt: now}
			}

			handler := handleListVehicles(st)
			req := httptest.NewRequest("GET", "/api/v1/admin/vehicles?limit=2", nil)
			w := httptest.NewRecorder()
			handler(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, int32(3), st.gotFilter.Limit, "store must be called with limit+1")

			var resp vehicleListResponse
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
			assert.Equal(t, tt.wantHasMore, resp.HasMore)
			assert.Equal(t, len(tt.wantIDs), resp.Count)
			gotIDs := make([]string, 0, len(resp.Vehicles))
			for _, v := range resp.Vehicles {
				gotIDs = append(gotIDs, v.ID)
			}
			assert.Equal(t, tt.wantIDs, gotIDs, "the page keeps the first limit rows and drops the detection row")
		})
	}
}

// TestHandleListVehicles_PagingParams covers the limit/offset contract: the
// defaults applied when the params are absent, the values that reach the
// store (limit widened by the one row that detects has_more), and every
// rejection — including the pair at exactly the maximum and one past it.
// Rejections assert the error message, not just the status, so a case can't
// pass for the wrong reason.
func TestHandleListVehicles_PagingParams(t *testing.T) {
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
		{name: "limit negative", query: "?limit=-1", wantStatus: http.StatusBadRequest, wantError: limitError},
		{name: "limit non-numeric", query: "?limit=abc", wantStatus: http.StatusBadRequest, wantError: limitError},
		{name: "offset zero", query: "?offset=0", wantStatus: http.StatusOK, wantLimit: httpx.DefaultListLimit},
		{name: "offset negative", query: "?offset=-1", wantStatus: http.StatusBadRequest, wantError: offsetError},
		{name: "offset non-numeric", query: "?offset=abc", wantStatus: http.StatusBadRequest, wantError: offsetError},
		{name: "offset at the maximum", query: "?offset=2147483647", wantStatus: http.StatusOK, wantLimit: httpx.DefaultListLimit, wantOffset: httpx.MaxListOffset},
		{name: "offset one past the maximum", query: "?offset=2147483648", wantStatus: http.StatusBadRequest, wantError: offsetError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newMockVehicleStore()
			handler := handleListVehicles(store)
			req := httptest.NewRequest("GET", "/api/v1/admin/vehicles"+tt.query, nil)
			w := httptest.NewRecorder()
			handler(w, req)

			require.Equal(t, tt.wantStatus, w.Code)
			if tt.wantStatus != http.StatusOK {
				assert.Equal(t, tt.wantError, decodeErrorResponse(t, w))
				return
			}
			assert.Equal(t, tt.wantLimit+1, store.gotFilter.Limit, "limit passed to the store, plus the has_more detection row")
			assert.Equal(t, tt.wantOffset, store.gotFilter.Offset, "offset passed to the store")
		})
	}
}

// TestHandleListVehicles_PagesResults verifies limit/offset actually narrow
// the response rather than only being validated.
func TestHandleListVehicles_PagesResults(t *testing.T) {
	st := newMockVehicleStore()
	now := time.Now()
	for _, id := range []string{"bus-1", "bus-2", "bus-3"} {
		st.vehicles[id] = &store.VehicleResponse{ID: id, Label: id, Active: true, CreatedAt: now, UpdatedAt: now}
	}

	handler := handleListVehicles(st)
	req := httptest.NewRequest("GET", "/api/v1/admin/vehicles?limit=2&offset=1", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	var resp vehicleListResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	require.Len(t, resp.Vehicles, 2)
	assert.Equal(t, "bus-2", resp.Vehicles[0].ID)
	assert.Equal(t, "bus-3", resp.Vehicles[1].ID)
}

// TestHandleListVehicles_IncludesInactive pins that the endpoint still lists
// deactivated vehicles, which it has always done — the admin page's
// active-only filter must not leak into the API.
func TestHandleListVehicles_IncludesInactive(t *testing.T) {
	st := newMockVehicleStore()
	now := time.Now()
	st.vehicles["bus-1"] = &store.VehicleResponse{ID: "bus-1", Label: "Bus 1", Active: true, CreatedAt: now, UpdatedAt: now}
	st.vehicles["bus-2"] = &store.VehicleResponse{ID: "bus-2", Label: "Bus 2", Active: false, CreatedAt: now, UpdatedAt: now}

	handler := handleListVehicles(st)
	req := httptest.NewRequest("GET", "/api/v1/admin/vehicles", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.True(t, st.gotFilter.IncludeInactive, "the API must ask for deactivated vehicles too")
	var resp vehicleListResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Len(t, resp.Vehicles, 2)
}

func TestHandleListVehicles_StoreError(t *testing.T) {
	store := newMockVehicleStore()
	store.err = fmt.Errorf("database down")

	handler := handleListVehicles(store)
	req := httptest.NewRequest("GET", "/api/v1/admin/vehicles", nil)
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "failed to list vehicles")
}

func TestHandleGetVehicle_Found(t *testing.T) {
	st := newMockVehicleStore()
	now := time.Now()
	st.vehicles["bus-1"] = &store.VehicleResponse{ID: "bus-1", Label: "Bus 1", AgencyTag: "nairobi", Active: true, CreatedAt: now, UpdatedAt: now}

	handler := handleGetVehicle(st)
	req := httptest.NewRequest("GET", "/api/v1/admin/vehicles/bus-1", nil)
	req.SetPathValue("id", "bus-1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var vehicle store.VehicleResponse
	err := json.NewDecoder(w.Body).Decode(&vehicle)
	require.NoError(t, err)
	assert.Equal(t, "bus-1", vehicle.ID)
	assert.Equal(t, "Bus 1", vehicle.Label)
	assert.Equal(t, "nairobi", vehicle.AgencyTag)
	assert.True(t, vehicle.Active)
}

func TestHandleGetVehicle_NotFound(t *testing.T) {
	store := newMockVehicleStore()

	handler := handleGetVehicle(store)
	req := httptest.NewRequest("GET", "/api/v1/admin/vehicles/unknown", nil)
	req.SetPathValue("id", "unknown")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "vehicle not found")
}

func TestHandleGetVehicle_StoreError(t *testing.T) {
	store := newMockVehicleStore()
	store.err = errors.New("database down")

	handler := handleGetVehicle(store)
	req := httptest.NewRequest("GET", "/api/v1/admin/vehicles/bus-1", nil)
	req.SetPathValue("id", "bus-1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "failed to get vehicle")
}

func TestHandleGetVehicle_InvalidID(t *testing.T) {
	store := newMockVehicleStore()
	handler := handleGetVehicle(store)

	tests := []struct {
		name string
		id   string
		want string
	}{
		{
			name: "id with special characters",
			id:   "bus@1!",
			want: "alphanumeric characters",
		},
		{
			name: "id too long",
			id:   strings.Repeat("a", 51),
			want: "at most 50 characters",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/api/v1/admin/vehicles/test", nil)
			req.SetPathValue("id", tc.id)
			w := httptest.NewRecorder()
			handler(w, req)

			assert.Equal(t, http.StatusBadRequest, w.Code)
			var resp map[string]string
			err := json.NewDecoder(w.Body).Decode(&resp)
			require.NoError(t, err)
			assert.Contains(t, resp["error"], tc.want)
		})
	}
}

func TestHandleUpsertVehicle_CreateNew(t *testing.T) {
	st := newMockVehicleStore()
	handler := handleUpsertVehicle(st)

	body := []byte(`{"id":"bus-1","label":"Bus 1","agency_tag":"nairobi"}`)
	w := postVehicle(handler, body)

	assert.Equal(t, http.StatusOK, w.Code)

	var vehicle store.VehicleResponse
	err := json.NewDecoder(w.Body).Decode(&vehicle)
	require.NoError(t, err)
	assert.Equal(t, "bus-1", vehicle.ID)
	assert.Equal(t, "Bus 1", vehicle.Label)
	assert.Equal(t, "nairobi", vehicle.AgencyTag)
	assert.True(t, vehicle.Active)
}

func TestHandleUpsertVehicle_UpdateExisting(t *testing.T) {
	st := newMockVehicleStore()
	now := time.Now()
	st.vehicles["bus-1"] = &store.VehicleResponse{ID: "bus-1", Label: "Old Label", AgencyTag: "old-tag", Active: true, CreatedAt: now, UpdatedAt: now}

	handler := handleUpsertVehicle(st)
	body := []byte(`{"id":"bus-1","label":"New Label","agency_tag":"new-tag"}`)
	w := postVehicle(handler, body)

	assert.Equal(t, http.StatusOK, w.Code)

	var vehicle store.VehicleResponse
	err := json.NewDecoder(w.Body).Decode(&vehicle)
	require.NoError(t, err)
	assert.Equal(t, "bus-1", vehicle.ID)
	assert.Equal(t, "New Label", vehicle.Label)
	assert.Equal(t, "new-tag", vehicle.AgencyTag)
}

func TestHandleUpsertVehicle_Validation(t *testing.T) {
	store := newMockVehicleStore()

	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "missing id",
			body: `{"label":"Bus 1"}`,
			want: "id is required",
		},
		{
			name: "id too long",
			body: `{"id":"abcdefghijklmnopqrstuvwxyz-abcdefghijklmnopqrstuvwxyz"}`,
			want: "id must be at most 50 characters",
		},
		{
			name: "id with spaces",
			body: `{"id":"bus 1"}`,
			want: "id must contain only alphanumeric characters",
		},
		{
			name: "id with special characters",
			body: `{"id":"bus@1!"}`,
			want: "id must contain only alphanumeric characters",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler := handleUpsertVehicle(store)
			w := postVehicle(handler, []byte(tc.body))

			assert.Equal(t, http.StatusBadRequest, w.Code)
			var resp map[string]string
			err := json.NewDecoder(w.Body).Decode(&resp)
			require.NoError(t, err)
			assert.Contains(t, resp["error"], tc.want)
		})
	}
}

func TestHandleUpsertVehicle_ValidIDBoundary(t *testing.T) {
	store := newMockVehicleStore()
	handler := handleUpsertVehicle(store)

	// Exactly 50 chars — accepted
	id := "abcdefghij-klmnopqrst_uvwxyz-1234567890_abcdefghij"
	require.Len(t, id, 50)

	body, err := json.Marshal(upsertVehicleRequest{ID: id, Label: "Test"})
	require.NoError(t, err)
	w := postVehicle(handler, body)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestHandleUpsertVehicle_IDBoundary51Rejected(t *testing.T) {
	store := newMockVehicleStore()
	handler := handleUpsertVehicle(store)

	// 51 chars — one over the limit
	id := "abcdefghij-klmnopqrst_uvwxyz-1234567890_abcdefghijk"
	require.Len(t, id, 51)

	body, err := json.Marshal(upsertVehicleRequest{ID: id, Label: "Test"})
	require.NoError(t, err)
	w := postVehicle(handler, body)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err = json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "at most 50 characters")
}

func TestHandleUpsertVehicle_InvalidJSON(t *testing.T) {
	store := newMockVehicleStore()
	handler := handleUpsertVehicle(store)

	w := postVehicle(handler, []byte(`{bad json`))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "invalid JSON")
}

func TestHandleUpsertVehicle_UnknownFieldRejected(t *testing.T) {
	store := newMockVehicleStore()
	handler := handleUpsertVehicle(store)

	body := []byte(`{"id":"bus-1","label":"Bus 1","extra":"field"}`)
	w := postVehicle(handler, body)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "unknown field")
}

func TestHandleUpsertVehicle_TrailingDataRejected(t *testing.T) {
	store := newMockVehicleStore()
	handler := handleUpsertVehicle(store)

	body := []byte(`{"id":"bus-1","label":"Bus 1"}{"extra":true}`)
	w := postVehicle(handler, body)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "single JSON object")
}

func TestHandleUpsertVehicle_ContentTypeRequired(t *testing.T) {
	store := newMockVehicleStore()
	handler := handleUpsertVehicle(store)

	req := httptest.NewRequest("POST", "/api/v1/admin/vehicles", bytes.NewReader([]byte(`{"id":"bus-1"}`)))
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusUnsupportedMediaType, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "Content-Type must be application/json")
}

func TestHandleUpsertVehicle_MinimalFields(t *testing.T) {
	st := newMockVehicleStore()
	handler := handleUpsertVehicle(st)

	// Only required field is id
	body := []byte(`{"id":"bus-1"}`)
	w := postVehicle(handler, body)

	assert.Equal(t, http.StatusOK, w.Code)

	var vehicle store.VehicleResponse
	err := json.NewDecoder(w.Body).Decode(&vehicle)
	require.NoError(t, err)
	assert.Equal(t, "bus-1", vehicle.ID)
	assert.Equal(t, "", vehicle.Label)
	assert.Equal(t, "", vehicle.AgencyTag)
	assert.True(t, vehicle.Active)
}

func TestHandleUpsertVehicle_StoreError(t *testing.T) {
	store := newMockVehicleStore()
	store.err = errors.New("database down")

	handler := handleUpsertVehicle(store)
	body := []byte(`{"id":"bus-1"}`)
	w := postVehicle(handler, body)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "failed to save vehicle")
}

// TestHandleUpsertVehicle_LongestTextFits: the longest label and agency tag fit
// in the body, even with every character in the longest form JSON has.
func TestHandleUpsertVehicle_LongestTextFits(t *testing.T) {
	store := newMockVehicleStore()
	escaped := strings.Repeat(`\ud83d\ude8c`, httpx.MaxFieldLength)
	body := `{"id":"` + strings.Repeat("v", model.MaxVehicleIDLength) + `","label":"` + escaped + `","agency_tag":"` + escaped + `"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/vehicles", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handleUpsertVehicle(store)(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	saved, err := store.GetVehicle(context.Background(), strings.Repeat("v", model.MaxVehicleIDLength))
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("🚌", httpx.MaxFieldLength), saved.Label)
	assert.Equal(t, strings.Repeat("🚌", httpx.MaxFieldLength), saved.AgencyTag)
}

func TestHandleUpsertVehicle_BodyTooLarge(t *testing.T) {
	store := newMockVehicleStore()
	handler := handleUpsertVehicle(store)

	largeBody := `{"id":"bus-1","label":"` + strings.Repeat("x", 8<<10) + `"}`
	req := httptest.NewRequest("POST", "/api/v1/admin/vehicles", strings.NewReader(largeBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "request body too large")
}

func TestHandleUpsertVehicle_TypeMismatchSanitized(t *testing.T) {
	store := newMockVehicleStore()
	handler := handleUpsertVehicle(store)

	// Send a number where a string is expected
	body := []byte(`{"id":12345}`)
	w := postVehicle(handler, body)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "invalid type")
	assert.NotContains(t, resp["error"], "upsertVehicleRequest", "error should not expose internal struct name")
}

func TestHandleDeactivateVehicle_HappyPath(t *testing.T) {
	st := newMockVehicleStore()
	now := time.Now()
	st.vehicles["bus-1"] = &store.VehicleResponse{ID: "bus-1", Active: true, CreatedAt: now, UpdatedAt: now}

	handler := handleDeactivateVehicle(st, tracking.NewTracker(5*time.Minute))
	req := httptest.NewRequest("DELETE", "/api/v1/admin/vehicles/bus-1", nil)
	req.SetPathValue("id", "bus-1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.False(t, st.vehicles["bus-1"].Active)
}

func TestHandleDeactivateVehicle_RemovesFromFeed(t *testing.T) {
	st := newMockVehicleStore()
	now := time.Now()
	st.vehicles["bus-1"] = &store.VehicleResponse{ID: "bus-1", Active: true, CreatedAt: now, UpdatedAt: now}
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.Update(&model.LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: now.Unix()})
	tracker.Update(&model.LocationReport{VehicleID: "bus-2", Latitude: 1, Longitude: 2, Timestamp: now.Unix()})

	handler := handleDeactivateVehicle(st, tracker)
	req := httptest.NewRequest("DELETE", "/api/v1/admin/vehicles/bus-1", nil)
	req.SetPathValue("id", "bus-1")
	w := httptest.NewRecorder()
	handler(w, req)

	require.Equal(t, http.StatusNoContent, w.Code)
	active := tracker.ActiveVehicles()
	require.Len(t, active, 1, "a deactivated vehicle must leave the feed immediately")
	assert.Equal(t, "bus-2", active[0].VehicleID)
}

func TestHandleDeactivateVehicle_NotFound(t *testing.T) {
	store := newMockVehicleStore()

	handler := handleDeactivateVehicle(store, tracking.NewTracker(5*time.Minute))
	req := httptest.NewRequest("DELETE", "/api/v1/admin/vehicles/unknown", nil)
	req.SetPathValue("id", "unknown")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "vehicle not found")
}

func TestHandleDeactivateVehicle_StoreError(t *testing.T) {
	store := newMockVehicleStore()
	store.err = errors.New("database down")

	handler := handleDeactivateVehicle(store, tracking.NewTracker(5*time.Minute))
	req := httptest.NewRequest("DELETE", "/api/v1/admin/vehicles/bus-1", nil)
	req.SetPathValue("id", "bus-1")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "failed to deactivate vehicle")
}

func TestHandleDeactivateVehicle_InvalidID(t *testing.T) {
	store := newMockVehicleStore()
	handler := handleDeactivateVehicle(store, tracking.NewTracker(5*time.Minute))

	req := httptest.NewRequest("DELETE", "/api/v1/admin/vehicles/test", nil)
	req.SetPathValue("id", "bus@1!")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Contains(t, resp["error"], "alphanumeric characters")
}

// TestHandleListVehicles_FilterParams is the validation table for the search
// and agency filters. Every case asserts the filter the handler handed the
// store, or the exact error message, so a case can't pass for the wrong
// reason. The 255/256 pair is the boundary guard on q's length cap.
func TestHandleListVehicles_FilterParams(t *testing.T) {
	qError := fmt.Sprintf("q must be at most %d characters", httpx.MaxFieldLength)

	tests := []struct {
		name       string
		query      string
		wantStatus int
		wantError  string
		wantQ      string
		wantAgency string
	}{
		{name: "no filters", query: "", wantStatus: http.StatusOK},
		{name: "search term", query: "?q=bus-10", wantStatus: http.StatusOK, wantQ: "bus-10"},
		{name: "agency tag", query: "?agency_tag=nairobi", wantStatus: http.StatusOK, wantAgency: "nairobi"},
		{name: "both filters", query: "?q=bus&agency_tag=nairobi", wantStatus: http.StatusOK, wantQ: "bus", wantAgency: "nairobi"},
		{name: "empty q does not filter", query: "?q=", wantStatus: http.StatusOK},
		{name: "wildcards reach the store verbatim", query: "?q=%25", wantStatus: http.StatusOK, wantQ: "%"},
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
			store := newMockVehicleStore()
			handler := handleListVehicles(store)
			req := httptest.NewRequest("GET", "/api/v1/admin/vehicles"+tt.query, nil)
			w := httptest.NewRecorder()
			handler(w, req)

			require.Equal(t, tt.wantStatus, w.Code)
			if tt.wantStatus != http.StatusOK {
				assert.Equal(t, tt.wantError, decodeErrorResponse(t, w))
				return
			}
			assert.Equal(t, tt.wantQ, store.gotFilter.Q, "q passed to the store")
			assert.Equal(t, tt.wantAgency, store.gotFilter.AgencyTag, "agency_tag passed to the store")
		})
	}
}
