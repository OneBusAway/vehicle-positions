package app

import (
	"bytes"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/OneBusAway/vehicle-positions/internal/store"
)

var poolEnvKeys = []string{
	"DB_POOL_MAX_CONNS",
	"DB_POOL_MIN_CONNS",
	"DB_POOL_ACQUIRE_TIMEOUT",
	"DB_STATEMENT_TIMEOUT",
}

func clearPoolEnv(t *testing.T) {
	t.Helper()
	for _, k := range poolEnvKeys {
		t.Setenv(k, "")
	}
}

func TestPoolOptionsFromEnv_Defaults(t *testing.T) {
	clearPoolEnv(t)

	opts := poolOptionsFromEnv()
	assert.Equal(t, store.PoolOptions{
		MaxConns:         0,
		MinConns:         0,
		AcquireTimeout:   0,
		StatementTimeout: 0,
	}, opts)
}

func TestPoolOptionsFromEnv_ParsesValidValues(t *testing.T) {
	clearPoolEnv(t)

	t.Setenv("DB_POOL_MAX_CONNS", "20")
	t.Setenv("DB_POOL_MIN_CONNS", "5")
	t.Setenv("DB_POOL_ACQUIRE_TIMEOUT", "2s")
	t.Setenv("DB_STATEMENT_TIMEOUT", "10s")

	opts := poolOptionsFromEnv()
	assert.Equal(t, store.PoolOptions{
		MaxConns:         20,
		MinConns:         5,
		AcquireTimeout:   2 * time.Second,
		StatementTimeout: 10 * time.Second,
	}, opts)
}

func TestPoolOptionsFromEnv_RejectsInvalidValues(t *testing.T) {
	clearPoolEnv(t)

	t.Setenv("DB_POOL_MAX_CONNS", "invalid")
	t.Setenv("DB_POOL_MIN_CONNS", "-1")
	t.Setenv("DB_POOL_ACQUIRE_TIMEOUT", "-5s")
	t.Setenv("DB_STATEMENT_TIMEOUT", "not-a-duration")

	opts := poolOptionsFromEnv()
	assert.Equal(t, store.PoolOptions{
		MaxConns:         0,
		MinConns:         0,
		AcquireTimeout:   0,
		StatementTimeout: 0,
	}, opts)
}

func TestPoolOptionsFromEnv_MinExceedsMaxFallsBack(t *testing.T) {
	clearPoolEnv(t)

	t.Setenv("DB_POOL_MAX_CONNS", "5")
	t.Setenv("DB_POOL_MIN_CONNS", "10")

	opts := poolOptionsFromEnv()
	assert.Equal(t, int32(0), opts.MaxConns)
	assert.Equal(t, int32(0), opts.MinConns)
}

func TestPoolOptionsFromEnv_SmallPoolWarns(t *testing.T) {
	const smallPoolWarn = "DB_POOL_MAX_CONNS is set below 4"
	const resetWarn = "DB_POOL_MIN_CONNS exceeds DB_POOL_MAX_CONNS"

	tests := []struct {
		name          string
		maxConns      string
		minConns      string
		wantSmallWarn bool
		wantResetWarn bool
		wantConns     int32
	}{
		{name: "1 conn warns", maxConns: "1", wantSmallWarn: true, wantConns: 1},
		{name: "2 conns warns", maxConns: "2", wantSmallWarn: true, wantConns: 2},
		{name: "3 conns warns", maxConns: "3", wantSmallWarn: true, wantConns: 3},
		{name: "4 conns does not warn", maxConns: "4", wantSmallWarn: false, wantConns: 4},
		{name: "unset does not warn", maxConns: "", wantSmallWarn: false, wantConns: 0},
		{name: "min exceeds max resets without small pool warn", maxConns: "2", minConns: "5", wantSmallWarn: false, wantResetWarn: true, wantConns: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearPoolEnv(t)
			if tt.maxConns != "" {
				t.Setenv("DB_POOL_MAX_CONNS", tt.maxConns)
			}
			if tt.minConns != "" {
				t.Setenv("DB_POOL_MIN_CONNS", tt.minConns)
			}

			var logs bytes.Buffer
			original := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(original) })

			opts := poolOptionsFromEnv()
			assert.Equal(t, tt.wantConns, opts.MaxConns)

			if tt.wantSmallWarn {
				assert.Contains(t, logs.String(), smallPoolWarn)
			} else {
				assert.NotContains(t, logs.String(), smallPoolWarn)
			}

			if tt.wantResetWarn {
				assert.Contains(t, logs.String(), resetWarn)
			}
		})
	}
}
