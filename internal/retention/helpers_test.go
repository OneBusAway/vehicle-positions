package retention

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"
)

// newUnstartedRunner builds a pruneRunner without its background goroutine so
// tests can drive one pass directly. done starts closed because there is no
// goroutine for Stop to wait on.
func newUnstartedRunner(retention, interval time.Duration) pruneRunner {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	close(done)
	return pruneRunner{
		retention: retention,
		interval:  interval,
		ctx:       ctx,
		cancel:    cancel,
		done:      done,
	}
}

// captureLogs points the default logger at a buffer for the rest of the test.
// Not safe for t.Parallel(); uses global logger.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })
	return &logs
}
