package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgencyRoute_Wiring drives the production mux: the route takes a driver or
// admin token, refuses a viewer's and a rider's, and serves the URL newMux was
// given, or null, never leaving the field out.
func TestAgencyRoute_Wiring(t *testing.T) {
	token := func(role string) string {
		signed, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "x@test.com", Role: role}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
		require.NoError(t, err)
		return "Bearer " + signed
	}
	riderToken, err := auth.GenerateRiderJWT("rider-1", authtest.TestSecret, time.Hour)
	require.NoError(t, err)
	policyURL := apitest.TestPolicyURL
	ask := func(config *api.DriverAppConfig, auth string) *httptest.ResponseRecorder {
		mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, config, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/agency", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	set := &api.DriverAppConfig{PrivacyPolicyURL: &policyURL}
	const served = `{"privacy_policy_url":"` + apitest.TestPolicyURL + `"}`

	tests := []struct {
		name   string
		config *api.DriverAppConfig
		auth   string
		code   int
		body   string
	}{
		{"no token", set, "", http.StatusUnauthorized, `{"error":"missing or invalid authorization header"}`},
		{"a rider", set, "Bearer " + riderToken, http.StatusForbidden, `{"error":"forbidden"}`},
		{"a viewer", set, token(model.RoleViewer), http.StatusForbidden, `{"error":"forbidden"}`},
		{"a driver", set, token(model.RoleDriver), http.StatusOK, served},
		{"an admin", set, token(model.RoleAdmin), http.StatusOK, served},
		{"none set", &api.DriverAppConfig{}, token(model.RoleDriver), http.StatusOK, `{"privacy_policy_url":null}`},
		{"no config", nil, token(model.RoleDriver), http.StatusOK, `{"privacy_policy_url":null}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := ask(tt.config, tt.auth)
			assert.Equal(t, tt.code, w.Code)
			assert.JSONEq(t, tt.body, w.Body.String())
		})
	}
}
