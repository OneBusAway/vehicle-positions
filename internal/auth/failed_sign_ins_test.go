package auth_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth/feedhealthtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// closed reports whether ch is closed.
func closed(ch <-chan struct{}) func() bool {
	return func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
}

var (
	failingAdmin  = &model.User{ID: 9, Role: model.RoleAdmin}
	failingViewer = &model.User{ID: 10, Role: model.RoleViewer}
)

// TestFailedSignIns_FirstAtOnceThenCounted: the first failure has a row
// straight away, and those in the ten minutes after it one row between them,
// once the ten minutes are over. Then it starts again.
func TestFailedSignIns_FirstAtOnceThenCounted(t *testing.T) {
	h := authtest.NewRecorderHarness(t, &authtest.FakeFailedSignInStore{})
	fail := func() { h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAdmin) }

	fail()
	h.Settle(t)
	want := store.FailedSignIn{UserID: 9, IP: "198.51.100.9", Via: audit.AuditViaAdmin}
	assert.Equal(t, []authtest.RecordedFailure{{FailedSignIn: want, Attempts: 1}}, h.Store.Recorded(), "written at once")

	for range 37 {
		fail()
	}
	h.Clock.Advance(auth.FailedSignInWindow - time.Second)
	h.Settle(t)
	assert.Equal(t, []int{1}, h.Store.Attempts(), "counted until the window ends")

	h.Clock.Advance(time.Second)
	h.Tick()
	assert.Equal(t, []authtest.RecordedFailure{{FailedSignIn: want, Attempts: 1}, {FailedSignIn: want, Attempts: 37}}, h.Store.Recorded())

	fail()
	h.Settle(t)
	assert.Equal(t, []int{1, 37, 1}, h.Store.Attempts(), "the next has a row of its own")
}

// TestFailedSignIns_WindowThatEndedUnswept: a failure after the window ended,
// before the sweep has looked, isn't counted in it.
func TestFailedSignIns_WindowThatEndedUnswept(t *testing.T) {
	h := authtest.NewRecorderHarness(t, &authtest.FakeFailedSignInStore{})
	fail := func() { h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAPI) }
	fail()
	fail()
	fail()
	h.Settle(t)

	h.Clock.Advance(auth.FailedSignInWindow)
	fail()
	h.Settle(t)

	assert.Equal(t, []int{1, 2, 1}, h.Store.Attempts())
}

// TestFailedSignIns_OneFailureHasOneRow: a window nothing followed adds no
// row when it ends.
func TestFailedSignIns_OneFailureHasOneRow(t *testing.T) {
	h := authtest.NewRecorderHarness(t, &authtest.FakeFailedSignInStore{})
	h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAdmin)
	h.Settle(t)
	h.Clock.Advance(auth.FailedSignInWindow)
	h.Tick()
	h.Stop()
	assert.Equal(t, []int{1}, h.Store.Attempts())
	assert.Empty(t, h.Windows(), "the window is let go")
}

// TestFailedSignIns_CountedApart: another account, address or way in is
// another window, with a first row of its own.
func TestFailedSignIns_CountedApart(t *testing.T) {
	h := authtest.NewRecorderHarness(t, &authtest.FakeFailedSignInStore{})
	h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAdmin)
	h.NoteFailedSignIn(failingViewer, "198.51.100.9", audit.AuditViaAdmin)
	h.NoteFailedSignIn(failingAdmin, "198.51.100.10", audit.AuditViaAdmin)
	h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAPI)
	h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAdmin)
	h.Settle(t)

	assert.Equal(t, []authtest.RecordedFailure{
		{FailedSignIn: store.FailedSignIn{UserID: 9, IP: "198.51.100.9", Via: audit.AuditViaAdmin}, Attempts: 1},
		{FailedSignIn: store.FailedSignIn{UserID: 10, IP: "198.51.100.9", Via: audit.AuditViaAdmin}, Attempts: 1},
		{FailedSignIn: store.FailedSignIn{UserID: 9, IP: "198.51.100.10", Via: audit.AuditViaAdmin}, Attempts: 1},
		{FailedSignIn: store.FailedSignIn{UserID: 9, IP: "198.51.100.9", Via: audit.AuditViaAPI}, Attempts: 1},
	}, h.Store.Recorded())
}

