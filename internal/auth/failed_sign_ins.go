package auth

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

const (
	// failedSignInWindow is how long after a failed sign-in further ones for
	// the same account, from the same address and through the same way in,
	// are counted rather than written one by one.
	failedSignInWindow = 10 * time.Minute
	// FailedSignInSweep is how often the ended windows are looked for, so a
	// count is written at most this long after its window ends.
	FailedSignInSweep = 30 * time.Second
	// failedSignInQueue is how many failed sign-ins may wait for the worker.
	// Each sign-in limiter lets loginEmailLimit a minute through for an
	// account, so it fills only while the database is slow or not answering.
	failedSignInQueue = 256
	// failedSignInWriteTimeout bounds each row, and failedSignInFlushTimeout
	// everything Stop has left to write.
	failedSignInWriteTimeout = 5 * time.Second
	failedSignInFlushTimeout = 5 * time.Second
)

// FailedSignInNoter notes a failed sign-in for the audit log without waiting
// for its row to be written.
type FailedSignInNoter interface {
	NoteFailedSignIn(user *model.User, ip, via string)
}

// FailedSignInStore writes the row for attempts failed sign-ins.
type FailedSignInStore interface {
	RecordFailedSignIns(ctx context.Context, f store.FailedSignIn, attempts int) error
}

var _ FailedSignInStore = (*store.Store)(nil)

// failedWindow is a window still counting: when its first failure was, which
// has its row already, and how many have followed.
type failedWindow struct {
	opened time.Time
	more   int
}

// FailedSignInRecorder writes failed sign-ins to the audit log off the request
// path. Written on it, a wrong password for an admin's email would take longer
// to answer than one for an email no account has, which writes nothing, and
// the sign-in form would tell an attacker which emails exist. So the request
// only queues the failure, and the worker writes it. That is why these rows,
// unlike every other, can be lost: in a crash, or when the queue is full.
//
// The first failure is written at once. Further ones in failedSignInWindow are
// counted and written as one row when it ends, so an attack that keeps on adds
// two rows a window for each account, address and way in, not one a try.
//
// The worker owns its context, and windows belongs to it alone.
type FailedSignInRecorder struct {
	store   FailedSignInStore
	now     func() time.Time
	queue   chan store.FailedSignIn
	dropped atomic.Int64
	windows map[store.FailedSignIn]*failedWindow

	flushTimeout time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
}

var _ FailedSignInNoter = (*FailedSignInRecorder)(nil)

// NewFailedSignInRecorder starts the worker. now is its clock, and sweep ticks
// when it should look for ended windows.
func NewFailedSignInRecorder(st FailedSignInStore, now func() time.Time, sweep <-chan time.Time) *FailedSignInRecorder {
	// A background job outlives any single request, so it owns its context
	// rather than borrowing a request's.
	ctx, cancel := context.WithCancel(context.Background())
	r := &FailedSignInRecorder{
		store:        st,
		now:          now,
		queue:        make(chan store.FailedSignIn, failedSignInQueue),
		windows:      make(map[store.FailedSignIn]*failedWindow),
		flushTimeout: failedSignInFlushTimeout,
		ctx:          ctx,
		cancel:       cancel,
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
	}
	go r.run(sweep)
	return r
}

// NoteFailedSignIn queues a failed sign-in to user for the worker. It never
// waits: with the queue full, the failure is dropped and counted, and the
// worker logs the count. A role that may not use the admin UI is not recorded,
// as its sign-ins are not.
func (r *FailedSignInRecorder) NoteFailedSignIn(user *model.User, ip, via string) {
	if !model.AdminUIRole(user.Role) {
		return
	}
	select {
	case r.queue <- store.FailedSignIn{UserID: user.ID, IP: ip, Via: via}:
	default:
		r.dropped.Add(1)
	}
}

// Pending is how many failures wait for the worker to take them. The server
// never calls it. It lets a test wait until the recorder has dealt with
// everything noted so far.
func (r *FailedSignInRecorder) Pending() int { return len(r.queue) }

// Stop writes what is queued and counted and waits for the worker to exit,
// for failedSignInFlushTimeout at most: writes still going then are cancelled
// and what is left is lost. Safe to call more than once.
func (r *FailedSignInRecorder) Stop() {
	r.once.Do(func() {
		deadline := time.AfterFunc(r.flushTimeout, r.cancel)
		close(r.stop)
		<-r.done
		deadline.Stop()
		r.cancel()
	})
	<-r.done
}

func (r *FailedSignInRecorder) run(sweep <-chan time.Time) {
	defer close(r.done)

	for {
		select {
		case f := <-r.queue:
			r.count(f)
		case <-sweep:
			r.writeEnded()
		case <-r.stop:
			r.flush()
			return
		}
	}
}

// count adds one failure: to its window when one is open, and as a row of its
// own, opening one, when none is.
func (r *FailedSignInRecorder) count(f store.FailedSignIn) {
	now := r.now()
	if w, ok := r.windows[f]; ok {
		if now.Sub(w.opened) < failedSignInWindow {
			w.more++
			return
		}
		r.close(f, w)
	}
	// Bounded as the sign-in limiters' maps are.
	if len(r.windows) >= maxTrackedLogins {
		r.dropped.Add(1)
		return
	}
	r.windows[f] = &failedWindow{opened: now}
	r.write(f, 1)
}

// close ends a window, writing the failures that followed its first.
func (r *FailedSignInRecorder) close(f store.FailedSignIn, w *failedWindow) {
	delete(r.windows, f)
	if w.more > 0 {
		r.write(f, w.more)
	}
}

// writeEnded closes every window that has ended, until Stop's deadline, and
// says how many failures were dropped since it last did.
func (r *FailedSignInRecorder) writeEnded() {
	now := r.now()
	for f, w := range r.windows {
		if r.ctx.Err() != nil {
			break
		}
		if now.Sub(w.opened) >= failedSignInWindow {
			r.close(f, w)
		}
	}
	r.logDropped()
}

// flush writes everything queued and counted, until Stop's deadline.
func (r *FailedSignInRecorder) flush() {
	for len(r.queue) > 0 && r.ctx.Err() == nil {
		r.count(<-r.queue)
	}
	for f, w := range r.windows {
		if r.ctx.Err() != nil {
			break
		}
		r.close(f, w)
	}
	if r.ctx.Err() != nil {
		slog.Error("audit log: failed sign-ins lost, they could not all be written before the server stopped")
	}
	r.logDropped()
}

func (r *FailedSignInRecorder) logDropped() {
	if n := r.dropped.Swap(0); n > 0 {
		slog.Warn("audit log: failed sign-ins dropped, too many to record", "dropped", n)
	}
}

func (r *FailedSignInRecorder) write(f store.FailedSignIn, attempts int) {
	ctx, cancel := context.WithTimeout(r.ctx, failedSignInWriteTimeout)
	defer cancel()
	if err := r.store.RecordFailedSignIns(ctx, f, attempts); err != nil {
		slog.Error("audit log: failed sign-ins not recorded", "sub", f.UserID, "attempts", attempts, "error", err)
	}
}
