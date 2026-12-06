package admintest

import (
	"net/http"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/require"
)

func CookieFor(t *testing.T, role string) *http.Cookie {
	t.Helper()
	tok, err := authtest.GenerateJWT(&model.User{ID: 9, Email: role + "@test.com", Role: role, Active: true}, authtest.TestSecret, auth.SessionLifetime)
	require.NoError(t, err)
	return &http.Cookie{Name: auth.SessionCookieName, Value: tok}
}

const SessionPassword = "password123"
