package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type startedAttemptCall struct {
	attemptKey string
	outboxID   int64
	startedAt  time.Time
	hasDL      bool
}

type completedAttemptCall struct {
	completion WebhookAttemptCompletion
	ctxErr     error
	hasDL      bool
}

type attemptRecordingStore struct {
	AlertWebhookStore

	mu        sync.Mutex
	started   []startedAttemptCall
	completed []completedAttemptCall
	delivered int
	failed    int

	startHook    func(ctx context.Context, attemptKey string, outboxID int64, startedAt time.Time) error
	completeHook func(ctx context.Context, c WebhookAttemptCompletion) error
}

func (s *attemptRecordingStore) StartAlertWebhookAttempt(ctx context.Context, attemptKey string, outboxID int64, startedAt time.Time) (WebhookAttempt, error) {
	_, hasDL := ctx.Deadline()
	s.mu.Lock()
	s.started = append(s.started, startedAttemptCall{
		attemptKey: attemptKey,
		outboxID:   outboxID,
		startedAt:  startedAt,
		hasDL:      hasDL,
	})
	hook := s.startHook
	s.mu.Unlock()

	if hook != nil {
		if err := hook(ctx, attemptKey, outboxID, startedAt); err != nil {
			return WebhookAttempt{}, err
		}
	}
	return WebhookAttempt{
		AttemptKey: attemptKey,
		OutboxID:   outboxID,
		StartedAt:  startedAt,
		Outcome:    WebhookAttemptInProgress,
	}, nil
}

func (s *attemptRecordingStore) CompleteAlertWebhookAttempt(ctx context.Context, c WebhookAttemptCompletion) (WebhookAttempt, error) {
	_, hasDL := ctx.Deadline()
	s.mu.Lock()
	s.completed = append(s.completed, completedAttemptCall{
		completion: c,
		ctxErr:     ctx.Err(),
		hasDL:      hasDL,
	})
	hook := s.completeHook
	s.mu.Unlock()

	if hook != nil {
		if err := hook(ctx, c); err != nil {
			return WebhookAttempt{}, err
		}
	}
	return WebhookAttempt{
		AttemptKey:        c.AttemptKey,
		CompletedAt:       &c.CompletedAt,
		DurationMs:        &c.DurationMs,
		HTTPStatus:        c.HTTPStatus,
		Outcome:           c.Outcome,
		FailureReason:     c.FailureReason,
		RetryAfterMs:      c.RetryAfterMs,
		RetryAfterClamped: c.RetryAfterClamped,
		RetryDecision:     c.RetryDecision,
		NextAttemptAt:     c.NextAttemptAt,
	}, nil
}

func (s *attemptRecordingStore) MarkAlertWebhookDelivered(context.Context, int64, time.Time, int) error {
	s.mu.Lock()
	s.delivered++
	s.mu.Unlock()
	return nil
}

func (s *attemptRecordingStore) FailAlertWebhookAttempt(context.Context, int64, time.Time, int, int, string) error {
	s.mu.Lock()
	s.failed++
	s.mu.Unlock()
	return nil
}

func (*attemptRecordingStore) HasPendingAlertWebhook(context.Context, string, int64, string, time.Time) (bool, error) {
	return false, nil
}

func (*attemptRecordingStore) ClaimPendingAlertWebhooks(context.Context, time.Time, int) ([]WebhookOutboxEntry, error) {
	return nil, nil
}

func (*attemptRecordingStore) ReleaseClaimedAlertWebhooks(context.Context, []int64, time.Time) error {
	return nil
}

func (*attemptRecordingStore) ListOpenAlertHistory(context.Context) ([]OpenAlertRecord, error) {
	return nil, nil
}

func (*attemptRecordingStore) ListUnsentClearedAlertHistory(context.Context) ([]ClearedAlertRecord, error) {
	return nil, nil
}

func (s *attemptRecordingStore) snapshot() ([]startedAttemptCall, []completedAttemptCall) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := append([]startedAttemptCall(nil), s.started...)
	co := append([]completedAttemptCall(nil), s.completed...)
	return st, co
}