func TestFailedSignIns_DriversAreNotRecorded(t *testing.T) {
	h := authtest.NewRecorderHarness(t, &authtest.FakeFailedSignInStore{})
	for _, role := range []string{model.RoleDriver, model.RoleRider, ""} {
		h.NoteFailedSignIn(&model.User{ID: 11, Role: role}, "198.51.100.9", audit.AuditViaAPI)
	}
	h.Stop()
	assert.Empty(t, h.Store.Recorded())
}

// TestFailedSignIns_FullQueueDoesNotWait: with the database not answering and
// the queue full, noting another failure returns at once, and the log says
// once how many were dropped.
// Not safe for t.Parallel(); uses global logger.
func TestFailedSignIns_FullQueueDoesNotWait(t *testing.T) {
	logs := captureLogs(t)
	store := &authtest.FakeFailedSignInStore{Hold: make(chan struct{})}
	h := authtest.NewRecorderHarness(t, store)
	fail := func() { h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAdmin) }
	fail()
	require.Eventually(t, store.Writing, 5*time.Second, time.Millisecond, "the worker waits on the first row")

	noted := make(chan struct{})
	go func() {
		defer close(noted)
		for range auth.FailedSignInQueue + 5 {
			fail()
		}
	}()
	require.Eventually(t, closed(noted), 5*time.Second, time.Millisecond, "noting a failure waited for the store")

	close(store.Hold)
	h.Settle(t)
	h.Settle(t)
	assert.Equal(t, 1, strings.Count(logs.String(), "failed sign-ins dropped"), logs.String())
	assert.Contains(t, logs.String(), "dropped=5")

	h.Stop()
	assert.Equal(t, []int{1, auth.FailedSignInQueue}, store.Attempts(), "what was queued is counted")
}

// TestFailedSignIns_Bounded: with as many windows open as the sign-in
// limiters track, a failure that would open another is dropped, and one whose
// window is open is still counted.
// Not safe for t.Parallel(); uses global logger.
func TestFailedSignIns_Bounded(t *testing.T) {
	logs := captureLogs(t)
	h := authtest.NewRecorderHarness(t, &authtest.FakeFailedSignInStore{})
	for i := range auth.MaxTrackedLogins - 1 {
		h.Windows()[store.FailedSignIn{UserID: int64(100 + i), IP: "203.0.113.5", Via: audit.AuditViaAPI}] = auth.FailedWindowOpened(feedhealthtest.HealthTestStart)
	}
	h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAdmin)
	h.NoteFailedSignIn(failingViewer, "198.51.100.9", audit.AuditViaAdmin)
	h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAdmin)
	h.Settle(t)
	assert.Contains(t, logs.String(), "dropped=1")

	h.Stop()
	want := store.FailedSignIn{UserID: 9, IP: "198.51.100.9", Via: audit.AuditViaAdmin}
	assert.Equal(t, []authtest.RecordedFailure{{FailedSignIn: want, Attempts: 1}, {FailedSignIn: want, Attempts: 1}}, h.Store.Recorded(),
		"the last window there was room for, and the count of the one that followed in it")
}

// TestFailedSignIns_WriteThatFails: a row the store refuses is logged with the
// account and the count, and the worker goes on to the next.
// Not safe for t.Parallel(); uses global logger.
func TestFailedSignIns_WriteThatFails(t *testing.T) {
	logs := captureLogs(t)
	h := authtest.NewRecorderHarness(t, &authtest.FakeFailedSignInStore{Errs: []error{errors.New("connection refused")}})
	h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAdmin)
	h.NoteFailedSignIn(failingViewer, "198.51.100.9", audit.AuditViaAdmin)
	h.Settle(t)

	assert.Contains(t, logs.String(), `level=ERROR msg="audit log: failed sign-ins not recorded" sub=9 attempts=1 error="connection refused"`)
	assert.Equal(t, []authtest.RecordedFailure{{FailedSignIn: store.FailedSignIn{UserID: 10, IP: "198.51.100.9", Via: audit.AuditViaAdmin}, Attempts: 1}}, h.Store.Recorded())
}

