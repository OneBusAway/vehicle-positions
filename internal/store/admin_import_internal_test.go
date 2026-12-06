package store

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func TestHashPasswords(t *testing.T) {
	hashes, err := hashPasswords(context.Background(), map[int]string{0: "abcd-efgh-jkmn", 3: "pqrs-tuvw-xyz2"})
	require.NoError(t, err)
	require.Len(t, hashes, 2)
	require.NoError(t, bcrypt.CompareHashAndPassword(hashes[3], []byte("pqrs-tuvw-xyz2")))
	cost, err := bcrypt.Cost(hashes[0])
	require.NoError(t, err)
	assert.Equal(t, BcryptCost, cost)

	_, err = hashPasswords(context.Background(), map[int]string{0: strings.Repeat("x", 73)})
	assert.ErrorIs(t, err, bcrypt.ErrPasswordTooLong)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = hashPasswords(ctx, map[int]string{0: "abcd-efgh-jkmn"})
	assert.ErrorIs(t, err, context.Canceled)
}
