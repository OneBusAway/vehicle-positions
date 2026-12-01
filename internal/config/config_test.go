package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnvInt32OrDefault(t *testing.T) {
	// Not safe for t.Parallel(); uses t.Setenv and the global logger
	const key = "TEST_PRUNE_BATCH_SIZE"

	tests := []struct {
		name     string
		value    string
		set      bool
		expected int32
	}{
		{name: "valid", value: "5000", set: true, expected: 5000},
		{name: "unset", set: false, expected: 10_000},
		{name: "empty", value: "", set: true, expected: 10_000},
		{name: "non-numeric", value: "many", set: true, expected: 10_000},
		{name: "negative", value: "-1", set: true, expected: 10_000},
		{name: "zero", value: "0", set: true, expected: 10_000},
		{name: "exceeds int32", value: "2147483648", set: true, expected: 10_000},
		{name: "max int32", value: "2147483647", set: true, expected: 2147483647},
		{name: "float", value: "1.5", set: true, expected: 10_000},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			}
			assert.Equal(t, tt.expected, EnvInt32OrDefault(key, 10_000))
		})
	}
}

// TestEnvBool covers the strict parse behind FEED_AUTH_ENABLED: a value that
// isn't a boolean must be reported, not silently defaulted, so main can refuse
// to start rather than leave the feed public on a typo.
func TestEnvBool(t *testing.T) {
	const key = "TEST_FEED_AUTH_ENABLED"

	tests := []struct {
		name     string
		value    string
		set      bool
		fallback bool
		want     bool
		wantErr  bool
	}{
		{name: "unset falls back to false", fallback: false, want: false},
		{name: "unset falls back to true", fallback: true, want: true},
		{name: "empty falls back", value: "", set: true, fallback: true, want: true},
		{name: "true", value: "true", set: true, want: true},
		{name: "false", value: "false", set: true, fallback: true, want: false},
		{name: "1", value: "1", set: true, want: true},
		{name: "0", value: "0", set: true, fallback: true, want: false},
		{name: "TRUE", value: "TRUE", set: true, want: true},
		{name: "yes is not a boolean", value: "yes", set: true, wantErr: true},
		{name: "on is not a boolean", value: "on", set: true, wantErr: true},
		{name: "garbage", value: "maybe", set: true, fallback: true, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.set {
				t.Setenv(key, tc.value)
			}

			got, err := EnvBool(key, tc.fallback)

			if tc.wantErr {
				require.Error(t, err, "a non-boolean value must be reported, not defaulted")
				assert.Contains(t, err.Error(), key, "the error must name the variable")
				assert.Contains(t, err.Error(), tc.value, "the error must show the rejected value")
				assert.False(t, got, "a rejected value must not report the fallback as if it parsed")
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestEnvNonNegativeDurationOrDefault(t *testing.T) {
	cases := []struct {
		value string
		want  time.Duration
	}{
		{"", time.Minute},
		{"90s", 90 * time.Second},
		{"0", 0},
		{"-1m", time.Minute},
		{"soon", time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("REPORT_ON_TIME_EARLY", tc.value)
			assert.Equal(t, tc.want, EnvNonNegativeDurationOrDefault("REPORT_ON_TIME_EARLY", time.Minute))
		})
	}
}
