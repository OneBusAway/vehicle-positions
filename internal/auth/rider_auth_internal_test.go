package auth

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestRegistrationRateLimiter(t *testing.T) {
	l := NewRegistrationRateLimiter()
	defer l.Stop()
	for i := 0; i < registrationIPLimit; i++ {
		assert.True(t, l.Allow("1.2.3.4"), "attempt %d", i)
	}
	assert.False(t, l.Allow("1.2.3.4"))
	assert.True(t, l.Allow("5.6.7.8"), "other IPs unaffected")
}

// TestRegistrationRateLimiter_CountsAnIPv6Block: a rider registering from
// each address of one /64 gets the one address's budget.
func TestRegistrationRateLimiter_CountsAnIPv6Block(t *testing.T) {
	l := NewRegistrationRateLimiter()
	defer l.Stop()
	allowed := 0
	for i := range 100 {
		if l.Allow(fmt.Sprintf("2001:db8:1:2::%x", i+1)) {
			allowed++
		}
	}
	assert.Equal(t, l.limit, allowed)
}

func TestNewKeyedRateLimiter_Burst(t *testing.T) {
	l := NewKeyedRateLimiter(2*time.Second, 2, true)
	defer l.Stop()
	assert.True(t, l.Allow("k"))
	assert.True(t, l.Allow("k"))
	assert.False(t, l.Allow("k"))
	assert.True(t, l.Allow("other"))
}

func TestNewKeyedRateLimiter_FailsClosedAtCapacityWhenAsked(t *testing.T) {
	open := NewKeyedRateLimiter(time.Hour, 1, false)
	defer open.Stop()
	closed := NewKeyedRateLimiter(time.Hour, 1, true)
	defer closed.Stop()
	for i := 0; i < maxTrackedRates; i++ {
		key := strconv.Itoa(i)
		open.Allow(key)
		closed.Allow(key)
	}
	assert.True(t, open.Allow("one-more"), "the driver limiter lets an untracked vehicle through")
	assert.False(t, closed.Allow("one-more"), "the rider limiter refuses a key it cannot track")
}