func testWebhookEvent(id string, outboxID int64, attempts int) alertWebhookEvent {
	return alertWebhookEvent{
		key:       alertKey{kind: AlertQuiet, tripID: 101},
		outboxID:  outboxID,
		attempts:  attempts,
		createdAt: time.Now().UTC(),
		payload: alertWebhookPayload{
			ID:     id,
			Event:  alertRaised,
			Kind:   AlertQuiet,
			TripID: 101,
		},
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestAlertWebhook_AttemptRecording_SuccessAndDistinctKeysAcrossRetries(t *testing.T) {
	var (
		mu       sync.Mutex
		eventIDs []string
		callNum  int
		readErr  error
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		var decoded map[string]any
		if err == nil {
			err = json.Unmarshal(body, &decoded)
		}

		mu.Lock()
		if err != nil && readErr == nil {
			readErr = err
		}
		if id, ok := decoded["id"].(string); ok {
			eventIDs = append(eventIDs, id)
		}
		callNum++
		n := callNum
		mu.Unlock()

		if n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	store := &attemptRecordingStore{}
	timing := AlertWebhookTiming{
		Timeout:     time.Second,
		Backoff:     []time.Duration{time.Millisecond, time.Millisecond},
		MaxAttempts: 5,
	}
	h := newTestDeliveryWebhook(t, server.URL, timing, store)

	// First round: 2 inline failures (503) followed by 1 success (204).
	res := h.deliverWithOutbox(testWebhookEvent("evt-stable-1", 42, 0).payload, 0, true, 42)
	require.NoError(t, res.err)
	assert.Equal(t, 3, res.attempts)

	// Simulate a later durable claim for a new outbox attempt on the same event ID.
	res2 := h.deliverWithOutbox(testWebhookEvent("evt-stable-1", 42, 3).payload, 3, true, 42)
	require.NoError(t, res2.err)
	assert.Equal(t, 4, res2.attempts)

	mu.Lock()
	require.NoError(t, readErr)
	assert.Equal(t, []string{"evt-stable-1", "evt-stable-1", "evt-stable-1", "evt-stable-1"}, eventIDs)
	mu.Unlock()

	started, completed := store.snapshot()
	require.Len(t, started, 4)
	require.Len(t, completed, 4)

	seenKeys := make(map[string]struct{}, 4)
	for i := range started {
		assert.Equal(t, int64(42), started[i].outboxID)
		assert.True(t, started[i].hasDL)
		assert.True(t, completed[i].hasDL)
		assert.Equal(t, started[i].attemptKey, completed[i].completion.AttemptKey)
		assert.NotContains(t, seenKeys, started[i].attemptKey)
		seenKeys[started[i].attemptKey] = struct{}{}
		assert.False(t, completed[i].completion.CompletedAt.Before(started[i].startedAt))
		assert.GreaterOrEqual(t, completed[i].completion.DurationMs, int64(0))
		assert.Nil(t, completed[i].completion.NextAttemptAt)
	}

	for _, idx := range []int{0, 1} {
		c := completed[idx].completion
		assert.Equal(t, WebhookAttemptFailed, c.Outcome)
		require.NotNil(t, c.HTTPStatus)
		assert.Equal(t, http.StatusServiceUnavailable, *c.HTTPStatus)
		assert.Equal(t, WebhookFailureHTTP5xx, c.FailureReason)
		assert.Empty(t, c.RetryDecision)
		assert.Nil(t, c.RetryAfterMs)
		assert.False(t, c.RetryAfterClamped)
	}
	for _, idx := range []int{2, 3} {
		c := completed[idx].completion
		assert.Equal(t, WebhookAttemptSucceeded, c.Outcome)
		require.NotNil(t, c.HTTPStatus)
		assert.Equal(t, http.StatusNoContent, *c.HTTPStatus)
		assert.Empty(t, c.FailureReason)
		assert.Equal(t, WebhookRetryDecisionNone, c.RetryDecision)
		assert.Nil(t, c.RetryAfterMs)
		assert.False(t, c.RetryAfterClamped)
	}
}

func TestAlertWebhook_AttemptRecording_DurationExcludesDBWriteLatency(t *testing.T) {
	var startElapsed time.Duration
	store := &attemptRecordingStore{
		startHook: func(context.Context, string, int64, time.Time) error {
			t0 := time.Now()
			timer := time.NewTimer(50 * time.Millisecond)
			defer timer.Stop()
			<-timer.C
			startElapsed = time.Since(t0)
			return nil
		},
	}
	h := newTestDeliveryWebhook(t, "http://example.com/hook", AlertWebhookTiming{Timeout: time.Second}, store)
	h.client = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusNoContent,
				Body:       io.NopCloser(stringsReader("")),
			}, nil
		}),
	}

	res := h.deliverWithOutbox(testWebhookEvent("evt-dur", 77, 0).payload, 0, true, 77)
	require.NoError(t, res.err)

	started, completed := store.snapshot()
	require.Len(t, started, 1)
	require.Len(t, completed, 1)
	assert.Less(t, completed[0].completion.DurationMs, startElapsed.Milliseconds())
	assert.False(t, completed[0].completion.CompletedAt.Before(started[0].startedAt))
}

