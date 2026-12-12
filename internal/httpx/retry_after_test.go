package httpx_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/stretchr/testify/assert"
)

func TestSetRetryAfter_RoundsUpToWholeSeconds(t *testing.T) {
	tests := []struct {
		wait time.Duration
		want string
	}{
		{time.Minute, "60"},
		{5 * time.Second, "5"},
		{1500 * time.Millisecond, "2"},
		{time.Millisecond, "1"},
		{0, "0"},
		{-time.Second, "0"},
		{-time.Millisecond, "0"},
	}
	for _, tc := range tests {
		t.Run(tc.wait.String(), func(t *testing.T) {
			w := httptest.NewRecorder()
			httpx.SetRetryAfter(w, tc.wait)
			assert.Equal(t, tc.want, w.Header().Get("Retry-After"))
		})
	}
}
