package app

import (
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
	clearPoolEnv(t)

	t.Setenv("DB_POOL_MAX_CONNS", "2")

	opts := poolOptionsFromEnv()
	assert.Equal(t, int32(2), opts.MaxConns)
}