func TestAlertWebhook_AttemptRecording_FailureCategories(t *testing.T) {
	t.Run("http statuses", func(t *testing.T) {
		cases := []struct {
			name   string
			status int
			want   string
		}{
			{name: "redirect", status: http.StatusFound, want: WebhookFailureRedirect},
			{name: "rate_limited", status: http.StatusTooManyRequests, want: WebhookFailureRateLimited},
			{name: "http_4xx", status: http.StatusBadRequest, want: WebhookFailureHTTP4xx},
			{name: "http_5xx", status: http.StatusInternalServerError, want: WebhookFailureHTTP5xx},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(tc.status)
				}))
				defer server.Close()

				store := &attemptRecordingStore{}
				h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second, MaxAttempts: 1}, store)
				res := h.deliverWithOutbox(testWebhookEvent("evt-"+tc.name, 10, 0).payload, 0, true, 10)
				require.Error(t, res.err)

				_, completed := store.snapshot()
				require.Len(t, completed, 1)
				c := completed[0].completion
				assert.Equal(t, WebhookAttemptFailed, c.Outcome)
				require.NotNil(t, c.HTTPStatus)
				assert.Equal(t, tc.status, *c.HTTPStatus)
				assert.Equal(t, tc.want, c.FailureReason)
				assert.Empty(t, c.RetryDecision)
			})
		}
	})

	t.Run("transport and url failures", func(t *testing.T) {
		t.Run("url", func(t *testing.T) {
			store := &attemptRecordingStore{}
			h := newTestDeliveryWebhook(t, "http://example.com/hook", AlertWebhookTiming{Timeout: time.Second, MaxAttempts: 1}, store)
			h.cfg.url = "http://[invalid"

			res := h.deliverWithOutbox(testWebhookEvent("evt-url", 11, 0).payload, 0, true, 11)
			require.Error(t, res.err)

			_, completed := store.snapshot()
			require.Len(t, completed, 1)
			assert.Nil(t, completed[0].completion.HTTPStatus)
			assert.Equal(t, WebhookFailureURL, completed[0].completion.FailureReason)
		})

		t.Run("timeout", func(t *testing.T) {
			unblock := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-r.Context().Done():
				case <-unblock:
				}
			}))
			defer server.Close()
			defer close(unblock)

			store := &attemptRecordingStore{}
			h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: 30 * time.Millisecond, MaxAttempts: 1}, store)
			h.client = &http.Client{Timeout: 30 * time.Millisecond}

			res := h.deliverWithOutbox(testWebhookEvent("evt-to", 12, 0).payload, 0, true, 12)
			require.Error(t, res.err)

			_, completed := store.snapshot()
			require.Len(t, completed, 1)
			assert.Nil(t, completed[0].completion.HTTPStatus)
			assert.Equal(t, WebhookFailureTimeout, completed[0].completion.FailureReason)
		})

		t.Run("connect", func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
			closedURL := server.URL
			server.Close()

			store := &attemptRecordingStore{}
			h := newTestDeliveryWebhook(t, closedURL, AlertWebhookTiming{Timeout: time.Second, MaxAttempts: 1}, store)
			res := h.deliverWithOutbox(testWebhookEvent("evt-conn", 13, 0).payload, 0, true, 13)
			require.Error(t, res.err)

			_, completed := store.snapshot()
			require.Len(t, completed, 1)
			assert.Nil(t, completed[0].completion.HTTPStatus)
			assert.Equal(t, WebhookFailureConnect, completed[0].completion.FailureReason)
		})

		t.Run("tls", func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()

			store := &attemptRecordingStore{}
			h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second, MaxAttempts: 1}, store)
			res := h.deliverWithOutbox(testWebhookEvent("evt-tls", 14, 0).payload, 0, true, 14)
			require.Error(t, res.err)

			_, completed := store.snapshot()
			require.Len(t, completed, 1)
			assert.Nil(t, completed[0].completion.HTTPStatus)
			assert.Equal(t, WebhookFailureTLS, completed[0].completion.FailureReason)
		})

		t.Run("invalid_response", func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer ln.Close()
			go func() {
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					_, _ = conn.Write([]byte("NOT_HTTP\r\n\r\n"))
					_ = conn.Close()
				}
			}()

			store := &attemptRecordingStore{}
			h := newTestDeliveryWebhook(t, "http://"+ln.Addr().String(), AlertWebhookTiming{Timeout: time.Second, MaxAttempts: 1}, store)
			res := h.deliverWithOutbox(testWebhookEvent("evt-inv", 15, 0).payload, 0, true, 15)
			require.Error(t, res.err)

			_, completed := store.snapshot()
			require.Len(t, completed, 1)
			assert.Nil(t, completed[0].completion.HTTPStatus)
			assert.Equal(t, WebhookFailureInvalidResponse, completed[0].completion.FailureReason)
		})

		t.Run("canceled dial records canceled while preserving legacy noAnswer error", func(t *testing.T) {
			store := &attemptRecordingStore{}
			h := newTestDeliveryWebhook(t, "http://example.com/hook", AlertWebhookTiming{Timeout: time.Second, MaxAttempts: 1}, store)
			h.client = &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: context.Canceled}
				}),
			}

			res := h.deliverWithOutbox(testWebhookEvent("evt-dial-cancel", 16, 0).payload, 0, true, 16)
			require.Error(t, res.err)

			var failure *webhookFailure
			require.ErrorAs(t, res.err, &failure)
			assert.Equal(t, "connect", failure.reason)
			assert.Equal(t, "Could not connect to test", failure.plain)

			_, completed := store.snapshot()
			require.Len(t, completed, 1)
			assert.Nil(t, completed[0].completion.HTTPStatus)
			assert.Equal(t, WebhookFailureCanceled, completed[0].completion.FailureReason)
		})
	})
}

