package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoginRateLimiterPerIP(t *testing.T) {
	l := NewLoginRateLimiter()
	defer l.Stop()
	for i := 0; i < 10; i++ {
		assert.True(t, l.Allow("1.2.3.4", fmt.Sprintf("u%d@test.com", i)), "attempt %d", i)
	}
	assert.False(t, l.Allow("1.2.3.4", "another@test.com"), "11th attempt from same IP blocked")
	assert.True(t, l.Allow("5.6.7.8", "fresh@test.com"), "other IP unaffected")
}

func TestLoginRateLimiterPerEmail(t *testing.T) {
	l := NewLoginRateLimiter()
	defer l.Stop()
	for i := 0; i < 5; i++ {
		assert.True(t, l.Allow(fmt.Sprintf("10.0.0.%d", i), "target@test.com"))
	}
	assert.False(t, l.Allow("10.0.0.99", "target@test.com"), "6th attempt on same email blocked across IPs")
}

// TestLoginRateLimiterIPBlockDoesNotGrowEmailMap guards against a
// map-filling DoS: once an IP is blocked, further Allow calls from that IP
// with brand-new emails must not insert into byEmail at all. A single IP
// spraying distinct emails must not be able to grow byEmail toward
// maxTrackedLogins while it is itself blocked.
func TestLoginRateLimiterIPBlockDoesNotGrowEmailMap(t *testing.T) {
	l := NewLoginRateLimiter()
	defer l.Stop()

	ip := "1.2.3.4"
	for i := 0; i < loginIPLimit; i++ {
		assert.True(t, l.Allow(ip, fmt.Sprintf("u%d@test.com", i)), "attempt %d within IP limit", i)
	}

	l.mu.Lock()
	emailCountAtIPLimit := len(l.byEmail)
	l.mu.Unlock()
	assert.Equal(t, loginIPLimit, emailCountAtIPLimit)

	// The IP is now blocked. Further attempts with brand-new emails must be
	// denied without inserting into byEmail.
	for i := loginIPLimit; i < loginIPLimit+20; i++ {
		assert.False(t, l.Allow(ip, fmt.Sprintf("u%d@test.com", i)), "IP-blocked attempt %d", i)
	}

	l.mu.Lock()
	emailCountAfter := len(l.byEmail)
	l.mu.Unlock()
	assert.Equal(t, emailCountAtIPLimit, emailCountAfter, "byEmail must not grow while IP is blocked")

	// One of the emails that was never inserted, tried from a fresh IP,
	// should still get its full per-email attempt budget.
	freshIP := "9.9.9.9"
	neverInserted := fmt.Sprintf("u%d@test.com", loginIPLimit)
	for i := 0; i < loginEmailLimit; i++ {
		assert.True(t, l.Allow(freshIP, neverInserted), "fresh IP + never-inserted email attempt %d", i)
	}
	assert.False(t, l.Allow(freshIP, neverInserted), "email budget exhausted after loginEmailLimit attempts")
}

// TestLoginRateLimiterEmailMapCapacityFailsClosed exercises the real
// maxTrackedLogins constant: once byEmail is at capacity, a brand-new email
// (from an IP that is not itself blocked) must be denied rather than
// silently allowed.
func TestLoginRateLimiterEmailMapCapacityFailsClosed(t *testing.T) {
	l := NewLoginRateLimiter()
	defer l.Stop()

	now := time.Now()
	l.mu.Lock()
	for i := 0; i < maxTrackedLogins; i++ {
		l.byEmail[fmt.Sprintf("filler%d@test.com", i)] = &loginWindowEntry{count: 1, windowStart: now}
	}
	l.mu.Unlock()

	assert.False(t, l.Allow("9.9.9.9", "newcomer@test.com"), "new email denied when byEmail is at capacity")
}

func TestLoginRateLimiterRecordSuccessRefundsIP(t *testing.T) {
	l := NewLoginRateLimiter()
	defer l.Stop()
	ip := "1.2.3.4"
	for i := range 3 * loginIPLimit {
		email := fmt.Sprintf("driver%d@test.com", i)
		require.True(t, l.Allow(ip, email), "attempt %d", i)
		l.RecordSuccess(ip, email)
	}
	for i := range loginIPLimit {
		assert.True(t, l.Allow(ip, fmt.Sprintf("typo%d@test.com", i)), "failure %d", i)
	}
	assert.False(t, l.Allow(ip, "one-too-many@test.com"), "failures alone still exhaust the address")
}

func TestRateLimitKey(t *testing.T) {
	for _, tc := range []struct{ ip, want string }{
		{"203.0.113.7", "203.0.113.7"},
		{"::ffff:203.0.113.7", "203.0.113.7"},
		{"2001:db8:1:2::7", "2001:db8:1:2::/64"},
		{"2001:db8:1:2:ffff:ffff:ffff:ffff", "2001:db8:1:2::/64"},
		{"2001:DB8:1:2:0:0:0:1", "2001:db8:1:2::/64"},
		{"2001:db8:1:3::7", "2001:db8:1:3::/64"},
		{"fe80::1%eth0", "fe80::/64"},
		{"not an address", "not an address"},
		{"", ""},
	} {
		assert.Equal(t, tc.want, rateLimitKey(tc.ip), tc.ip)
	}
}

// TestLoginRateLimiter_OneIPv6BlockCannotFillIt: the limiter fails closed
// when full, so a client that took a fresh key from each address of its /64
// would lock every new address out of signing in. The block counts as one.
func TestLoginRateLimiter_OneIPv6BlockCannotFillIt(t *testing.T) {
	l := NewLoginRateLimiter()
	defer l.Stop()
	for i := range maxTrackedLogins {
		l.Allow(fmt.Sprintf("2001:db8:1:2::%x", i+1), "nobody@test.com")
	}
	assert.True(t, l.Allow("203.0.113.7", "driver@test.com"), "a new address is not refused")

	l.mu.Lock()
	defer l.mu.Unlock()
	assert.Len(t, l.byIP, 2, "the block and the new address")
}

// TestLoginRateLimiter_AnIPv6BlockSharesOneBudget: attempts from different
// addresses of one /64 use one budget, and a success from any of them hands
// its attempt back to it.
func TestLoginRateLimiter_AnIPv6BlockSharesOneBudget(t *testing.T) {
	l := NewLoginRateLimiter()
	defer l.Stop()
	for i := range loginIPLimit {
		require.True(t, l.Allow(fmt.Sprintf("2001:db8:1:2::%x", i+1), fmt.Sprintf("u%d@test.com", i)), "attempt %d", i)
	}
	l.RecordSuccess("2001:db8:1:2::1", "u0@test.com")
	assert.True(t, l.Allow("2001:db8:1:2::abc", "fresh@test.com"), "a success from one address refunded the block")
	assert.False(t, l.Allow("2001:db8:1:2::ff", "another@test.com"), "the block's budget is used up")
	assert.True(t, l.Allow("2001:db8:1:3::1", "another@test.com"), "the next /64 is another client")
}
