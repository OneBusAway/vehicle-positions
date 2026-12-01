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
