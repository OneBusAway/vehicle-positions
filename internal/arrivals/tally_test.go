package arrivals

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestBacktestTally(t *testing.T) {
	t.Run("sparse percentile", func(t *testing.T) {
		var tally Tally
		tally.add(time.Second)
		tally.add(200 * time.Second)
		assert.Equal(t, 205*time.Second, tally.Within(0.9))
	})
	t.Run("accumulated error exceeds a duration", func(t *testing.T) {
		var tally Tally
		for range 3_000_000 {
			tally.add(time.Hour)
		}
		assert.Equal(t, time.Hour, tally.Mean())
	})
}