func TestParseRetryAfterResult_ClampingBoundaries(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	maxDelay := 24 * time.Hour

	cases := []struct {
		name        string
		value       string
		wantDelay   time.Duration
		wantPresent bool
		wantClamped bool
	}{
		{name: "missing", value: "", wantDelay: 0, wantPresent: false, wantClamped: false},
		{name: "invalid", value: "abc", wantDelay: 0, wantPresent: false, wantClamped: false},
		{name: "negative", value: "-5", wantDelay: 0, wantPresent: false, wantClamped: false},
		{name: "zero", value: "0", wantDelay: 0, wantPresent: true, wantClamped: false},
		{name: "past date", value: now.Add(-time.Minute).Format(http.TimeFormat), wantDelay: 0, wantPresent: false, wantClamped: false},
		{name: "exact limit seconds", value: "86400", wantDelay: maxDelay, wantPresent: true, wantClamped: false},
		{name: "above limit seconds", value: "86401", wantDelay: maxDelay, wantPresent: true, wantClamped: true},
		{name: "overflow seconds", value: "99999999999999999999999999", wantDelay: maxDelay, wantPresent: true, wantClamped: true},
		{name: "exact limit date", value: now.Add(maxDelay).Format(http.TimeFormat), wantDelay: maxDelay, wantPresent: true, wantClamped: false},
		{name: "above limit date", value: now.Add(maxDelay + time.Minute).Format(http.TimeFormat), wantDelay: maxDelay, wantPresent: true, wantClamped: true},
		{name: "within limit date", value: now.Add(45 * time.Second).Format(http.TimeFormat), wantDelay: 45 * time.Second, wantPresent: true, wantClamped: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			delay, present, clamped := parseRetryAfterResult(tc.value, now, maxDelay)
			assert.Equal(t, tc.wantDelay, delay)
			assert.Equal(t, tc.wantPresent, present)
			assert.Equal(t, tc.wantClamped, clamped)
			assert.Equal(t, tc.wantDelay, parseRetryAfter(tc.value, now, maxDelay))
		})
	}
}

