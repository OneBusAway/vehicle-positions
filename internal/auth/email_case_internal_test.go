package auth

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Typing an email in another case must not buy a fresh window of attempts,
// now that every case reaches the same account.
func TestLoginRateLimiter_EmailCaseSharesWindow(t *testing.T) {
	l := NewLoginRateLimiter()
	t.Cleanup(l.Stop)
	variants := []string{"ana@x.org", "Ana@x.org", "ANA@x.org", "aNa@X.org", "ana@X.ORG"}
	require.Len(t, variants, loginEmailLimit)
	for i, email := range variants {
		require.True(t, l.Allow(fmt.Sprintf("10.0.0.%d", i), email), email)
	}
	assert.False(t, l.Allow("10.0.1.1", "AnA@x.OrG"), "the sixth attempt in any case is refused")

	l.RecordSuccess("10.0.1.2", "ANA@X.ORG")
	assert.True(t, l.Allow("10.0.1.3", "ana@x.org"), "a success in any case clears the window")
}
