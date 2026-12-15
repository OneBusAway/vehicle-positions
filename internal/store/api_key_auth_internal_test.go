package store

import (
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHashOpaqueToken(t *testing.T) {
	// Published SHA-256 vectors: the hash must stay interoperable with any
	// key hashed by an earlier release.
	assert.Equal(t, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", HashOpaqueToken("abc"))
	assert.Equal(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", HashOpaqueToken(""))
	assert.Equal(t, HashOpaqueToken("repeat-me"), HashOpaqueToken("repeat-me"), "hashing must be deterministic")
	assert.NotEqual(t, HashOpaqueToken("key-a"), HashOpaqueToken("key-b"))
}

func TestNewOpaqueToken(t *testing.T) {
	first, err := NewOpaqueToken()
	require.NoError(t, err)
	second, err := NewOpaqueToken()
	require.NoError(t, err)

	assert.Len(t, first, 64, "32 random bytes hex-encoded")
	raw, err := hex.DecodeString(first)
	require.NoError(t, err)
	assert.Len(t, raw, 32)
	assert.NotEqual(t, first, second, "keys must not repeat")
}
