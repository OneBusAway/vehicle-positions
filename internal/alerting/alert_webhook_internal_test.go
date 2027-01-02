package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// TestAheadWords says a bunched vehicle's gap and its stop's headway to the
// second. In whole minutes, a vehicle 1 min 50 s behind on a route every
// 7 min 30 s read "1 min behind, every 7 min", and one 40 s behind "40s".
func TestAheadWords(t *testing.T) {
	tests := []struct {
		name  string
		ahead AlertAhead
		want  string
	}{
		{"a gap and a headway to the second", AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: 110, ScheduledGapS: 450}, "1 min 50 s behind Bus 12, every 7 min 30 s"},
		{"under a minute", AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: 40, ScheduledGapS: 300}, "40 s behind Bus 12, every 5 min"},
		{"level with the vehicle ahead", AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: 0, ScheduledGapS: 600}, "0 s behind Bus 12, every 10 min"},
		{"whole minutes", AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: 120, ScheduledGapS: 600}, "2 min behind Bus 12, every 10 min"},
		{"a vehicle ahead with no label", AlertAhead{VehicleID: "bus-12", SpacingS: 75, ScheduledGapS: 600}, "1 min 15 s behind bus-12, every 10 min"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, AheadWords(&tc.ahead))
		})
	}
}

func TestAlertWebhookConfigFromEnv(t *testing.T) {
	const slack = "https://hooks.slack.com/services/T000/B000/XyZ0webhookToken"
	tests := []struct {
		name      string
		url       string
		secret    string
		kinds     string
		publicURL string
		want      *AlertWebhookConfig
		err       string
	}{
		{name: "unset is off", want: nil},
		{name: "unset is off, secret and all", secret: "s", publicURL: "https://tracker.example.org", want: nil},
		{name: "slack", url: slack, want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com"}},
		{name: "spaces trimmed", url: "  " + slack + " ", want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com"}},
		{name: "blank kinds sends every kind", url: slack, kinds: "  ", want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com"}},
		{name: "kinds trimmed and deduplicated", url: slack, kinds: "quiet, not_moving, off_route,not_started,bunched, quiet ",
			want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com", kinds: map[string]struct{}{
				AlertQuiet: {}, AlertNotMoving: {}, AlertOffRoute: {}, AlertNotStarted: {}, AlertBunched: {},
			}}},
		{name: "unknown kind", url: slack, kinds: "quiet,XyZ0webhookToken", err: "ALERT_WEBHOOK_KINDS must contain comma-separated alert kinds: quiet, not_moving, off_route, not_started, bunched"},
		{name: "empty kind", url: slack, kinds: "quiet,", err: "ALERT_WEBHOOK_KINDS must contain comma-separated alert kinds: quiet, not_moving, off_route, not_started, bunched"},
		{name: "kinds ignored with the webhook off", kinds: "unknown", want: nil},
		{name: "plain http with a port", url: "http://10.0.0.5:9000/hook", want: &AlertWebhookConfig{url: "http://10.0.0.5:9000/hook", Host: "10.0.0.5:9000"}},
		{name: "signed", url: slack, secret: "webhook-signing-secret",
			want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com", Secret: []byte("webhook-signing-secret")}},
		{name: "google chat is sent text only", url: "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t",
			want: &AlertWebhookConfig{url: "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t", Host: "chat.googleapis.com", TextOnly: true}},
		{name: "public URL", url: slack, publicURL: "https://tracker.example.org/",
			want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com", PublicURL: "https://tracker.example.org"}},
		{name: "public URL with a path", url: slack, publicURL: " https://example.org/fleet/ ",
			want: &AlertWebhookConfig{url: slack, Host: "hooks.slack.com", PublicURL: "https://example.org/fleet"}},

		{name: "not http", url: "ftp://hooks.example.org/XyZ0webhookToken", err: "ALERT_WEBHOOK_URL must start with http:// or https://"},
		{name: "no scheme", url: "hooks.slack.com/services/T000/B000/XyZ0webhookToken", err: "ALERT_WEBHOOK_URL must start with http:// or https://"},
		{name: "no host", url: "https:///services/T000/B000/XyZ0webhookToken", err: "ALERT_WEBHOOK_URL has no host"},
		{name: "unparseable", url: "https://[::1/XyZ0webhookToken", err: "ALERT_WEBHOOK_URL is not a valid URL"},
		{name: "public URL not http", url: slack, publicURL: "tracker.example.org/XyZ0webhookToken", err: "PUBLIC_URL must start with http:// or https://"},
		{name: "public URL with no host", url: slack, publicURL: "https:///XyZ0webhookToken", err: "PUBLIC_URL has no host"},
		{name: "public URL with a password", url: slack, publicURL: "https://admin:XyZ0webhookToken@tracker.example.org", err: "PUBLIC_URL must not carry a username or password: it is sent in every alert"},
		{name: "public URL with a query", url: slack, publicURL: "https://tracker.example.org/?token=XyZ0webhookToken", err: "PUBLIC_URL must not have a query"},
		{name: "public URL with a fragment", url: slack, publicURL: "https://tracker.example.org/#XyZ0webhookToken", err: "PUBLIC_URL must not have a fragment"},
		{name: "public URL unparseable", url: slack, publicURL: "https://[::1/XyZ0webhookToken", err: "PUBLIC_URL is not a valid URL"},
		{name: "bad public URL with the webhook off", publicURL: "ftp://tracker.example.org/XyZ0webhookToken", err: "PUBLIC_URL must start with http:// or https://"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALERT_WEBHOOK_URL", tc.url)
			t.Setenv("ALERT_WEBHOOK_SECRET", tc.secret)
			t.Setenv("ALERT_WEBHOOK_KINDS", tc.kinds)
			t.Setenv("PUBLIC_URL", tc.publicURL)

			got, err := AlertWebhookConfigFromEnv()
			if tc.err != "" {
				// The error goes to the startup log: it names what is wrong,
				// never the value.
				assert.EqualError(t, err, tc.err)
				assert.NotContains(t, err.Error(), "XyZ0webhookToken")
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "delay seconds", value: "30", want: 30 * time.Second},
		{name: "HTTP date", value: now.Add(2 * time.Minute).Format(http.TimeFormat), want: 2 * time.Minute},
		{name: "caps at 24 hours", value: "90000", want: 24 * time.Hour},
		{name: "past date falls back", value: now.Add(-time.Minute).Format(http.TimeFormat)},
		{name: "negative falls back", value: "-2"},
		{name: "malformed falls back", value: "soon"},
		{name: "missing falls back", value: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, parseRetryAfter(tc.value, now, 24*time.Hour))
		})
	}
}

type retryDeadlineReclaimStore struct {
	retryScheduleFailureStore

	mu          sync.Mutex
	entry       WebhookOutboxEntry
	deadline    time.Time
	earlyClaims int
	delivered   bool
}

func (s *retryDeadlineReclaimStore) ClaimPendingAlertWebhooks(
	_ context.Context,
	now time.Time,
	_ int,
) ([]WebhookOutboxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.delivered {
		return nil, nil
	}
	if now.Before(s.deadline) {
		s.earlyClaims++
		if s.earlyClaims > 3 {
			return nil, nil
		}
	}
	return []WebhookOutboxEntry{s.entry}, nil
}

func (s *retryDeadlineReclaimStore) MarkAlertWebhookDelivered(
	context.Context,
	int64,
	time.Time,
	int,
) error {
	s.mu.Lock()
	s.delivered = true
	s.mu.Unlock()
	return nil
}

func TestAlertWebhookRetryDeadlineDoesNotDuplicateReclaimedOutboxRow(t *testing.T) {
	requests := make(chan time.Time, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- time.Now():
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	deadline := time.Now().Add(2 * time.Second)
	payload := alertWebhookPayload{
		ID:        "evt-retry-deadline-reclaim",
		Event:     alertRaised,
		Kind:      "quiet",
		VehicleID: "bus-1",
		TripID:    1,
		Text:      "test alert",
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	createdAt := time.Now()
	store := &retryDeadlineReclaimStore{
		entry: WebhookOutboxEntry{
			ID:        1,
			Payload:   body,
			Attempts:  1,
			CreatedAt: createdAt,
		},
		deadline: deadline,
	}

	ctx, cancel := context.WithCancel(context.Background())
	h := &alertWebhook{
		cfg:    AlertWebhookConfig{url: server.URL, Host: "test"},
		store:  store,
		client: server.Client(),
		timing: AlertWebhookTiming{
			Interval: 5 * time.Millisecond,
			Timeout:  time.Second,
			Backoff:  []time.Duration{time.Second},
		},
		ctx:        ctx,
		cancel:     cancel,
		wake:       make(chan struct{}, 1),
		checkDone:  make(chan struct{}),
		failed:     make(map[alertKey]struct{}),
		claimedIDs: make(map[int64]struct{}),
	}

	ev := alertWebhookEvent{
		outboxID:  1,
		payload:   payload,
		key:       alertKey{kind: "quiet", tripID: 1},
		attempts:  1,
		createdAt: createdAt,
	}
	h.settle(ev, webhookDeliveryResult{
		err:      errors.New("HTTP 503"),
		retryAt:  deadline,
		attempts: 1,
	})

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		h.sendQueued()
	}()
	defer func() {
		cancel()
		h.wg.Wait()
	}()

	remaining := time.Until(deadline)
	require.Greater(t, remaining, time.Duration(0))

	var sentAt time.Time
	select {
	case sentAt = <-requests:
	case <-time.After(remaining):
	}
	if sentAt.IsZero() {
		select {
		case sentAt = <-requests:
		case <-time.After(2 * time.Second):
			t.Fatal("outbox row was not sent after its retry deadline")
		}
	}
	assert.False(t, sentAt.Before(deadline), "row was sent before its retry deadline")

	select {
	case duplicateAt := <-requests:
		t.Fatalf("outbox row was sent more than once; duplicate at %v", duplicateAt)
	case <-time.After(100 * time.Millisecond):
	}

	store.mu.Lock()
	earlyClaims := store.earlyClaims
	delivered := store.delivered
	store.mu.Unlock()

	assert.GreaterOrEqual(t, earlyClaims, 2, "fake store should return the row on repeated claims")
	assert.True(t, delivered, "the outbox row should be marked delivered")
}

type retryScheduleFailureStore struct {
	AlertWebhookStore
}

func (retryScheduleFailureStore) StartAlertWebhookAttempt(context.Context, string, int64, time.Time) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (retryScheduleFailureStore) CompleteAlertWebhookAttempt(context.Context, WebhookAttemptCompletion) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (retryScheduleFailureStore) RecordAlertWebhookAttemptRetryDecision(context.Context, WebhookAttemptRetryDecision) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (retryScheduleFailureStore) FailAlertWebhookAttempt(
	context.Context,
	int64,
	time.Time,
	int,
	int,
	string,
) error {
	return errors.New("retry schedule write failed")
}

func (retryScheduleFailureStore) CountPendingAlertWebhooks(context.Context) (int, error) {
	return 0, nil
}

func (retryScheduleFailureStore) ListScheduledAlertWebhookRetries(
	context.Context,
	int,
) ([]WebhookRetrySchedule, error) {
	return nil, nil
}

func TestAlertWebhookRetryScheduleWriteFailureDoesNotExposeRetryAt(t *testing.T) {
	h := &alertWebhook{
		cfg:    AlertWebhookConfig{Host: "test"},
		store:  retryScheduleFailureStore{},
		timing: AlertWebhookTiming{Backoff: []time.Duration{time.Second}},
		failed: make(map[alertKey]struct{}),
	}

	ev := alertWebhookEvent{
		outboxID: 1,
		payload: alertWebhookPayload{
			ID:    "evt-retry-write-fail",
			Event: alertRaised,
		},
	}
	result := webhookDeliveryResult{
		err:      errors.New("HTTP 503"),
		retryAt:  time.Now().Add(time.Minute),
		attempts: 1,
	}

	h.settle(ev, result)

	h.mu.Lock()
	deadline, retained := h.retryDeadlines[ev.outboxID]
	h.mu.Unlock()

	require.True(t, retained, "failed schedule write should retain the in-memory deadline")
	assert.Equal(t, result.retryAt, deadline)

	status := h.status()
	require.NotNil(t, status.Last)
	assert.True(t, status.RetryAt.IsZero(), "failed schedule write must not expose a retry deadline")
	assert.True(t, status.Last.RetryAt.IsZero(), "last delivery must not claim the retry was scheduled")
}

func TestAlertWebhookRetryDeadlineGuardHoldsQueuedOutboxEvent(t *testing.T) {
	requests := make(chan time.Time, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- time.Now():
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	deadline := time.Now().Add(350 * time.Millisecond)

	h := &alertWebhook{
		cfg:    AlertWebhookConfig{url: server.URL, Host: "test"},
		client: server.Client(),
		timing: AlertWebhookTiming{
			Interval: 5 * time.Millisecond,
			Backoff:  []time.Duration{time.Second},
		},
		ctx:            ctx,
		cancel:         cancel,
		wake:           make(chan struct{}, 1),
		checkDone:      make(chan struct{}),
		failed:         make(map[alertKey]struct{}),
		retryDeadlines: map[int64]time.Time{1: deadline},
		queue: []alertWebhookEvent{{
			outboxID: 1,
			payload: alertWebhookPayload{
				ID:    "evt-retry-deadline-guard",
				Event: alertRaised,
			},
			key:       alertKey{kind: "quiet", tripID: 1},
			createdAt: time.Now(),
		}},
	}

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		h.sendQueued()
	}()
	defer func() {
		cancel()
		h.wg.Wait()
	}()

	select {
	case sentAt := <-requests:
		t.Fatalf("outbox event was sent before its Retry-After deadline: %v", sentAt)
	case <-time.After(100 * time.Millisecond):
	}

	select {
	case sentAt := <-requests:
		assert.False(t, sentAt.Before(deadline), "event must not be sent before its Retry-After deadline")
	case <-time.After(2 * time.Second):
		t.Fatal("outbox event was not sent after its Retry-After deadline")
	}
}

type retryAfterSignalBody struct {
	io.ReadCloser
	started chan struct{}
	once    sync.Once
}

func (b *retryAfterSignalBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	return b.ReadCloser.Read(p)
}

type retryAfterSignalTransport struct {
	next     http.RoundTripper
	bodyRead chan struct{}
}

func (t retryAfterSignalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err == nil {
		resp.Body = &retryAfterSignalBody{
			ReadCloser: resp.Body,
			started:    t.bodyRead,
		}
	}
	return resp, err
}

type retryAfterStopStore struct {
	AlertWebhookStore
	writeStarted chan struct{}
	releaseWrite chan struct{}
	retryAt      time.Time
}

func (*retryAfterStopStore) StartAlertWebhookAttempt(context.Context, string, int64, time.Time) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (*retryAfterStopStore) CompleteAlertWebhookAttempt(context.Context, WebhookAttemptCompletion) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (*retryAfterStopStore) RecordAlertWebhookAttemptRetryDecision(context.Context, WebhookAttemptRetryDecision) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (s *retryAfterStopStore) ClaimPendingAlertWebhooks(
	context.Context, time.Time, int,
) ([]WebhookOutboxEntry, error) {
	return nil, nil
}

func (s *retryAfterStopStore) FailAlertWebhookAttempt(
	ctx context.Context,
	_ int64,
	nextAttempt time.Time,
	_ int,
	_ int,
	_ string,
) error {
	select {
	case <-s.writeStarted:
	default:
		close(s.writeStarted)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.releaseWrite:
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	s.retryAt = nextAttempt
	return nil
}

func TestAlertWebhookStopDuringRetryAfterPreservesDeadline(t *testing.T) {
	responseFlushed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(responseFlushed)
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	store := &retryAfterStopStore{
		writeStarted: make(chan struct{}),
		releaseWrite: make(chan struct{}),
	}

	bodyRead := make(chan struct{})
	client := server.Client()
	client.Transport = retryAfterSignalTransport{
		next:     client.Transport,
		bodyRead: bodyRead,
	}

	h := &alertWebhook{
		cfg:        AlertWebhookConfig{url: server.URL, Host: "test"},
		store:      store,
		timing:     AlertWebhookTiming{Interval: time.Hour, Backoff: []time.Duration{time.Second}},
		client:     client,
		ctx:        ctx,
		cancel:     cancel,
		wake:       make(chan struct{}, 1),
		checkDone:  make(chan struct{}),
		failed:     make(map[alertKey]struct{}),
		claimedIDs: make(map[int64]struct{}),
		queue: []alertWebhookEvent{{
			outboxID: 1,
			payload: alertWebhookPayload{
				ID:        "evt-stop-retry-after",
				Event:     alertRaised,
				Kind:      "quiet",
				VehicleID: "bus-1",
			},
			key:       alertKey{kind: "quiet", tripID: 1},
			createdAt: time.Now(),
		}},
	}

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		h.sendQueued()
	}()

	select {
	case <-responseFlushed:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("server did not flush the 429 response")
	}

	select {
	case <-bodyRead:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("client did not start reading the flushed 429 response")
	}

	stopDone := make(chan struct{})
	go func() {
		h.Stop()
		close(stopDone)
	}()

	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		cancel()
		t.Fatal("Stop did not cancel the webhook")
	}

	select {
	case <-store.writeStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("retry schedule write did not start after Stop")
	}

	close(store.releaseWrite)

	select {
	case <-stopDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not finish")
	}

	assert.True(t, store.retryAt.After(time.Now().Add(20*time.Second)),
		"the Retry-After deadline must remain scheduled after Stop")
}

func TestAlertWebhookStatusClearsExpiredLastRetryAt(t *testing.T) {
	retryAt := time.Now().Add(-time.Second)
	storedLast := &AlertWebhookDelivery{RetryAt: retryAt}

	h := &alertWebhook{last: storedLast}
	status := h.status()

	if status.Last == nil {
		t.Fatal("expected Last delivery in status")
	}
	if !status.Last.RetryAt.IsZero() {
		t.Errorf("status Last.RetryAt = %v; want zero for expired deadline", status.Last.RetryAt)
	}
	if h.last != storedLast || !h.last.RetryAt.Equal(retryAt) {
		t.Error("status changed the stored Last delivery; it should return a cleared copy")
	}
}

type evictedOutboxStore struct {
	AlertWebhookStore

	mu            sync.Mutex
	entry         WebhookOutboxEntry
	nextAttemptAt time.Time
	leaseUntil    time.Time
	delivered     bool
	claimCount    int
	delivCount    int
	releasedIDs   []int64
	enqueueErr    error
}

func (*evictedOutboxStore) StartAlertWebhookAttempt(context.Context, string, int64, time.Time) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (*evictedOutboxStore) CompleteAlertWebhookAttempt(context.Context, WebhookAttemptCompletion) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (*evictedOutboxStore) RecordAlertWebhookAttemptRetryDecision(context.Context, WebhookAttemptRetryDecision) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (s *evictedOutboxStore) ReleaseClaimedAlertWebhooks(
	_ context.Context,
	ids []int64,
	_ time.Time,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, id := range ids {
		s.releasedIDs = append(s.releasedIDs, id)
		if id == s.entry.ID {
			s.leaseUntil = time.Time{}
		}
	}
	return nil
}

func (s *evictedOutboxStore) CountPendingAlertWebhooks(context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.delivered {
		return 0, nil
	}
	return 1, nil
}

func (s *evictedOutboxStore) ListScheduledAlertWebhookRetries(
	context.Context,
	int,
) ([]WebhookRetrySchedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.delivered && s.entry.Attempts > 0 && s.nextAttemptAt.After(time.Now()) {
		return []WebhookRetrySchedule{{ID: s.entry.ID, NextAttemptAt: s.nextAttemptAt}}, nil
	}
	return nil, nil
}

func (s *evictedOutboxStore) EnqueueAlertWebhook(
	context.Context,
	WebhookOutboxEntry,
) (int64, error) {
	return 0, s.enqueueErr
}

func (s *evictedOutboxStore) ClaimPendingAlertWebhooks(
	_ context.Context,
	now time.Time,
	_ int,
) ([]WebhookOutboxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.delivered || (!s.nextAttemptAt.IsZero() && now.Before(s.nextAttemptAt)) || (!s.leaseUntil.IsZero() && now.Before(s.leaseUntil)) {
		return nil, nil
	}
	s.claimCount++
	s.leaseUntil = now.Add(time.Hour)
	return []WebhookOutboxEntry{s.entry}, nil
}

func (s *evictedOutboxStore) HasPendingAlertWebhook(
	context.Context,
	string,
	int64,
	string,
	time.Time,
) (bool, error) {
	return false, nil
}

func (s *evictedOutboxStore) MarkAlertWebhookDelivered(
	_ context.Context,
	id int64,
	_ time.Time,
	_ int,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if id == s.entry.ID {
		s.delivered = true
		s.leaseUntil = time.Time{}
		s.delivCount++
	}
	return nil
}

func TestAlertWebhookQueueEvictionReleasesClaimedOutboxID(t *testing.T) {
	var (
		mu       sync.Mutex
		received = make(map[string]int)
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p alertWebhookPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err == nil {
			mu.Lock()
			received[p.ID]++
			mu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	const outboxID int64 = 42
	durablePayload := alertWebhookPayload{
		ID:        "evt-durable-evicted",
		Event:     alertRaised,
		Kind:      "quiet",
		VehicleID: "bus-1",
		TripID:    1,
		Text:      "durable alert",
	}
	body, err := json.Marshal(durablePayload)
	require.NoError(t, err)

	store := &evictedOutboxStore{
		entry: WebhookOutboxEntry{
			ID:        outboxID,
			Payload:   body,
			Attempts:  1,
			CreatedAt: time.Now(),
		},
		enqueueErr: errors.New("outbox unavailable"),
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := &alertWebhook{
		cfg:    AlertWebhookConfig{url: server.URL, Host: "test"},
		store:  store,
		client: server.Client(),
		timing: AlertWebhookTiming{
			Interval:  time.Hour,
			Timeout:   time.Second,
			Backoff:   []time.Duration{time.Second},
			QueueSize: 2,
		},
		ctx:        ctx,
		cancel:     cancel,
		wake:       make(chan struct{}, 1),
		checkDone:  make(chan struct{}),
		failed:     make(map[alertKey]struct{}),
		claimedIDs: make(map[int64]struct{}),
	}

	// Claim the durable outbox row so it sits at the head of the queue.
	require.True(t, h.claimPending())

	// Fill the queue to QueueSize (2), then enqueue one more item to evict it.
	h.enqueue(alertWebhookEvent{
		payload: alertWebhookPayload{ID: "evt-fallback-1", Event: alertRaised, Kind: "quiet", TripID: 2},
		key:     alertKey{kind: "quiet", tripID: 2},
	})
	h.enqueue(alertWebhookEvent{
		payload: alertWebhookPayload{ID: "evt-fallback-2", Event: alertRaised, Kind: "quiet", TripID: 3},
		key:     alertKey{kind: "quiet", tripID: 3},
	})

	h.mu.Lock()
	_, stillClaimed := h.claimedIDs[outboxID]
	queueLen := len(h.queue)
	h.mu.Unlock()
	assert.Equal(t, 2, queueLen)
	assert.False(t, stillClaimed, "evicting a durable outbox row must remove its ID from claimedIDs")

	store.mu.Lock()
	released := append([]int64(nil), store.releasedIDs...)
	store.mu.Unlock()
	assert.Equal(t, []int64{outboxID}, released, "evicting a durable outbox row must release its outbox claim")

	status := h.status()
	assert.True(t, status.RetryAt.IsZero(), "evicted lease-only row must not be reported as a scheduled retry")

	// Because eviction released the claim lease, claimPending reclaims the row immediately.
	require.True(t, h.claimPending())

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		h.sendQueued()
	}()

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer drainCancel()
	require.NoError(t, h.Drain(drainCtx))

	cancel()
	h.wg.Wait()

	mu.Lock()
	durableDeliveries := received[durablePayload.ID]
	mu.Unlock()
	assert.Equal(t, 1, durableDeliveries, "reclaimed durable row must be delivered exactly once")

	store.mu.Lock()
	delivered := store.delivered
	delivCount := store.delivCount
	claimCount := store.claimCount
	store.mu.Unlock()
	assert.True(t, delivered)
	assert.Equal(t, 1, delivCount)
	assert.Equal(t, 2, claimCount)
	assert.False(t, h.claimPending())
}

func TestAlertWebhookClaimPendingPrunesExpiredRetryDeadlines(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	future := time.Now().Add(time.Minute)
	h := &alertWebhook{
		store:      &retryAfterStopStore{},
		ctx:        ctx,
		cancel:     cancel,
		wake:       make(chan struct{}, 1),
		checkDone:  make(chan struct{}),
		failed:     make(map[alertKey]struct{}),
		claimedIDs: make(map[int64]struct{}),
		retryDeadlines: map[int64]time.Time{
			1: time.Now().Add(-time.Second),
			2: time.Now(),
			3: future,
		},
	}

	assert.False(t, h.claimPending())

	h.mu.Lock()
	_, hasExpired := h.retryDeadlines[1]
	_, hasDue := h.retryDeadlines[2]
	kept, hasFuture := h.retryDeadlines[3]
	h.mu.Unlock()

	assert.False(t, hasExpired, "expired retry deadline must be pruned")
	assert.False(t, hasDue, "deadline at or before now must be pruned")
	assert.True(t, hasFuture, "unexpired retry deadline guard must be kept")
	assert.Equal(t, future, kept)
}

type recordingFailStore struct {
	AlertWebhookStore

	mu          sync.Mutex
	failedCalls []recordedFailCall
	deliveredID int64
	deliveredAt int
}

func (*recordingFailStore) StartAlertWebhookAttempt(context.Context, string, int64, time.Time) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (*recordingFailStore) CompleteAlertWebhookAttempt(context.Context, WebhookAttemptCompletion) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (*recordingFailStore) RecordAlertWebhookAttemptRetryDecision(context.Context, WebhookAttemptRetryDecision) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

type recordedFailCall struct {
	id          int64
	nextAttempt time.Time
	attempts    int
	maxAttempts int
	lastErr     string
}

func (s *recordingFailStore) FailAlertWebhookAttempt(
	_ context.Context,
	id int64,
	nextAttempt time.Time,
	attempts int,
	maxAttempts int,
	lastErr string,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failedCalls = append(s.failedCalls, recordedFailCall{
		id:          id,
		nextAttempt: nextAttempt,
		attempts:    attempts,
		maxAttempts: maxAttempts,
		lastErr:     lastErr,
	})
	return nil
}

func (s *recordingFailStore) MarkAlertWebhookDelivered(
	_ context.Context,
	id int64,
	_ time.Time,
	attempts int,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deliveredID = id
	s.deliveredAt = attempts
	return nil
}

func (s *recordingFailStore) CountPendingAlertWebhooks(context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.failedCalls) == 0 {
		return 0, nil
	}
	last := s.failedCalls[len(s.failedCalls)-1]
	if last.attempts >= last.maxAttempts {
		return 0, nil
	}
	return 1, nil
}

func (s *recordingFailStore) ListScheduledAlertWebhookRetries(
	context.Context,
	int,
) ([]WebhookRetrySchedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.failedCalls) == 0 {
		return nil, nil
	}
	last := s.failedCalls[len(s.failedCalls)-1]
	if last.attempts >= last.maxAttempts || !last.nextAttempt.After(time.Now()) {
		return nil, nil
	}
	return []WebhookRetrySchedule{{ID: last.id, NextAttemptAt: last.nextAttempt}}, nil
}

func newTestDeliveryWebhook(t *testing.T, url string, timing AlertWebhookTiming, store AlertWebhookStore) *alertWebhook {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &alertWebhook{
		cfg:        AlertWebhookConfig{url: url, Host: "test"},
		store:      store,
		timing:     timing,
		client:     &http.Client{Timeout: time.Second},
		ctx:        ctx,
		cancel:     cancel,
		wake:       make(chan struct{}, 1),
		checkDone:  make(chan struct{}),
		failed:     make(map[alertKey]struct{}),
		claimedIDs: make(map[int64]struct{}),
	}
}

func TestAlertWebhookDurableRetrySchedule(t *testing.T) {
	payload := alertWebhookPayload{
		ID:        "evt-durable-schedule",
		Event:     alertRaised,
		Kind:      AlertQuiet,
		VehicleID: "bus-7",
		TripID:    7,
		Text:      "test alert",
	}

	t.Run("burst exhaustion on 500 schedules with future retryAt and attempts carried", func(t *testing.T) {
		var posts int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts++
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()

		store := &recordingFailStore{}
		timing := AlertWebhookTiming{
			Timeout:       time.Second,
			Backoff:       []time.Duration{time.Millisecond, time.Millisecond},
			RetrySchedule: []time.Duration{30 * time.Second, time.Minute},
			MaxAttempts:   6,
		}
		h := newTestDeliveryWebhook(t, server.URL, timing, store)

		before := time.Now()
		result := h.deliver(payload, 0, true)
		require.Error(t, result.err)
		assert.Equal(t, 3, posts)
		assert.Equal(t, 3, result.attempts)
		assert.Equal(t, uint64(3), h.attemptCount.Load())
		assert.True(t, result.retryAt.After(before.Add(29*time.Second)))

		ev := alertWebhookEvent{outboxID: 10, payload: payload, key: alertKey{kind: AlertQuiet, tripID: 7}}
		h.settle(ev, result)

		require.Len(t, store.failedCalls, 1)
		call := store.failedCalls[0]
		assert.Equal(t, int64(10), call.id)
		assert.Equal(t, 3, call.attempts)
		assert.Equal(t, 6, call.maxAttempts)
		assert.Equal(t, result.retryAt, call.nextAttempt)
		assert.Equal(t, uint64(0), h.failedCount.Load())

		status := h.status()
		assert.True(t, status.RetryAt.Equal(result.retryAt))
		require.NotNil(t, status.Last)
		assert.True(t, status.Last.RetryAt.Equal(result.retryAt))
	})

	t.Run("later claim makes one attempt and succeeds after recovery", func(t *testing.T) {
		var posts int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts++
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		store := &recordingFailStore{}
		timing := AlertWebhookTiming{
			Timeout:       time.Second,
			Backoff:       []time.Duration{time.Millisecond, time.Millisecond},
			RetrySchedule: []time.Duration{30 * time.Second},
			MaxAttempts:   6,
		}
		h := newTestDeliveryWebhook(t, server.URL, timing, store)

		result := h.deliver(payload, 3, true)
		require.NoError(t, result.err)
		assert.Equal(t, 1, posts)
		assert.Equal(t, 4, result.attempts)
		assert.True(t, result.retryAt.IsZero())

		ev := alertWebhookEvent{outboxID: 11, payload: payload, key: alertKey{kind: AlertQuiet, tripID: 7}}
		h.settle(ev, result)

		assert.Equal(t, int64(11), store.deliveredID)
		assert.Equal(t, 4, store.deliveredAt)
		assert.Equal(t, uint64(1), h.deliveredCount.Load())
	})

	t.Run("later claim clamps schedule delay and fails at cap", func(t *testing.T) {
		var posts int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts++
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer server.Close()

		store := &recordingFailStore{}
		timing := AlertWebhookTiming{
			Timeout:       time.Second,
			Backoff:       []time.Duration{time.Millisecond},
			RetrySchedule: []time.Duration{10 * time.Second, 20 * time.Second},
			MaxAttempts:   5,
		}
		h := newTestDeliveryWebhook(t, server.URL, timing, store)

		// Round with previousAttempts=4 exceeds the 2-entry schedule, so clamps to 20s.
		before := time.Now()
		res := h.deliver(payload, 3, true)
		require.Error(t, res.err)
		assert.Equal(t, 1, posts)
		assert.Equal(t, 4, res.attempts)
		assert.True(t, res.retryAt.After(before.Add(19*time.Second)))

		// Next claim reaches MaxAttempts=5, so returns unscheduled and settles as failed.
		res = h.deliver(payload, 4, true)
		require.Error(t, res.err)
		assert.Equal(t, 2, posts)
		assert.Equal(t, 5, res.attempts)
		assert.True(t, res.retryAt.IsZero())

		ev := alertWebhookEvent{outboxID: 12, payload: payload, key: alertKey{kind: AlertQuiet, tripID: 7}}
		h.settle(ev, res)

		require.Len(t, store.failedCalls, 1)
		assert.Equal(t, 5, store.failedCalls[0].attempts)
		assert.Equal(t, 5, store.failedCalls[0].maxAttempts)
		assert.Equal(t, uint64(1), h.failedCount.Load())
	})

	t.Run("Retry-After beats schedule delay on round end", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()

		timing := AlertWebhookTiming{
			Timeout:       time.Second,
			Backoff:       []time.Duration{time.Millisecond},
			RetrySchedule: []time.Duration{15 * time.Second},
			MaxAttempts:   5,
		}
		h := newTestDeliveryWebhook(t, server.URL, timing, nil)

		before := time.Now()
		res := h.deliver(payload, 2, true)
		require.Error(t, res.err)
		assert.Equal(t, 3, res.attempts)
		assert.True(t, res.retryAt.After(before.Add(119*time.Second)))
	})

	t.Run("4xx fails immediately with no schedule", func(t *testing.T) {
		var posts int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts++
			w.WriteHeader(http.StatusBadRequest)
		}))
		defer server.Close()

		timing := AlertWebhookTiming{
			Timeout:       time.Second,
			Backoff:       []time.Duration{time.Millisecond, time.Millisecond},
			RetrySchedule: []time.Duration{30 * time.Second},
			MaxAttempts:   6,
		}
		h := newTestDeliveryWebhook(t, server.URL, timing, nil)

		res := h.deliver(payload, 0, true)
		require.Error(t, res.err)
		assert.Equal(t, 1, posts)
		assert.Equal(t, 1, res.attempts)
		assert.True(t, res.retryAt.IsZero())
	})

	t.Run("non-durable events never schedule", func(t *testing.T) {
		var posts int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts++
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()

		timing := AlertWebhookTiming{
			Timeout:       time.Second,
			Backoff:       []time.Duration{time.Millisecond, time.Millisecond},
			RetrySchedule: []time.Duration{30 * time.Second},
			MaxAttempts:   10,
		}
		h := newTestDeliveryWebhook(t, server.URL, timing, nil)

		res := h.deliver(payload, 0, false)
		require.Error(t, res.err)
		assert.Equal(t, 3, posts)
		assert.Equal(t, 3, res.attempts)
		assert.True(t, res.retryAt.IsZero())
	})

	t.Run("empty RetrySchedule and non-positive MaxAttempts fall back to defaults", func(t *testing.T) {
		h := &alertWebhook{}
		assert.Equal(t, defaultWebhookRetrySchedule, h.retrySchedule())
		assert.Equal(t, defaultMaxWebhookAttempts, h.maxAttempts())
	})
}