// TestFailedSignIns_StopFlushes: what is queued and what is counted is written
// before Stop returns.
func TestFailedSignIns_StopFlushes(t *testing.T) {
	st := &authtest.FakeFailedSignInStore{Hold: make(chan struct{})}
	h := authtest.NewRecorderHarness(t, st)
	for range 4 {
		h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAdmin)
	}
	h.NoteFailedSignIn(failingViewer, "198.51.100.9", audit.AuditViaAPI)
	require.Eventually(t, st.Writing, 5*time.Second, time.Millisecond)

	stopped := make(chan struct{})
	go func() { h.Stop(); close(stopped) }()
	require.Eventually(t, closed(h.Stopping()), 5*time.Second, time.Millisecond)
	close(st.Hold)
	<-stopped

	admin, viewer := store.FailedSignIn{UserID: 9, IP: "198.51.100.9", Via: audit.AuditViaAdmin}, store.FailedSignIn{UserID: 10, IP: "198.51.100.9", Via: audit.AuditViaAPI}
	assert.ElementsMatch(t, []authtest.RecordedFailure{{FailedSignIn: admin, Attempts: 1}, {FailedSignIn: viewer, Attempts: 1}, {FailedSignIn: admin, Attempts: 3}}, st.Recorded())
	h.Stop()
}

// TestFailedSignIns_StopIsBounded: Stop gives up on a database that does not
// answer, so it can't hold up the shutdown, and says rows were lost.
// Not safe for t.Parallel(); uses global logger.
func TestFailedSignIns_StopIsBounded(t *testing.T) {
	logs := captureLogs(t)
	store := &authtest.FakeFailedSignInStore{Hold: make(chan struct{})}
	h := authtest.NewRecorderHarness(t, store)
	h.SetFlushTimeout(10 * time.Millisecond)
	h.NoteFailedSignIn(failingAdmin, "198.51.100.9", audit.AuditViaAdmin)
	require.Eventually(t, store.Writing, 5*time.Second, time.Millisecond)

	stopped := make(chan struct{})
	go func() { h.Stop(); close(stopped) }()

	require.Eventually(t, closed(stopped), auth.FailedSignInWriteTimeout-time.Second, time.Millisecond, "Stop waited for the write")
	assert.Empty(t, store.Recorded())
	assert.Contains(t, logs.String(), "failed sign-ins lost")
}

// TestFailedSignIns_StopDuringASweep: once Stop's deadline has passed, a sweep
// under way tries no more writes, which would each fail and be logged, and the
// rows it had left are said to be lost once.
// Not safe for t.Parallel(); uses global logger.
func TestFailedSignIns_StopDuringASweep(t *testing.T) {
	logs := captureLogs(t)
	store := &authtest.FakeFailedSignInStore{}
	h := authtest.NewRecorderHarness(t, store)
	h.SetFlushTimeout(10 * time.Millisecond)
	for _, ip := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		h.NoteFailedSignIn(failingAdmin, ip, audit.AuditViaAdmin)
		h.NoteFailedSignIn(failingAdmin, ip, audit.AuditViaAdmin)
	}
	h.Settle(t)
	require.Equal(t, []int{1, 1, 1}, store.Attempts())

	// The next sweep takes these with it. Settle's last one may still be under
	// way and be that sweep, so a tick is only offered, until the write is held.
	store.Hold = make(chan struct{})
	h.Clock.Advance(auth.FailedSignInWindow)
	require.Eventually(t, func() bool {
		select {
		case h.Sweep <- time.Time{}:
		default:
		}
		return store.Tries() == 4
	}, 5*time.Second, time.Millisecond)
	h.Stop()

	assert.Equal(t, 4, store.Tries(), "the write in hand is the last")
	assert.Equal(t, 1, strings.Count(logs.String(), "failed sign-ins not recorded"))
	assert.Equal(t, 1, strings.Count(logs.String(), "failed sign-ins lost"))
}
