package app

import (
	"log/slog"

	"github.com/OneBusAway/vehicle-positions/internal/config"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// maxPostgresStatementTimeoutMillis is the maximum statement_timeout accepted
// by PostgreSQL (2^31 - 1 ms, roughly 24.85 days).
const maxPostgresStatementTimeoutMillis = 2147483647

// poolOptionsFromEnv reads PostgreSQL pool sizing and timeout settings from
// the environment. Unset or invalid values fall back to their defaults with a
// warning.
func poolOptionsFromEnv() store.PoolOptions {
	maxConns := config.EnvInt32OrDefault("DB_POOL_MAX_CONNS", 0)
	minConns := config.EnvInt32OrDefault("DB_POOL_MIN_CONNS", 0)
	acquireTimeout := config.EnvNonNegativeDurationOrDefault("DB_POOL_ACQUIRE_TIMEOUT", 0)
	statementTimeout := config.EnvNonNegativeDurationOrDefault("DB_STATEMENT_TIMEOUT", 0)

	if maxConns > 0 && minConns > 0 && minConns > maxConns {
		slog.Warn("DB_POOL_MIN_CONNS exceeds DB_POOL_MAX_CONNS; using default pool sizing",
			"key", "DB_POOL_MIN_CONNS", "value", minConns, "DB_POOL_MAX_CONNS", maxConns)
		maxConns = 0
		minConns = 0
	}
	if maxConns > 0 && maxConns < 4 {
		slog.Warn("DB_POOL_MAX_CONNS is set below 4; concurrent Analytics reads (up to 2) may hold every connection and delay location reports",
			"key", "DB_POOL_MAX_CONNS", "value", maxConns)
	}
	if statementTimeout > 0 && statementTimeout.Milliseconds() > maxPostgresStatementTimeoutMillis {
		slog.Warn("DB_STATEMENT_TIMEOUT exceeds PostgreSQL maximum; using default",
			"key", "DB_STATEMENT_TIMEOUT", "value", statementTimeout)
		statementTimeout = 0
	}

	return store.PoolOptions{
		MaxConns:         maxConns,
		MinConns:         minConns,
		AcquireTimeout:   acquireTimeout,
		StatementTimeout: statementTimeout,
	}
}
