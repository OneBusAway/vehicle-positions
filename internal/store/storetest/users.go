package storetest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/require"
)

// UniqueEmail generates a unique test email address to avoid cross-test
// collisions, lower-case as the store keeps it.
func UniqueEmail(t *testing.T) string {
	t.Helper()
	return strings.ToLower(fmt.Sprintf("u-%d-%s@test.com", time.Now().UnixNano(), SanitizeTestName(t.Name())))
}

// SanitizeTestName replaces characters that are invalid in email local-parts.
func SanitizeTestName(name string) string {
	out := make([]rune, 0, len(name))
	for _, r := range name {
		if r == '/' || r == ' ' {
			out = append(out, '-')
			continue
		}
		out = append(out, r)
	}
	return string(out)
}

// CleanupTestUsers removes test users by email prefix to avoid cross-test pollution.
func CleanupTestUsers(t *testing.T, store *store.Store, emails ...string) {
	t.Helper()
	ctx := context.Background()
	for _, email := range emails {
		_, err := store.Pool().Exec(ctx, "DELETE FROM users WHERE lower(email) = lower($1)", email)
		require.NoError(t, err)
	}
}
