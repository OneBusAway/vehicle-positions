package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUserIDFromClaims checks the user ID a request's claims give, and the
// status and message each handler answers with when they give none.
func TestUserIDFromClaims(t *testing.T) {
	tests := []struct {
		name   string
		claims any
		want   int64
		status int
		msg    string
	}{
		{name: "a numeric subject", claims: jwt.MapClaims{"sub": "42"}, want: 42},
		{name: "no claims on the context", claims: nil, status: http.StatusInternalServerError, msg: "internal server error"},
		{name: "no subject", claims: jwt.MapClaims{}, status: http.StatusUnauthorized, msg: "invalid token: missing subject"},
		{name: "an empty subject", claims: jwt.MapClaims{"sub": ""}, status: http.StatusUnauthorized, msg: "invalid token: missing subject"},
		{name: "a subject that is not a string", claims: jwt.MapClaims{"sub": 42}, status: http.StatusUnauthorized, msg: "invalid token: missing subject"},
		{name: "a subject that is not a number", claims: jwt.MapClaims{"sub": "ana"}, status: http.StatusUnauthorized, msg: "invalid token: invalid subject"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.claims != nil {
				r = r.WithContext(context.WithValue(r.Context(), claimsKey, tt.claims))
			}

			id, err := userIDFromClaims(r)

			if tt.msg == "" {
				require.Nil(t, err)
				assert.Equal(t, tt.want, id)
				return
			}
			require.NotNil(t, err)
			assert.Zero(t, id)
			assert.Equal(t, tt.status, err.status)
			assert.Equal(t, tt.msg, err.Error())
		})
	}
}
