package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// pruneRunner owns the lifecycle, ticker loop, and Prometheus counters shared
// by all background retention pruners.
type pruneRunner struct {
	retention time.Duration
	interval  time.Duration

	runsSuccess atomic.Uint64
	runsError   atomic.Uint64
	prunedRows  atomic.Uint64

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

func newPruneRunner(retention, interval time.Duration) pruneRunner {
	ctx, cancel := context.WithCancel(context.Background())
	return pruneRunner{
		retention: retention,
		interval:  interval,
		ctx:       ctx,
		cancel:    cancel,
		done:      make(chan struct{}),
	}
}

func validatePositiveRetentionAndInterval(noun string, retention, interval time.Duration) error {
	prefix := ""
	if noun != "" {
		prefix = noun + " "
	}
	switch {
	case retention <= 0:
		return fmt.Errorf("%sretention period must be positive, got %s", prefix, retention)
	case interval <= 0:
		return fmt.Errorf("%sprune interval must be positive, got %s", prefix, interval)
	}
	return nil
}

func startSingleTableRetention[P any](
	noun string,
	retention, interval time.Duration,
	build func(retention, interval time.Duration) (*P, error),
) *P {
	if retention == 0 {
		return nil
	}
	pruner, err := build(retention, interval)
	if err != nil {
		slog.Error(noun+" retention disabled: invalid configuration", "error", err)
		return nil
	}
	if interval > retention {
		slog.Warn(noun+" prune interval is longer than the retention period, so rows outlive it by up to one interval",
			"interval", interval.String(), "retention", retention.String())
	}
	slog.Info(noun+" retention enabled",
		"retention", retention.String(), "interval", interval.String())
	return pruner
}

func (r *pruneRunner) start(step func(context.Context)) {
	go r.runLoop(step)
}

func (r *pruneRunner) runLoop(step func(context.Context)) {
	defer close(r.done)

	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			step(r.ctx)
		case <-r.ctx.Done():
			return
		}
	}
}

// Stop cancels any prune already in flight and waits for the goroutine to exit.
// Safe to call more than once.
func (r *pruneRunner) Stop() {
	r.once.Do(r.cancel)
	<-r.done
}

func (r *pruneRunner) stats() PrunerStats {
	return PrunerStats{
		RunsSuccess: r.runsSuccess.Load(),
		RunsError:   r.runsError.Load(),
		PrunedRows:  r.prunedRows.Load(),
	}
}

func (r *pruneRunner) pruneSingleTable(
	ctx context.Context,
	failMsg, infoMsg string,
	prune func(context.Context, time.Time) (int64, error),
) {
	start := time.Now()
	cutoff := start.Add(-r.retention)

	deleted, err := prune(ctx, cutoff)
	if err != nil {
		// A delete aborted by shutdown is expected, not a failure worth
		// alarming on.
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return
		}
		r.runsError.Add(1)
		slog.Error(failMsg, "error", err, "cutoff", cutoff)
		return
	}

	r.runsSuccess.Add(1)
	r.prunedRows.Add(uint64(deleted))

	if deleted > 0 {
		slog.Info(infoMsg,
			"deleted", deleted,
			"cutoff", cutoff,
			"retention", r.retention.String(),
			"duration_ms", float64(time.Since(start).Microseconds())/1000.0,
		)
	}
}