func TestAlertWebhook_AttemptRecording_RetryAfterPersistedAndSuccessClearsRetryAfter(t *testing.T) {
	t.Run("accepted zero vs missing and invalid vs exact and clamped", func(t *testing.T) {
		headers := []string{"0", "", "abc", "-5", "60", "61"}
		var idx atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			i := int(idx.Add(1)) - 1
			if hVal := headers[i]; hVal != "" {
				w.Header().Set("Retry-After", hVal)
			}
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		store := &attemptRecordingStore{}
		timing := AlertWebhookTiming{
			Timeout:       time.Second,
			MaxAttempts:   1,
			MaxRetryAfter: 60 * time.Second,
		}
		h := newTestDeliveryWebhook(t, server.URL, timing, store)

		for i := range headers {
			res := h.deliverWithOutbox(testWebhookEvent("evt-ra", int64(50+i), 0).payload, 0, true, int64(50+i))
			require.Error(t, res.err)
			if i == 0 {
				// Retry-After: 0 is accepted as RetryAfterMs=0, but does not trigger immediate Retry-After deferral.
				assert.True(t, res.retryAt.IsZero())
			}
		}

		_, completed := store.snapshot()
		require.Len(t, completed, len(headers))

		// "0" -> present, 0ms, not clamped.
		require.NotNil(t, completed[0].completion.RetryAfterMs)
		assert.Equal(t, int64(0), *completed[0].completion.RetryAfterMs)
		assert.False(t, completed[0].completion.RetryAfterClamped)

		// "", "abc", "-5" -> absent.
		for _, i := range []int{1, 2, 3} {
			assert.Nil(t, completed[i].completion.RetryAfterMs)
			assert.False(t, completed[i].completion.RetryAfterClamped)
		}

		// "60" -> exact limit, not clamped.
		require.NotNil(t, completed[4].completion.RetryAfterMs)
		assert.Equal(t, int64(60000), *completed[4].completion.RetryAfterMs)
		assert.False(t, completed[4].completion.RetryAfterClamped)

		// "61" -> above limit, clamped.
		require.NotNil(t, completed[5].completion.RetryAfterMs)
		assert.Equal(t, int64(60000), *completed[5].completion.RetryAfterMs)
		assert.True(t, completed[5].completion.RetryAfterClamped)
	})

	t.Run("success never attaches retry-after metadata", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		store := &attemptRecordingStore{}
		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second}, store)
		res := h.deliverWithOutbox(testWebhookEvent("evt-ra-ok", 59, 0).payload, 0, true, 59)
		require.NoError(t, res.err)

		_, completed := store.snapshot()
		require.Len(t, completed, 1)
		assert.Equal(t, WebhookAttemptSucceeded, completed[0].completion.Outcome)
		assert.Nil(t, completed[0].completion.RetryAfterMs)
		assert.False(t, completed[0].completion.RetryAfterClamped)
		assert.Empty(t, completed[0].completion.FailureReason)
	})
}

