package reporting

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestFormatGap(t *testing.T) {
	for _, tc := range []struct {
		gap  time.Duration
		want string
	}{
		{0, "0 s"},
		{40 * time.Second, "40 s"},
		{time.Minute, "1 min"},
		{130 * time.Second, "2 min 10 s"},
		{400 * time.Second, "6 min 40 s"},
		{10 * time.Minute, "10 min"},
		{104 * time.Minute, "104 min"},
	} {
		assert.Equal(t, tc.want, FormatGap(tc.gap), "%v", tc.gap)
	}
}
