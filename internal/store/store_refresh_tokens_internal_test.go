package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHashOpaqueTokenRoundTrip covers the value actually written to token_hash:
// the column is looked up by exact match, so a non-deterministic hash would
// make every refresh fail, and a hash that leaked the token would defeat storing
// only a digest.
func TestHashOpaqueTokenRoundTrip(t *testing.T) {
	token, err := NewOpaqueToken()
	require.NoError(t, err)
	require.Len(t, token, 64, "32 random bytes, hex-encoded")

	other, err := NewOpaqueToken()
	require.NoError(t, err)
	assert.NotEqual(t, token, other, "tokens must not repeat")

	hash := HashOpaqueToken(token)
	assert.Equal(t, hash, HashOpaqueToken(token), "hashing must be deterministic, or lookups fail")
	assert.NotEqual(t, token, hash, "the stored value must not be the token itself")
	assert.NotContains(t, hash, token)
	assert.NotEqual(t, hash, HashOpaqueToken(other))
}