func TestAlertWebhook_AttemptRecording_FailureIsolationAndBudgetExhaustion(t *testing.T) {
	t.Run("start and complete errors do not affect HTTP delivery or counts", func(t *testing.T) {
		var posts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()

		store := &attemptRecordingStore{
			startHook: func(context.Context, string, int64, time.Time) error {
				return errors.New("start failed")
			},
		}
		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second}, store)
		res := h.deliverWithOutbox(testWebhookEvent("evt-start-err", 61, 0).payload, 0, true, 61)
		require.NoError(t, res.err)
		assert.Equal(t, int32(1), posts.Load())
		assert.Equal(t, uint64(1), h.attemptCount.Load())

		_, completed := store.snapshot()
		assert.Empty(t, completed, "skip completion when start failed")

		store.mu.Lock()
		store.startHook = nil
		store.completeHook = func(context.Context, WebhookAttemptCompletion) error {
			return errors.New("complete failed")
		}
		store.mu.Unlock()

		res2 := h.deliverWithOutbox(testWebhookEvent("evt-comp-err", 62, 0).payload, 0, true, 62)
		require.NoError(t, res2.err)
		assert.Equal(t, int32(2), posts.Load())
		assert.Equal(t, uint64(2), h.attemptCount.Load())
	})

	t.Run("start timeout waiting on ctx.Done skips completion without affecting HTTP", func(t *testing.T) {
		var posts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()

		store := &attemptRecordingStore{
			startHook: func(ctx context.Context, _ string, _ int64, _ time.Time) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}
		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second}, store)
		res := h.deliverWithOutbox(testWebhookEvent("evt-start-timeout", 63, 0).payload, 0, true, 63)
		require.NoError(t, res.err)
		assert.Equal(t, int32(1), posts.Load())
		assert.Equal(t, uint64(1), h.attemptCount.Load())

		started, completed := store.snapshot()
		assert.Len(t, started, 1)
		assert.Empty(t, completed)
	})

	t.Run("complete timeout exhausts cumulative budget and skips later attempts metadata", func(t *testing.T) {
		var posts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := posts.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()

		store := &attemptRecordingStore{
			completeHook: func(ctx context.Context, _ WebhookAttemptCompletion) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}
		timing := AlertWebhookTiming{
			Timeout:     time.Second,
			Backoff:     []time.Duration{time.Millisecond},
			MaxAttempts: 3,
		}
		h := newTestDeliveryWebhook(t, server.URL, timing, store)
		res := h.deliverWithOutbox(testWebhookEvent("evt-budget", 64, 0).payload, 0, true, 64)
		require.NoError(t, res.err)
		assert.Equal(t, int32(2), posts.Load())
		assert.Equal(t, uint64(2), h.attemptCount.Load())

		started, completed := store.snapshot()
		assert.Len(t, started, 1, "second attempt skips start once cumulative budget is exhausted")
		assert.Len(t, completed, 1)
	})

	t.Run("sendTest and memory-only events create no history", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()

		store := &attemptRecordingStore{}
		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second}, store)

		testRes := h.sendTest()
		assert.Equal(t, http.StatusNoContent, testRes.Status)

		memRes := h.deliverWithOutbox(testWebhookEvent("evt-mem", 0, 0).payload, 0, false, 0)
		require.NoError(t, memRes.err)

		memWithDurableFlag := h.deliverWithOutbox(testWebhookEvent("evt-mem2", 0, 0).payload, 0, true, 0)
		require.NoError(t, memWithDurableFlag.err)

		started, completed := store.snapshot()
		assert.Empty(t, started)
		assert.Empty(t, completed)
	})

	t.Run("pre-loop encode failure creates no HTTP call or attempt row", func(t *testing.T) {
		var posts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()

		store := &attemptRecordingStore{}
		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second}, store)
		badPayload := testWebhookEvent("evt-enc", 65, 0).payload
		badPayload.Since = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)

		res := h.deliverWithOutbox(badPayload, 0, true, 65)
		require.Error(t, res.err)
		assert.Zero(t, posts.Load())
		assert.Zero(t, h.attemptCount.Load())

		started, completed := store.snapshot()
		assert.Empty(t, started)
		assert.Empty(t, completed)
	})
}

