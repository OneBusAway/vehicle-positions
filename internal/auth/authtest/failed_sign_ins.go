package authtest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth/feedhealthtest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/require"
)

// RecordedFailure is one row a FakeFailedSignInStore was told to write.
type RecordedFailure struct {
	store.FailedSignIn
	Attempts int
}

// FakeFailedSignInStore keeps the rows it was told to write. While hold is
// not nil, a write waits for it to close or for its context to end; errs are
// what the first writes return, one each.
type FakeFailedSignInStore struct {
	Hold chan struct{}

	mu      sync.Mutex
	started int
	rows    []RecordedFailure
	Errs    []error
}

func (f *FakeFailedSignInStore) RecordFailedSignIns(ctx context.Context, s store.FailedSignIn, attempts int) error {
	f.mu.Lock()
	f.started++
	f.mu.Unlock()
	if f.Hold != nil {
		select {
		case <-f.Hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.Errs) > 0 {
		err := f.Errs[0]
		f.Errs = f.Errs[1:]
		return err
	}
	f.rows = append(f.rows, RecordedFailure{s, attempts})
	return nil
}

func (f *FakeFailedSignInStore) Recorded() []RecordedFailure {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]RecordedFailure{}, f.rows...)
}

// Attempts is what each row says happened how many times, in order.
func (f *FakeFailedSignInStore) Attempts() []int {
	counts := make([]int, 0)
	for _, row := range f.Recorded() {
		counts = append(counts, row.Attempts)
	}
	return counts
}

// Tries is how many writes have been started.
func (f *FakeFailedSignInStore) Tries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started
}

func (f *FakeFailedSignInStore) Writing() bool { return f.Tries() > 0 }

// RecorderHarness is a recorder over a fake store, with its clock and its
// sweep in the test's hands.
type RecorderHarness struct {
	*auth.FailedSignInRecorder
	Store *FakeFailedSignInStore
	Clock *feedhealthtest.HealthTestClock
	Sweep chan time.Time
}

// NewRecorderHarness starts a recorder over store and stops it when the test
// ends.
func NewRecorderHarness(t *testing.T, store *FakeFailedSignInStore) *RecorderHarness {
	t.Helper()
	h := &RecorderHarness{Store: store, Clock: feedhealthtest.NewHealthTestClock(feedhealthtest.HealthTestStart), Sweep: make(chan time.Time)}
	h.FailedSignInRecorder = auth.NewFailedSignInRecorder(store, h.Clock.Now, h.Sweep)
	t.Cleanup(h.Stop)
	return h
}

// Settle returns once the worker has dealt with everything noted so far. The
// sweep channel has no buffer, so the worker takes a tick only between jobs.
func (h *RecorderHarness) Settle(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return h.Pending() == 0 }, 5*time.Second, time.Millisecond)
	h.Tick()
}

// Tick runs one sweep and returns once it is over: the worker takes the second
// tick only then.
func (h *RecorderHarness) Tick() {
	h.Sweep <- time.Time{}
	h.Sweep <- time.Time{}
}
