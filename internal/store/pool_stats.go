package store

// PoolStats is a snapshot of the PostgreSQL connection-pool statistics
// collected by pgxpool. Counters are cumulative since the pool was created.
type PoolStats struct {
	AcquiredConns     int32
	IdleConns         int32
	TotalConns        int32
	ConstructingConns int32
	MaxConns          int32

	AcquireCount         int64
	CanceledAcquireCount int64
	EmptyAcquireCount    int64

	NewConnsCount           int64
	MaxLifetimeDestroyCount int64
	MaxIdleDestroyCount     int64
}

// PoolStats returns an in-memory snapshot of the connection pool's statistics.
// It does not acquire a connection or issue a query.
func (s *Store) PoolStats() PoolStats {
	stats := s.pool.Stat()
	return PoolStats{
		AcquiredConns:     stats.AcquiredConns(),
		IdleConns:         stats.IdleConns(),
		TotalConns:        stats.TotalConns(),
		ConstructingConns: stats.ConstructingConns(),
		MaxConns:          stats.MaxConns(),

		AcquireCount:         stats.AcquireCount(),
		CanceledAcquireCount: stats.CanceledAcquireCount(),
		EmptyAcquireCount:    stats.EmptyAcquireCount(),

		NewConnsCount:           stats.NewConnsCount(),
		MaxLifetimeDestroyCount: stats.MaxLifetimeDestroyCount(),
		MaxIdleDestroyCount:     stats.MaxIdleDestroyCount(),
	}
}
