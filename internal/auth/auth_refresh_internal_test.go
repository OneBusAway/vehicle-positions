package auth

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateTokenTTLs(t *testing.T) {
	tests := []struct {
		name    string
		ttls    TokenTTLs
		wantErr string
	}{
		{"defaults", TokenTTLs{Access: DefaultAccessTokenTTL, Refresh: DefaultRefreshTokenTTL}, ""},
		// docs/configuration.md tells deployments with app builds that cannot
		// refresh to set ACCESS_TOKEN_TTL=24h; that has to start.
		{"24h access with the default refresh", TokenTTLs{Access: 24 * time.Hour, Refresh: DefaultRefreshTokenTTL}, ""},
		{"zero access TTL", TokenTTLs{Access: 0, Refresh: time.Hour}, "ACCESS_TOKEN_TTL must be positive"},
		{"negative access TTL", TokenTTLs{Access: -time.Minute, Refresh: time.Hour}, "ACCESS_TOKEN_TTL must be positive"},
		{"refresh shorter than access", TokenTTLs{Access: time.Hour, Refresh: time.Minute}, "must be longer than"},
		{"refresh equal to access", TokenTTLs{Access: time.Hour, Refresh: time.Hour}, "must be longer than"},
		{"refresh one nanosecond longer", TokenTTLs{Access: time.Hour, Refresh: time.Hour + 1}, ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateTokenTTLs(tc.ttls)
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}
