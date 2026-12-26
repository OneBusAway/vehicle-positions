package alertingtest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
)

// WebhookTiming checks every few milliseconds and retries almost at once.
func WebhookTiming() alerting.AlertWebhookTiming {
	return alerting.AlertWebhookTiming{
		Interval:  5 * time.Millisecond,
		Timeout:   2 * time.Second,
		Backoff:   []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		QueueSize: 100,
	}
}

// ScriptedAlerts is an alerting.AlertSource that returns what the test last
// set.
type ScriptedAlerts struct {
	mu     sync.Mutex
	alerts []alerting.AlertEntry
	err    error
	calls  int
}

// List returns the alerts or the error last set, and counts the call.
func (s *ScriptedAlerts) List(context.Context, time.Time) ([]alerting.AlertEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return slices.Clone(s.alerts), nil
}

// Set makes the next reads return alerts, or fail with err when it is set.
func (s *ScriptedAlerts) Set(err error, alerts ...alerting.AlertEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alerts, s.err = alerts, err
}

// CallCount is how many times the alerts have been read.
func (s *ScriptedAlerts) CallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// WebhookReceiver is an httptest server that records every post. The nth post
// is answered answers[n], and any after them otherwise.
type WebhookReceiver struct {
	*httptest.Server

	mu        sync.Mutex
	posts     []ReceivedPost
	answers   []int
	otherwise int
	// hold, while set, keeps each post waiting until it is closed or the
	// client gives up.
	hold chan struct{}
}

// ReceivedPost is one post as the receiver got it.
type ReceivedPost struct {
	Header http.Header
	Body   []byte
}

// NewWebhookReceiver starts a receiver and closes it when the test ends.
func NewWebhookReceiver(t *testing.T, otherwise int, answers ...int) *WebhookReceiver {
	t.Helper()
	r := &WebhookReceiver{answers: answers, otherwise: otherwise}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		status := r.otherwise
		if n := len(r.posts); n < len(r.answers) {
			status = r.answers[n]
		}
		r.posts = append(r.posts, ReceivedPost{Header: req.Header.Clone(), Body: body})
		hold := r.hold
		r.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-req.Context().Done():
				return
			}
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, http.StatusText(status))
	}))
	t.Cleanup(r.Close)
	return r
}

// HoldPosts keeps each post from now on waiting until the channel it returns
// is closed.
func (r *WebhookReceiver) HoldPosts() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hold = make(chan struct{})
	return r.hold
}

// Count is how many posts the receiver has had.
func (r *WebhookReceiver) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.posts)
}

// Post is the receiver's i-th post, from 0.
func (r *WebhookReceiver) Post(i int) ReceivedPost {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.posts[i]
}

// WaitFor waits until the receiver has had n posts.
func (r *WebhookReceiver) WaitFor(t *testing.T, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return r.Count() >= n }, 5*time.Second, time.Millisecond)
}

// Payloads decodes every post, in the order they came.
func (r *WebhookReceiver) Payloads(t *testing.T) []map[string]any {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]map[string]any, 0, len(r.posts))
	for _, p := range r.posts {
		var m map[string]any
		require.NoError(t, json.Unmarshal(p.Body, &m), string(p.Body))
		out = append(out, m)
	}
	return out
}

// LockedLogs is a log buffer the webhook's goroutines can write to while the
// test reads it.
type LockedLogs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write adds p to the log.
func (l *LockedLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// String is everything logged so far.
func (l *LockedLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// Count is how many times s has been logged.
func (l *LockedLogs) Count(s string) int { return strings.Count(l.String(), s) }

// CaptureWebhookLogs points the default logger at a LockedLogs for the rest of
// the test. Not safe for t.Parallel(); uses global logger. Called before the
// webhook starts, so the webhook stops before the logger is put back.
func CaptureWebhookLogs(t *testing.T) *LockedLogs {
	t.Helper()
	logs := &LockedLogs{}
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })
	return logs
}

// WebhookConfigAt is the webhook's settings as the server reads them with
// ALERT_WEBHOOK_URL set to url, and the other settings unset whatever the
// shell running the tests exports. A test that wants a link or a signature
// sets PublicURL or Secret on what it returns.
func WebhookConfigAt(t *testing.T, url string) alerting.AlertWebhookConfig {
	t.Helper()
	t.Setenv("ALERT_WEBHOOK_URL", url)
	t.Setenv("PUBLIC_URL", "")
	t.Setenv("ALERT_WEBHOOK_SECRET", "")
	t.Setenv("ALERT_WEBHOOK_KINDS", "")
	cfg, err := alerting.AlertWebhookConfigFromEnv()
	require.NoError(t, err)
	require.NotNil(t, cfg)
	return *cfg
}

// ConfigFor is the webhook's settings for posting to r.
func ConfigFor(t *testing.T, r *WebhookReceiver) alerting.AlertWebhookConfig {
	t.Helper()
	return WebhookConfigAt(t, r.URL+"/hook")
}

// WebhookAlert is a kind alert on bus-7's trip 7 on route R1, since two
// minutes into the trip.
func WebhookAlert(kind string) alerting.AlertEntry {
	return Alert(kind, AlertT0.Add(2*time.Minute), AlertTrip("bus-7", AlertT0), AlertT0.Add(6*time.Minute))
}