func TestAlertWebhookSendTest(t *testing.T) {
	t.Run("success returns status, sends test payload, signs body, and leaves counters untouched", func(t *testing.T) {
		var gotBody []byte
		var gotTS, gotSig string
		var posts int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts++
			var err error
			gotBody, err = io.ReadAll(r.Body)
			require.NoError(t, err)
			gotTS = r.Header.Get(alertWebhookTimestampHeader)
			gotSig = r.Header.Get(alertWebhookSignatureHeader)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()

		store := &recordingFailStore{}
		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second}, store)
		h.cfg.Secret = []byte("test-signing-secret")

		res := h.sendTest()
		assert.Equal(t, WebhookTestResult{Status: http.StatusNoContent}, res)
		assert.Empty(t, res.Reason)
		assert.Equal(t, 1, posts)

		var decoded map[string]any
		require.NoError(t, json.Unmarshal(gotBody, &decoded))
		assert.Equal(t, "test", decoded["event"])
		assert.Equal(t, "Test post from the vehicle tracker", decoded["text"])
		id, ok := decoded["id"].(string)
		require.True(t, ok)
		_, err := uuid.Parse(id)
		assert.NoError(t, err)

		require.NotEmpty(t, gotTS)
		assert.Equal(t, "sha256="+signAlertWebhook(h.cfg.Secret, gotTS, gotBody), gotSig)

		assert.Zero(t, h.attemptCount.Load())
		assert.Zero(t, h.failedCount.Load())
		assert.Zero(t, h.deliveredCount.Load())
		assert.Nil(t, h.status().Last)
		assert.Empty(t, store.failedCalls)
	})

	t.Run("text-only host receives only text field", func(t *testing.T) {
		var gotBody []byte
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var err error
			gotBody, err = io.ReadAll(r.Body)
			require.NoError(t, err)
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second}, nil)
		h.cfg.TextOnly = true

		res := h.sendTest()
		assert.Equal(t, WebhookTestResult{Status: http.StatusOK}, res)

		var decoded map[string]any
		require.NoError(t, json.Unmarshal(gotBody, &decoded))
		assert.Equal(t, map[string]any{"text": "Test post from the vehicle tracker"}, decoded)
	})

	t.Run("400 returns status and plain reason", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
		}))
		defer server.Close()

		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second}, nil)
		res := h.sendTest()
		assert.Equal(t, http.StatusBadRequest, res.Status)
		assert.Empty(t, res.Reason)
		assert.Equal(t, "Answered 400 Bad Request", res.Plain)
		assert.Zero(t, h.attemptCount.Load())
		assert.Zero(t, h.failedCount.Load())
		assert.Nil(t, h.status().Last)
	})

	t.Run("timeout returns status 0 and non-empty plain reason", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(150 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: 30 * time.Millisecond}, nil)
		h.client = &http.Client{Timeout: 30 * time.Millisecond}

		res := h.sendTest()
		assert.Zero(t, res.Status)
		assert.Equal(t, "timeout", res.Reason)
		assert.NotEmpty(t, res.Plain)
		assert.Zero(t, h.attemptCount.Load())
		assert.Zero(t, h.failedCount.Load())
		assert.Nil(t, h.status().Last)
	})

	t.Run("refused connection returns status 0 and connect reason", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		serverURL := server.URL
		server.Close()

		h := newTestDeliveryWebhook(t, serverURL, AlertWebhookTiming{Timeout: time.Second}, nil)
		res := h.sendTest()
		assert.Zero(t, res.Status)
		assert.Equal(t, "connect", res.Reason)
		assert.True(t, strings.HasPrefix(res.Plain, "Could not connect to"), "got plain %q", res.Plain)
	})

	t.Run("untrusted TLS certificate returns status 0 and tls reason", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		h := newTestDeliveryWebhook(t, server.URL, AlertWebhookTiming{Timeout: time.Second}, nil)
		res := h.sendTest()
		assert.Zero(t, res.Status)
		assert.Equal(t, "tls", res.Reason)
		assert.Contains(t, res.Plain, "certificate")
		assert.Contains(t, res.Plain, "is not trusted")
	})

	t.Run("unusable URL returns status 0 and url reason", func(t *testing.T) {
		h := newTestDeliveryWebhook(t, "http://example.com/hook", AlertWebhookTiming{Timeout: time.Second}, nil)
		h.cfg.url = "http://[invalid"
		res := h.sendTest()
		assert.Zero(t, res.Status)
		assert.Equal(t, "url", res.Reason)
		assert.Equal(t, "The URL could not be used", res.Plain)
	})

	t.Run("nil watcher and unset webhook return clear failure", func(t *testing.T) {
		var nilWatcher *AlertWatcher
		assert.Equal(t, WebhookTestResult{Status: 0, Plain: "The webhook URL is not set"}, nilWatcher.SendTestWebhook())
		w := NewAlertWatcher(nil, DefaultAlertSettings(60))
		assert.Equal(t, WebhookTestResult{Status: 0, Plain: "The webhook URL is not set"}, w.SendTestWebhook())
	})
}

