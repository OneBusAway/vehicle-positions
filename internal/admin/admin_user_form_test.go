package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUserText_HeldToItsLengthEverywhere: the user forms, the API and the CSV
// import take a name and an email of the same length, counted in characters, so
// what one refuses another does not save.
func TestUserText_HeldToItsLengthEverywhere(t *testing.T) {
	const domain = "@example.com"
	local := httpx.MaxFieldLength - len(domain)
	texts := []struct {
		testName    string
		name, email string
		problem     string
	}{
		{testName: "as long as they may be", name: strings.Repeat("n", httpx.MaxFieldLength), email: strings.Repeat("e", local) + domain},
		{testName: "as long as they may be in Devanagari", name: strings.Repeat("ब", httpx.MaxFieldLength), email: strings.Repeat("ब", local) + domain},
		{testName: "a name too long", name: strings.Repeat("n", httpx.MaxFieldLength+1), email: "new@example.com", problem: "name must be at most 255 characters"},
		{testName: "a name too long in Devanagari", name: strings.Repeat("ब", httpx.MaxFieldLength+1), email: "new@example.com", problem: "name must be at most 255 characters"},
		{testName: "an email too long", name: "New", email: strings.Repeat("e", local+1) + domain, problem: "email must be at most 255 characters"},
	}
	for _, tt := range texts {
		form := url.Values{"name": {tt.name}, "email": {tt.email}, "password": {"password123"}, "role": {model.RoleDriver}}
		post := func(t *testing.T, path string, users *fakeUserStore) *httptest.ResponseRecorder {
			ui := newTestAdminUI(t)
			wireFakeUserStore(ui, users, newFakeAssignmentStore())
			wireFakeVehicleStore(ui, newFakeVehicleStore())
			mux := http.NewServeMux()
			RegisterAdminUI(mux, ui)
			return postAdminForm(t, mux, path, form.Encode())
		}
		oldUser := func() store.UserResponse {
			return store.UserResponse{ID: 1, Name: "Old", Email: "old@example.com", Role: model.RoleDriver, Active: true}
		}

		t.Run("new user form, "+tt.testName, func(t *testing.T) {
			users := newFakeUserStore()
			w := post(t, "/admin/users", users)
			if tt.problem != "" {
				require.Equal(t, http.StatusUnprocessableEntity, w.Code)
				assert.Contains(t, w.Body.String(), tt.problem)
				assert.Empty(t, users.users)
				return
			}
			require.Equal(t, http.StatusSeeOther, w.Code)
			assert.Len(t, users.users, 1)
		})
		t.Run("edit form, "+tt.testName, func(t *testing.T) {
			users := newFakeUserStore(oldUser())
			w := post(t, "/admin/users/1", users)
			if tt.problem != "" {
				require.Equal(t, http.StatusUnprocessableEntity, w.Code)
				assert.Contains(t, w.Body.String(), tt.problem)
				assert.Equal(t, "Old", users.users[1].Name)
				assert.Equal(t, "old@example.com", users.users[1].Email)
				return
			}
			require.Equal(t, http.StatusSeeOther, w.Code)
			assert.Equal(t, tt.name, users.users[1].Name)
			assert.Equal(t, tt.email, users.users[1].Email)
		})
		t.Run("API, "+tt.testName, func(t *testing.T) {
			fields := map[string]string{"name": tt.name, "email": tt.email, "password": "password123", "role": model.RoleDriver}
			body, err := json.Marshal(fields)
			require.NoError(t, err)
			send := func(method, path string, handler http.HandlerFunc) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, path, strings.NewReader(string(body)))
				req.Header.Set("Content-Type", "application/json")
				req.SetPathValue("id", "1")
				w := httptest.NewRecorder()
				handler(w, req)
				return w
			}
			created := send(http.MethodPost, "/api/v1/admin/users", api.HandleCreateUser(newFakeUserStore()))
			old := oldUser()
			updated := send(http.MethodPut, "/api/v1/admin/users/1", api.HandleUpdateUser(&apitest.MockUserUpdater{User: &old, GetUserResp: &old}))
			if tt.problem != "" {
				for _, w := range []*httptest.ResponseRecorder{created, updated} {
					require.Equal(t, http.StatusBadRequest, w.Code)
					assert.Equal(t, tt.problem, apitest.DecodeErrorResponse(t, w))
				}
				return
			}
			assert.Equal(t, http.StatusCreated, created.Code)
			assert.Equal(t, http.StatusOK, updated.Code)
		})
		t.Run("import, "+tt.testName, func(t *testing.T) {
			_, views := driverRows([]importRecord{{Line: 2, Cells: map[string]string{"email": tt.email, "name": tt.name}}})
			require.Len(t, views, 1)
			assert.Equal(t, tt.problem, views[0].Reason)
		})
	}
}
