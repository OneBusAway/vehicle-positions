package auth

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewJTI_Unique(t *testing.T) {
	seen := make(map[string]struct{}, 100)
	for i := 0; i < 100; i++ {
		jti, err := newJTI()
		require.NoError(t, err)
		require.NotEmpty(t, jti)
		_, dup := seen[jti]
		require.False(t, dup, "newJTI must not repeat")
		seen[jti] = struct{}{}
	}
	assert.Len(t, seen, 100)
}