func TestAlertWebhookStatusIgnoresOtherInstanceClaimLease(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Row is claimed by another instance (leaseUntil in the future, ID not in
	// h.claimedIDs), has already had a failed attempt, and is due now.
	store := &evictedOutboxStore{
		entry: WebhookOutboxEntry{
			ID:       99,
			Attempts: 1,
		},
		leaseUntil: time.Now().Add(5 * time.Minute),
	}
	h := &alertWebhook{
		store:      store,
		ctx:        ctx,
		cancel:     cancel,
		claimedIDs: make(map[int64]struct{}),
	}

	assert.True(t, h.status().RetryAt.IsZero(), "another instance's claim lease must not be reported as RetryAt")

	// Once a real Retry-After schedule is set in next_attempt_at, status reports it.
	retryAt := time.Now().Add(10 * time.Minute)
	store.mu.Lock()
	store.nextAttemptAt = retryAt
	store.mu.Unlock()

	assert.Equal(t, retryAt, h.status().RetryAt)
}

type restartTestSource struct {
	mu     sync.Mutex
	alerts []AlertEntry
}

func (s *restartTestSource) List(context.Context, time.Time) ([]AlertEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]AlertEntry, len(s.alerts))
	copy(out, s.alerts)
	return out, nil
}

func (s *restartTestSource) set(alerts ...AlertEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alerts = alerts
}

