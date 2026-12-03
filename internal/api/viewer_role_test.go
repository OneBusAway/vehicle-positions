package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
)

// TestUserHandlers_AcceptViewer: the admin API creates a viewer, makes an
// account one, and lists viewers alone.
func TestUserHandlers_AcceptViewer(t *testing.T) {
	created := newSampleUser()
	created.Role = model.RoleViewer
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/users",
		bytes.NewReader([]byte(`{"name":"Vic","email":"vic@example.com","password":"securepass","role":"viewer"}`)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	HandleCreateUser(&mockUserCreator{user: created})(w, req)
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	updater := &apitest.MockUserUpdater{User: created, GetUserResp: &store.UserResponse{ID: 1, Role: model.RoleDriver, Active: true}}
	w = putUser(t, updater, 1, `{"name":"Vic","email":"vic@example.com","role":"viewer"}`)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, updater.UpdateUserCalls)

	pager := &apitest.MockUserPager{}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?role=viewer", nil)
	w = httptest.NewRecorder()
	HandleListUsers(pager)(w, req)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, model.RoleViewer, pager.GotFilter.Role)
}

// TestUserHandlers_LastAdminCannotBecomeAViewer: a viewer is not an admin, so
// the last active admin cannot be made one, through the API or the form.
func TestUserHandlers_LastAdminCannotBecomeAViewer(t *testing.T) {
	updater := &apitest.MockUserUpdater{User: newSampleUser(), GetUserResp: &store.UserResponse{ID: 1, Role: model.RoleAdmin, Active: true}, CountAdmins: 1}
	w := putUser(t, updater, 1, `{"name":"Alice","email":"alice@example.com","role":"viewer"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Equal(t, "cannot demote the last active admin", apitest.DecodeErrorResponse(t, w))
	assert.Zero(t, updater.UpdateUserCalls)
}
