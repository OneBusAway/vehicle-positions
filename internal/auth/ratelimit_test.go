package auth

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"golang.org/x/time/rate"
)

// TestVehicleRateLimiter_ToleratesJitter replays the gaps a client reporting
// every 5 s by its own clock produces once network delay is added: one gap
// short, the next long by the same amount. None may be refused.
func TestVehicleRateLimiter_ToleratesJitter(t *testing.T) {
	// The same bucket NewVehicleRateLimiter gives each driver, driven by
	// explicit times so the test needs no sleeps.
	limiter := rate.NewLimiter(rate.Every(rateInterval), rateBurst)
	at := time.Now()
	for i, gap := range []time.Duration{0, 4500 * time.Millisecond, 5500 * time.Millisecond, 4200 * time.Millisecond, 5800 * time.Millisecond, 5 * time.Second} {
		at = at.Add(gap)
		assert.True(t, limiter.AllowN(at, 1), "report %d after a %s gap was refused", i, gap)
	}
}