type restartTestWebhookStore struct {
	AlertWebhookStore

	mu          sync.Mutex
	openRows    []OpenAlertRecord
	raisedID    int64
	raiseErr    error
	enqueuedIDs []int64
	clearedIDs  []int64
}

func (s *restartTestWebhookStore) ListOpenAlertHistory(context.Context) ([]OpenAlertRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]OpenAlertRecord, len(s.openRows))
	copy(out, s.openRows)
	return out, nil
}

func (*restartTestWebhookStore) ListUnsentClearedAlertHistory(context.Context) ([]ClearedAlertRecord, error) {
	return nil, nil
}

func (s *restartTestWebhookStore) RaiseAlert(_ context.Context, _ AlertEntry) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.raiseErr != nil {
		return 0, s.raiseErr
	}
	return s.raisedID, nil
}

func (s *restartTestWebhookStore) ClearAlert(_ context.Context, id int64, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearedIDs = append(s.clearedIDs, id)
	return nil
}

func (s *restartTestWebhookStore) EnqueueAlertWebhook(_ context.Context, _ WebhookOutboxEntry) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := int64(len(s.enqueuedIDs) + 1)
	s.enqueuedIDs = append(s.enqueuedIDs, id)
	return id, nil
}

func (*restartTestWebhookStore) ClaimPendingAlertWebhooks(context.Context, time.Time, int) ([]WebhookOutboxEntry, error) {
	return nil, nil
}

