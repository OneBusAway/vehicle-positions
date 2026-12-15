package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseDatabaseURL_PoolOptions(t *testing.T) {
	const testURL = "postgres://postgres:postgres@127.0.0.1:5432/test_db?sslmode=disable"

	t.Run("defaults", func(t *testing.T) {
		cfg, err := parseDatabaseURL(testURL)
		require.NoError(t, err)
		assert.Equal(t, int32(0), cfg.MinConns)
		assert.Nil(t, cfg.ConnConfig.Tracer)
		assert.Empty(t, cfg.ConnConfig.RuntimeParams["statement_timeout"])
	})

	t.Run("applies options", func(t *testing.T) {
		opts := PoolOptions{
			MaxConns:         16,
			MinConns:         4,
			AcquireTimeout:   3 * time.Second,
			StatementTimeout: 5 * time.Second,
		}
		cfg, err := parseDatabaseURL(testURL, opts)
		require.NoError(t, err)
		assert.Equal(t, int32(16), cfg.MaxConns)
		assert.Equal(t, int32(4), cfg.MinConns)
		assert.Equal(t, "5000", cfg.ConnConfig.RuntimeParams["statement_timeout"])
		assert.NotNil(t, cfg.ConnConfig.Tracer)
	})

	t.Run("min exceeds max ignored", func(t *testing.T) {
		opts := PoolOptions{
			MaxConns: 5,
			MinConns: 10,
		}
		cfg, err := parseDatabaseURL(testURL, opts)
		require.NoError(t, err)
		assert.Equal(t, int32(5), cfg.MaxConns)
		assert.Equal(t, int32(0), cfg.MinConns)
	})
}

type fakeAcquireTracer struct {
	started int
	ended   int
}

func (f *fakeAcquireTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	f.started++
	return ctx
}

func (f *fakeAcquireTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	f.ended++
}

func TestAcquireTimeoutTracer(t *testing.T) {
	parent := &fakeAcquireTracer{}
	tracer := &acquireTimeoutTracer{
		timeout: 100 * time.Millisecond,
		parent:  parent,
	}

	ctx := context.Background()
	ctxWithTimeout := tracer.TraceAcquireStart(ctx, nil, pgxpool.TraceAcquireStartData{})
	assert.Equal(t, 1, parent.started)

	deadline, ok := ctxWithTimeout.Deadline()
	require.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(100*time.Millisecond), deadline, 50*time.Millisecond)

	tracer.TraceAcquireEnd(ctxWithTimeout, nil, pgxpool.TraceAcquireEndData{})
	assert.Equal(t, 1, parent.ended)

	assert.ErrorIs(t, ctxWithTimeout.Err(), context.Canceled)
}
