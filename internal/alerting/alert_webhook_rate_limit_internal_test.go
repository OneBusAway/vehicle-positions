package alerting

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// outboxStore is alert_webhook_outbox in memory, with the order, the limit and
// the statuses of ClaimPendingAlertWebhooks and FailAlertWebhookAttempt.
// It leaves out that a post waits for an older one of the same alert: no test
// here has two.
type outboxStore struct {
	AlertWebhookStore

	mu      sync.Mutex
	rows    []WebhookOutboxEntry
	claimed map[int64]time.Time
}

func (*outboxStore) RaiseAlert(_ context.Context, a AlertEntry) (int64, error) { return a.Trip.ID, nil }

func (s *outboxStore) EnqueueAlertWebhook(_ context.Context, e WebhookOutboxEntry) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.ID, e.Status = int64(len(s.rows)+1), "pending"
	s.rows = append(s.rows, e)
	return e.ID, nil
}

func (s *outboxStore) ClaimPendingAlertWebhooks(_ context.Context, now time.Time, limit int) ([]WebhookOutboxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []WebhookOutboxEntry
	for _, e := range s.rows {
		if e.Status == "pending" && !e.NextAttemptAt.After(now) && !s.claimed[e.ID].After(now) && len(out) < limit {
			s.claimed[e.ID] = now.Add(5 * time.Minute)
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *outboxStore) MarkAlertWebhookDelivered(_ context.Context, id int64, at time.Time, attempts int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &s.rows[id-1]
	r.Status, r.DeliveredAt, r.Attempts = "delivered", &at, attempts
	delete(s.claimed, id)
	return nil
}

func (s *outboxStore) FailAlertWebhookAttempt(_ context.Context, id int64, next time.Time, attempts, maxAttempts int, lastErr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := &s.rows[id-1]
	r.Attempts, r.NextAttemptAt, r.LastError = attempts, next, lastErr
	if attempts >= maxAttempts {
		r.Status = "failed"
	}
	delete(s.claimed, id)
	return nil
}

func (s *outboxStore) snapshot() []WebhookOutboxEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rows)
}

func (*outboxStore) StartAlertWebhookAttempt(context.Context, string, int64, time.Time) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (*outboxStore) CompleteAlertWebhookAttempt(context.Context, WebhookAttemptCompletion) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

func (*outboxStore) RecordAlertWebhookAttemptRetryDecision(context.Context, WebhookAttemptRetryDecision) (WebhookAttempt, error) {
	return WebhookAttempt{}, nil
}

// rateLimited is a receiver that takes one post every interval and answers the
// others 429. Its Retry-After is the time until it takes the next one, or says
// if that is set.
type rateLimited struct {
	interval, says time.Duration
	next           time.Time
	posts          int
}

func (r *rateLimited) RoundTrip(*http.Request) (*http.Response, error) {
	time.Sleep(50 * time.Millisecond)
	r.posts++
	now := time.Now()
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}
	wait := r.next.Sub(now)
	if wait <= 0 {
		r.next = now.Add(r.interval)
		return resp, nil
	}
	if r.says > 0 {
		wait = r.says
	}
	resp.StatusCode = http.StatusTooManyRequests
	resp.Header.Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
	return resp, nil
}

// startSender runs the sender against r on an empty outbox until the test
// ends. It has to be called in a synctest bubble.
func startSender(t *testing.T, r *rateLimited) (*alertWebhook, *outboxStore) {
	t.Helper()
	store := &outboxStore{claimed: map[int64]time.Time{}}
	h := newTestDeliveryWebhook(t, "http://receiver.test/hook", DefaultAlertWebhookTiming(), store)
	h.client = &http.Client{Transport: r}
	h.wg.Go(h.sendQueued)
	t.Cleanup(func() {
		h.cancel()
		h.wg.Wait()
	})
	return h, store
}

// TestAlertWebhook_RateLimitedReceiver raises many alerts at once, and in some
// cases a few more at every check, to a receiver with a rate limit. Each of
// them has to arrive in reasonable time.
func TestAlertWebhook_RateLimitedReceiver(t *testing.T) {
	tests := []struct {
		name     string
		receiver rateLimited
		burst    int
		perCheck int
		within   time.Duration
	}{
		{"5 alerts, one every 2 s", rateLimited{interval: 2 * time.Second}, 5, 0, 30 * time.Second},
		{"50 alerts, one a second", rateLimited{interval: time.Second}, 50, 0, 3 * time.Minute},
		{"20 alerts, one every 30 s", rateLimited{interval: 30 * time.Second}, 20, 0, 30 * time.Minute},
		{"it asks for longer than it needs", rateLimited{interval: time.Second, says: 30 * time.Second}, 50, 0, 12 * time.Minute},
		{"new alerts keep coming", rateLimited{interval: 5 * time.Second, says: time.Minute}, 2, 2, 30 * time.Minute},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, store := startSender(t, &tc.receiver)
				trips := int64(0)
				raise := func(n int) {
					for range n {
						trips++
						h.enqueue(h.event(alertRaised, AlertEntry{Kind: AlertQuiet, Since: time.Now(),
							Trip: model.TripSummary{ID: trips, VehicleID: fmt.Sprintf("vehicle-%d", trips)}}))
					}
				}
				raise(tc.burst)
				for range 120 {
					time.Sleep(h.timing.Interval)
					raise(tc.perCheck)
				}
				time.Sleep(time.Hour)

				rows := store.snapshot()
				require.Len(t, rows, int(trips))
				for _, row := range rows {
					require.Equal(t, "delivered", row.Status, "alert %d, after %d counted tries", row.ID, row.Attempts)
					assert.LessOrEqual(t, row.DeliveredAt.Sub(row.CreatedAt), tc.within, "alert %d", row.ID)
				}
			})
		})
	}
}