func (*restartTestWebhookStore) ListScheduledAlertWebhookRetries(context.Context, int) ([]WebhookRetrySchedule, error) {
	return nil, nil
}

func (*restartTestWebhookStore) CountPendingAlertWebhooks(context.Context) (int, error) {
	return 0, nil
}

func TestAlertWebhookRetryGuards_RestartCases(t *testing.T) {
	start := time.Unix(1_700_000_000, 0).UTC()
	settings := AlertSettings{QuietAfter: 5 * time.Minute}
	timing := AlertWebhookTiming{
		Interval:  time.Hour,
		Timeout:   time.Second,
		Backoff:   []time.Duration{time.Millisecond},
		QueueSize: 10,
	}

	quietAlert := AlertEntry{
		Kind:  AlertQuiet,
		Since: start.Add(-2 * time.Minute),
		Trip: model.TripSummary{
			ID:        42,
			VehicleID: "bus-42",
			RouteID:   "R1",
		},
	}

	t.Run("alert ended while down stays unknown and settle expires", func(t *testing.T) {
		source := &restartTestSource{}
		// Pre-restart row whose raised post failed has HasOutbox == false, so
		// initFromStore omits it from open/openIDs on purpose.
		store := &restartTestWebhookStore{
			openRows: []OpenAlertRecord{{
				ID:        42,
				Kind:      AlertQuiet,
				VehicleID: "bus-42",
				TripID:    42,
				RouteID:   "R1",
				RaisedAt:  start.Add(-15 * time.Minute),
				HasOutbox: false,
			}},
		}
		h := newAlertWebhookWithStoreAt(
			AlertWebhookConfig{url: "https://hooks.example.org/hook", Host: "hooks.example.org"},
			source,
			settings,
			nil,
			timing,
			store,
			start,
		)
		defer h.Stop()

		assert.True(t, h.inSettleWindow(start.Add(2*time.Minute)))
		assert.False(t, h.knowsAlertHistoryOpen(42))

		// Alert stayed off across checks through and past the settle window.
		h.check(start.Add(2 * time.Minute))
		assert.True(t, h.inSettleWindow(start.Add(2*time.Minute)))
		assert.False(t, h.knowsAlertHistoryOpen(42))

		h.check(start.Add(10 * time.Minute))
		assert.False(t, h.inSettleWindow(start.Add(10*time.Minute)))
		assert.False(t, h.knowsAlertHistoryOpen(42))
	})

	t.Run("alert still on across restart is tracked once raised again", func(t *testing.T) {
		source := &restartTestSource{}
		store := &restartTestWebhookStore{
			raisedID: 42,
			openRows: []OpenAlertRecord{{
				ID:        42,
				Kind:      AlertQuiet,
				VehicleID: "bus-42",
				TripID:    42,
				RouteID:   "R1",
				RaisedAt:  start.Add(-15 * time.Minute),
				HasOutbox: false,
			}},
		}
		h := newAlertWebhookWithStoreAt(
			AlertWebhookConfig{url: "https://hooks.example.org/hook", Host: "hooks.example.org"},
			source,
			settings,
			nil,
			timing,
			store,
			start,
		)
		defer h.Stop()

		assert.True(t, h.inSettleWindow(start.Add(time.Minute)))
		assert.False(t, h.knowsAlertHistoryOpen(42))

		// Once the quiet alert is observed again, RaiseAlert reuses history ID 42
		// and openIDs records it so single retries are safe again.
		source.set(quietAlert)
		h.check(start.Add(time.Minute))
		assert.True(t, h.knowsAlertHistoryOpen(42))

		// Clearing removes it from openIDs.
		source.set()
		h.check(start.Add(10 * time.Minute))
		assert.False(t, h.knowsAlertHistoryOpen(42))
	})
}

