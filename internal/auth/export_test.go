package auth

import (
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// The tests that use authtest are in package auth_test, because authtest
// imports this package. These are the parts of auth they read that nothing
// else does.

const (
	LoginIPLimit    = loginIPLimit
	LoginEmailLimit = loginEmailLimit
	RefreshIPLimit  = refreshIPLimit

	MaxTrackedLogins = maxTrackedLogins
	MaxPasswordBytes = maxPasswordBytes

	InvalidRefreshTokenMessage = invalidRefreshTokenMessage
	IssuedAtClaim              = issuedAtClaim

	FailedSignInWindow       = failedSignInWindow
	FailedSignInQueue        = failedSignInQueue
	FailedSignInWriteTimeout = failedSignInWriteTimeout
)

// TokenIssuedAt is tokenIssuedAt.
var TokenIssuedAt = tokenIssuedAt

// FailedWindow is the window one failed sign-in opened.
type FailedWindow = failedWindow

// FailedWindowOpened is a window opened at opened.
func FailedWindowOpened(opened time.Time) *FailedWindow { return &failedWindow{opened: opened} }

// Windows is the windows the recorder holds open. They belong to its worker,
// so a test reads them only while the worker is idle.
func (r *FailedSignInRecorder) Windows() map[store.FailedSignIn]*FailedWindow { return r.windows }

// SetFlushTimeout is how long Stop waits for what is still being written.
func (r *FailedSignInRecorder) SetFlushTimeout(d time.Duration) { r.flushTimeout = d }

// Stopping is closed once Stop has been called.
func (r *FailedSignInRecorder) Stopping() <-chan struct{} { return r.stop }
