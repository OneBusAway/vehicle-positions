package admintest

import (
	"net/http/httptest"
	"time"
)

// DeadlineRecorder is a response writer that takes a write deadline, as the
// server's own does, and remembers the one it was given.
type DeadlineRecorder struct {
	*httptest.ResponseRecorder
	Deadline time.Time
}

func (d *DeadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.Deadline = t
	return nil
}