func TestAlertWebhookRetryGuards_ConcurrentCheckAndReads(t *testing.T) {
	start := time.Unix(1_700_000_000, 0).UTC()
	source := &restartTestSource{}
	store := &restartTestWebhookStore{raisedID: 77}
	timing := AlertWebhookTiming{
		Interval:  time.Hour,
		Timeout:   time.Second,
		Backoff:   []time.Duration{time.Millisecond},
		QueueSize: 64,
	}
	h := newAlertWebhookWithStoreAt(
		AlertWebhookConfig{url: "https://hooks.example.org/hook", Host: "hooks.example.org"},
		source,
		AlertSettings{QuietAfter: time.Minute},
		nil,
		timing,
		store,
		start,
	)
	defer h.Stop()

	entry := AlertEntry{
		Kind:  AlertQuiet,
		Since: start,
		Trip:  model.TripSummary{ID: 77, VehicleID: "bus-77", RouteID: "R1"},
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 60; i++ {
			if i%2 == 0 {
				source.set(entry)
			} else {
				source.set()
			}
			h.check(start.Add(time.Duration(i) * time.Second))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 120; i++ {
			_ = h.knowsAlertHistoryOpen(77)
			_ = h.inSettleWindow(start.Add(time.Duration(i) * time.Second))
			_ = h.status()
		}
	}()
	wg.Wait()
}

func TestAlertWebhook_RecoverMissingOpenIDAndAllowsKind(t *testing.T) {
	start := time.Unix(1_700_000_000, 0).UTC()
	source := &restartTestSource{}
	store := &restartTestWebhookStore{
		raisedID: 42,
		raiseErr: errors.New("temporary db error"),
	}
	timing := AlertWebhookTiming{
		Interval:  time.Hour,
		Timeout:   time.Second,
		Backoff:   []time.Duration{time.Millisecond},
		QueueSize: 16,
	}
	h := newAlertWebhookWithStoreAt(
		AlertWebhookConfig{
			url:   "https://hooks.example.org/hook",
			Host:  "hooks.example.org",
			kinds: map[string]struct{}{AlertQuiet: {}},
		},
		source,
		AlertSettings{QuietAfter: time.Minute},
		nil,
		timing,
		store,
		start,
	)
	defer h.Stop()

	entry := AlertEntry{
		Kind:  AlertQuiet,
		Since: start,
		Trip:  model.TripSummary{ID: 88, VehicleID: "bus-88", RouteID: "R1"},
	}

	// First check fails RaiseAlert: alert is tracked in open, post is queued,
	// but openIDs has no history ID yet.
	source.set(entry)
	h.check(start.Add(2 * time.Minute))
	assert.False(t, h.knowsAlertHistoryOpen(42))
	store.mu.Lock()
	assert.Len(t, store.enqueuedIDs, 1)
	store.raiseErr = nil
	store.mu.Unlock()

	// Next check retries RaiseAlert without re-enqueueing the raised post.
	h.check(start.Add(3 * time.Minute))
	assert.True(t, h.knowsAlertHistoryOpen(42))
	store.mu.Lock()
	assert.Len(t, store.enqueuedIDs, 1)
	store.mu.Unlock()

	// Clearing sends the history ID recovered on retry.
	source.set()
	h.check(start.Add(4 * time.Minute))
	assert.False(t, h.knowsAlertHistoryOpen(42))
	store.mu.Lock()
	assert.Equal(t, []int64{42}, store.clearedIDs)
	store.mu.Unlock()

	// WebhookAllowsKind handles nil watcher, unrestricted config, and filtered kinds.
	var nilWatcher *AlertWatcher
	assert.False(t, nilWatcher.WebhookAllowsKind(AlertQuiet))

	w := &AlertWatcher{webhook: h}
	assert.True(t, w.WebhookAllowsKind(AlertQuiet))
	assert.False(t, w.WebhookAllowsKind(AlertBunched))

	unfiltered := &AlertWatcher{webhook: &alertWebhook{cfg: AlertWebhookConfig{kinds: nil}}}
	assert.True(t, unfiltered.WebhookAllowsKind(AlertBunched))
}
