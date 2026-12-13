package store_test

import (
	"context"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStore_PoolStats(t *testing.T) {
	st := storetest.NewImportTestStore(t)

	raw := st.Pool().Stat()
	got := st.PoolStats()

	assert.Equal(t, raw.AcquiredConns(), got.AcquiredConns)
	assert.Equal(t, raw.IdleConns(), got.IdleConns)
	assert.Equal(t, raw.TotalConns(), got.TotalConns)
	assert.Equal(t, raw.ConstructingConns(), got.ConstructingConns)
	assert.Equal(t, raw.MaxConns(), got.MaxConns)
	assert.Equal(t, raw.AcquireCount(), got.AcquireCount)
	assert.Equal(t, raw.CanceledAcquireCount(), got.CanceledAcquireCount)
	assert.Equal(t, raw.EmptyAcquireCount(), got.EmptyAcquireCount)
	assert.Equal(t, raw.NewConnsCount(), got.NewConnsCount)
	assert.Equal(t, raw.MaxLifetimeDestroyCount(), got.MaxLifetimeDestroyCount)
	assert.Equal(t, raw.MaxIdleDestroyCount(), got.MaxIdleDestroyCount)

	before := st.PoolStats()
	conn, err := st.Pool().Acquire(context.Background())
	require.NoError(t, err)

	during := st.PoolStats()
	assert.Equal(t, before.AcquiredConns+1, during.AcquiredConns)
	assert.Equal(t, before.AcquireCount+1, during.AcquireCount)
	assert.Equal(t, during.TotalConns,
		during.AcquiredConns+during.IdleConns+during.ConstructingConns)
	assert.LessOrEqual(t, during.TotalConns, during.MaxConns)

	conn.Release()

	after := st.PoolStats()
	assert.Equal(t, before.AcquiredConns, after.AcquiredConns)
	assert.Equal(t, during.TotalConns, after.TotalConns)
}
