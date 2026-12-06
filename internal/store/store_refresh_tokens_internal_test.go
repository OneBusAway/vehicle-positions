package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHashRefreshToken covers the value actually written to token_hash: the
// column is looked up by exact match, so a non-deterministic hash would make
// every refresh fail, and a hash that leaked the token would defeat storing
// only a digest.
func TestHashRefreshToken(t *testing.T) {
	token, err := NewRefreshTokenValue()
	require.NoError(t, err)
	require.Len(t, token, 64, "32 random bytes, hex-encoded")

	other, err := NewRefreshTokenValue()
	require.NoError(t, err)
	assert.NotEqual(t, token, other, "tokens must not repeat")

	hash := HashRefreshToken(token)
	assert.Equal(t, hash, HashRefreshToken(token), "hashing must be deterministic, or lookups fail")
	assert.NotEqual(t, token, hash, "the stored value must not be the token itself")
	assert.NotContains(t, hash, token)
	assert.NotEqual(t, hash, HashRefreshToken(other))
}