func TestAlertWebhook_AttemptRecording_CancellationAndBoundedCompletion(t *testing.T) {
	t.Run("cancel after 2xx response still records succeeded with non-canceled bounded context", func(t *testing.T) {
		httpDone := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
			close(httpDone)
		}))
		defer server.Close()

		store := &attemptRecordingStore{}
		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second}, store)

		origTransport := h.client.Transport
		if origTransport == nil {
			origTransport = http.DefaultTransport
		}
		h.client = &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				resp, err := origTransport.RoundTrip(req)
				h.cancel()
				return resp, err
			}),
		}

		res := h.deliverWithOutbox(testWebhookEvent("evt-cancel-after", 81, 0).payload, 0, true, 81)
		require.NoError(t, res.err)
		select {
		case <-httpDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for HTTP handler")
		}

		_, completed := store.snapshot()
		require.Len(t, completed, 1)
		assert.NoError(t, completed[0].ctxErr, "completion context must be detached from h.ctx cancellation")
		assert.True(t, completed[0].hasDL, "completion context must have a bounded deadline")
		assert.Equal(t, WebhookAttemptSucceeded, completed[0].completion.Outcome)
		assert.Equal(t, WebhookRetryDecisionNone, completed[0].completion.RetryDecision)
	})

	t.Run("cancel in-flight post records canceled failure and preserves legacy error", func(t *testing.T) {
		inFlight := make(chan struct{})
		unblock := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(inFlight)
			select {
			case <-r.Context().Done():
			case <-unblock:
			}
		}))
		defer server.Close()
		defer close(unblock)

		store := &attemptRecordingStore{}
		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second, MaxAttempts: 1}, store)

		done := make(chan webhookDeliveryResult, 1)
		go func() {
			done <- h.deliverWithOutbox(testWebhookEvent("evt-cancel-flight", 82, 0).payload, 0, true, 82)
		}()

		select {
		case <-inFlight:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for in-flight HTTP request")
		}
		h.cancel()

		var res webhookDeliveryResult
		select {
		case res = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for deliverWithOutbox to return")
		}
		require.Error(t, res.err)

		var failure *webhookFailure
		require.ErrorAs(t, res.err, &failure)
		assert.Empty(t, failure.reason)
		assert.Equal(t, "No valid HTTP answer", failure.plain)
		assert.Equal(t, "no valid HTTP answer", failure.Error())

		_, completed := store.snapshot()
		require.Len(t, completed, 1)
		assert.NoError(t, completed[0].ctxErr, "completion context must survive h.ctx cancel")
		assert.True(t, completed[0].hasDL)
		assert.Equal(t, WebhookAttemptFailed, completed[0].completion.Outcome)
		assert.Nil(t, completed[0].completion.HTTPStatus)
		assert.Equal(t, WebhookFailureCanceled, completed[0].completion.FailureReason)
	})
}

func TestAlertWebhook_AttemptRecording_SendQueuedIntegration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	store := &attemptRecordingStore{}
	h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second, Interval: 50 * time.Millisecond}, store)
	close(h.checkDone)

	sendDone := make(chan struct{})
	go func() {
		defer close(sendDone)
		h.sendQueued()
	}()
	defer func() {
		h.cancel()
		select {
		case <-sendDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for sendQueued to exit")
		}
	}()

	h.mu.Lock()
	h.queue = append(h.queue,
		testWebhookEvent("evt-q-durable", 91, 0),
		testWebhookEvent("evt-q-memory", 0, 0),
	)
	h.mu.Unlock()

	h.Wake()
	require.Eventually(t, func() bool {
		store.mu.Lock()
		d := store.delivered
		store.mu.Unlock()
		return d == 1 && h.attemptCount.Load() == 2
	}, 2*time.Second, 10*time.Millisecond)

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer drainCancel()
	require.NoError(t, h.Drain(drainCtx))

	started, completed := store.snapshot()
	require.Len(t, started, 1)
	require.Len(t, completed, 1)
	assert.Equal(t, int64(91), started[0].outboxID)
	assert.Equal(t, WebhookAttemptSucceeded, completed[0].completion.Outcome)
}

func stringsReader(s string) io.Reader {
	return &sliceReader{s: s}
}

type sliceReader struct {
	s string
	i int
}

func (r *sliceReader) Read(p []byte) (int, error) {
	if r.i >= len(r.s) {
		return 0, io.EOF
	}
	n := copy(p, r.s[r.i:])
	r.i += n
	return n, nil
}
