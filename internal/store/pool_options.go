package store

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// maxPostgresStatementTimeoutMillis is the maximum statement_timeout accepted
// by PostgreSQL (2^31 - 1 ms, roughly 24.85 days).
const maxPostgresStatementTimeoutMillis = 2147483647

// PoolOptions configures PostgreSQL connection pool sizing and timeouts.
// Zero values leave the corresponding pgxpool default in place.
type PoolOptions struct {
	MaxConns         int32
	MinConns         int32
	AcquireTimeout   time.Duration
	StatementTimeout time.Duration
}

// applyPoolOptions applies pool options to a parsed pgxpool.Config.
func applyPoolOptions(config *pgxpool.Config, opts PoolOptions) {
	effectiveMax := config.MaxConns
	if opts.MaxConns > 0 {
		effectiveMax = opts.MaxConns
	}

	effectiveMin := config.MinConns
	if opts.MinConns > 0 {
		effectiveMin = opts.MinConns
	}

	if effectiveMin > effectiveMax {
		configuredMin := effectiveMin
		if opts.MinConns > 0 && config.MinConns <= effectiveMax {
			effectiveMin = config.MinConns
		} else {
			effectiveMin = effectiveMax
		}
		slog.Warn("connection pool MinConns exceeds MaxConns; using effective MinConns",
			"configured_min", configuredMin, "effective_min", effectiveMin, "max_conns", effectiveMax)
	}

	config.MaxConns = effectiveMax
	config.MinConns = effectiveMin

	if opts.StatementTimeout > 0 {
		ms := opts.StatementTimeout.Milliseconds()
		if ms < 1 {
			// Sub-millisecond positive durations round up to 1ms so they do
			// not format as "0" (which would disable the timeout in PostgreSQL).
			ms = 1
		}
		if ms > maxPostgresStatementTimeoutMillis {
			slog.Warn("DB_STATEMENT_TIMEOUT exceeds PostgreSQL maximum; ignoring",
				"value", opts.StatementTimeout, "max_ms", maxPostgresStatementTimeoutMillis)
		} else {
			if config.ConnConfig.RuntimeParams == nil {
				config.ConnConfig.RuntimeParams = make(map[string]string)
			}
			config.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(ms, 10)
		}
	}

	if opts.AcquireTimeout > 0 {
		config.ConnConfig.Tracer = &acquireTimeoutTracer{
			timeout: opts.AcquireTimeout,
			parent:  config.ConnConfig.Tracer,
		}
	}
}

type acquireCancelKey struct{}

type acquireTimeoutTracer struct {
	timeout time.Duration
	parent  any
}

func (t *acquireTimeoutTracer) TraceAcquireStart(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireStartData) context.Context {
	if at, ok := t.parent.(pgxpool.AcquireTracer); ok {
		ctx = at.TraceAcquireStart(ctx, pool, data)
	}
	if t.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t.timeout)
		ctx = context.WithValue(ctx, acquireCancelKey{}, cancel)
	}
	return ctx
}

func (t *acquireTimeoutTracer) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if cancel, ok := ctx.Value(acquireCancelKey{}).(context.CancelFunc); ok {
		cancel()
	}
	if at, ok := t.parent.(pgxpool.AcquireTracer); ok {
		at.TraceAcquireEnd(ctx, pool, data)
	}
}

func (t *acquireTimeoutTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if qt, ok := t.parent.(pgx.QueryTracer); ok {
		return qt.TraceQueryStart(ctx, conn, data)
	}
	return ctx
}

func (t *acquireTimeoutTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if qt, ok := t.parent.(pgx.QueryTracer); ok {
		qt.TraceQueryEnd(ctx, conn, data)
	}
}

func (t *acquireTimeoutTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if bt, ok := t.parent.(pgx.BatchTracer); ok {
		return bt.TraceBatchStart(ctx, conn, data)
	}
	return ctx
}

func (t *acquireTimeoutTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if bt, ok := t.parent.(pgx.BatchTracer); ok {
		bt.TraceBatchQuery(ctx, conn, data)
	}
}

func (t *acquireTimeoutTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if bt, ok := t.parent.(pgx.BatchTracer); ok {
		bt.TraceBatchEnd(ctx, conn, data)
	}
}

func (t *acquireTimeoutTracer) TraceConnectStart(ctx context.Context, data pgx.TraceConnectStartData) context.Context {
	if ct, ok := t.parent.(pgx.ConnectTracer); ok {
		return ct.TraceConnectStart(ctx, data)
	}
	return ctx
}

func (t *acquireTimeoutTracer) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	if ct, ok := t.parent.(pgx.ConnectTracer); ok {
		ct.TraceConnectEnd(ctx, data)
	}
}

func (t *acquireTimeoutTracer) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	if pt, ok := t.parent.(pgx.PrepareTracer); ok {
		return pt.TracePrepareStart(ctx, conn, data)
	}
	return ctx
}

func (t *acquireTimeoutTracer) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	if pt, ok := t.parent.(pgx.PrepareTracer); ok {
		pt.TracePrepareEnd(ctx, conn, data)
	}
}

func (t *acquireTimeoutTracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	if cft, ok := t.parent.(pgx.CopyFromTracer); ok {
		return cft.TraceCopyFromStart(ctx, conn, data)
	}
	return ctx
}

func (t *acquireTimeoutTracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	if cft, ok := t.parent.(pgx.CopyFromTracer); ok {
		cft.TraceCopyFromEnd(ctx, conn, data)
	}
}

func (t *acquireTimeoutTracer) TraceRelease(pool *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if rt, ok := t.parent.(pgxpool.ReleaseTracer); ok {
		rt.TraceRelease(pool, data)
	}
}
