package store

import (
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHashAPIKey(t *testing.T) {
	// Published SHA-256 vectors: the hash must stay interoperable with any
	// key hashed by an earlier release.
	assert.Equal(t, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", HashAPIKey("abc"))
	assert.Equal(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", HashAPIKey(""))
	assert.Equal(t, HashAPIKey("repeat-me"), HashAPIKey("repeat-me"), "hashing must be deterministic")
	assert.NotEqual(t, HashAPIKey("key-a"), HashAPIKey("key-b"))
}

func TestGenerateAPIKey(t *testing.T) {
	first, err := GenerateAPIKey()
	require.NoError(t, err)
	second, err := GenerateAPIKey()
	require.NoError(t, err)

	assert.Len(t, first, 64, "32 random bytes hex-encoded")
	raw, err := hex.DecodeString(first)
	require.NoError(t, err)
	assert.Len(t, raw, 32)
	assert.NotEqual(t, first, second, "keys must not repeat")
}
