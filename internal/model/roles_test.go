package model

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAdminGateAllows(t *testing.T) {
	methods := []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	for _, role := range []string{RoleAdmin, RoleViewer, RoleDriver, RoleRider, ""} {
		for _, method := range methods {
			want := role == RoleAdmin || role == RoleViewer && (method == http.MethodGet || method == http.MethodHead)
			assert.Equal(t, want, AdminGateAllows(role, method), "%q %s", role, method)
		}
	}
}

func TestRoleLists_AreCopies(t *testing.T) {
	staff := StaffRoles()
	staff[0] = RoleRider
	assert.Equal(t, []string{RoleDriver, RoleAdmin, RoleViewer}, StaffRoles())
	assert.False(t, ValidUserRole(RoleRider), "changing a returned list changed who is staff")

	driver := DriverAPIRoles()
	driver[0] = RoleViewer
	assert.Equal(t, []string{RoleDriver, RoleAdmin}, DriverAPIRoles())
}