// A receiver that never takes a post is not asked every second although it
// says so, and the post is given up in the end.
func TestAlertWebhook_RateLimitThatNeverEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		receiver := &rateLimited{interval: 24 * time.Hour, says: time.Second, next: time.Now().Add(24 * time.Hour)}
		h, store := startSender(t, receiver)
		h.enqueue(h.event(alertRaised, AlertEntry{Kind: AlertQuiet, Since: time.Now(), Trip: model.TripSummary{ID: 1}}))

		time.Sleep(time.Hour)
		assert.Equal(t, "pending", store.snapshot()[0].Status)
		time.Sleep(2 * time.Hour)
		assert.Equal(t, "failed", store.snapshot()[0].Status)
		assert.Less(t, receiver.posts, 150)
	})
}

func TestWebhookDeliveryResult_Uncounted(t *testing.T) {
	const day = 24 * time.Hour
	tests := []struct {
		name         string
		result       webhookDeliveryResult
		age          time.Duration
		wantAttempts int
		wantIn       time.Duration // plus up to wantSpread
		wantSpread   time.Duration
	}{
		{"no Retry-After", webhookDeliveryResult{attempts: 5}, time.Minute, 5, 30 * time.Second, 0},
		{"a later attempt", webhookDeliveryResult{attempts: 5, retryAfter: 10 * time.Second}, time.Minute, 4, 10 * time.Second, 12 * time.Second},
		{"the first attempt", webhookDeliveryResult{attempts: 1, retryAfter: 10 * time.Second}, 0, 1, 10 * time.Second, 0},
		{"a clock set back", webhookDeliveryResult{attempts: 5, retryAfter: 10 * time.Second}, -time.Hour, 4, 10 * time.Second, 0},
		{"a long Retry-After", webhookDeliveryResult{attempts: 5, retryAfter: day}, time.Minute, 4, day, 12 * time.Second},
		{"almost an hour old", webhookDeliveryResult{attempts: 5, retryAfter: time.Second}, 59 * time.Minute, 4, time.Second, 708 * time.Second},
		{"an hour old", webhookDeliveryResult{attempts: 5, retryAfter: 10 * time.Second}, time.Hour, 5, 30 * time.Second, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tc.result.err = errors.New("answered 429")
				tc.result.retryAt = time.Now().Add(30 * time.Second)
				soonest, latest := 2*day, time.Duration(0)
				for range 500 {
					got := tc.result.uncounted(tc.age)
					assert.Equal(t, tc.wantAttempts, got.attempts)
					assert.Equal(t, tc.result.err, got.err)
					soonest = min(soonest, time.Until(got.retryAt))
					latest = max(latest, time.Until(got.retryAt))
				}
				assert.GreaterOrEqual(t, soonest, tc.wantIn)
				assert.LessOrEqual(t, latest, tc.wantIn+tc.wantSpread)
				assert.GreaterOrEqual(t, latest-soonest, tc.wantSpread/2)
			})
		})
	}
}

// A delivery reports the Retry-After on a post's first try, on a later one and
// on the last.
func TestAlertWebhook_DeliveryReportsRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestDeliveryWebhook(t, "http://receiver.test/hook", DefaultAlertWebhookTiming(), nil)
		h.client = &http.Client{Transport: &rateLimited{next: time.Now().Add(time.Hour), says: 7 * time.Second}}
		for _, previous := range []int{0, 5, 9} {
			assert.Equal(t, 7*time.Second, h.deliver(alertWebhookPayload{}, previous, true).retryAfter, "after %d tries", previous)
		}
	})
}

// A post kept in memory only has no outbox to wait in, so a Retry-After does
// not save it: it is given up after its four tries.
func TestAlertWebhook_RetryAfterWithoutAnOutbox(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestDeliveryWebhook(t, "http://receiver.test/hook", DefaultAlertWebhookTiming(), nil)
		receiver := &rateLimited{next: time.Now().Add(time.Hour)}
		h.client = &http.Client{Transport: receiver}
		h.enqueue(h.event(alertRaised, AlertEntry{Kind: AlertQuiet, Since: time.Now(), Trip: model.TripSummary{ID: 1}}))
		h.wg.Go(h.sendQueued)
		time.Sleep(time.Minute)
		h.cancel()
		h.wg.Wait()

		assert.Equal(t, 4, receiver.posts)
		assert.Equal(t, uint64(1), h.failedCount.Load())
	})
}
