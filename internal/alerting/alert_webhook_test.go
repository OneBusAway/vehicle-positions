package alerting_test

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// idleWebhookTiming never checks by itself: the test calls check.
func idleWebhookTiming() alerting.AlertWebhookTiming {
	timing := alertingtest.WebhookTiming()
	timing.Interval = time.Hour
	return timing
}

// waitForChecks waits until the webhook has read the alerts n more times.
func waitForChecks(t *testing.T, s *alertingtest.ScriptedAlerts, n int) {
	t.Helper()
	target := s.CallCount() + n
	require.Eventually(t, func() bool { return s.CallCount() >= target }, 5*time.Second, time.Millisecond)
}

// eventsOf is each payload's event and kind, as "raised quiet".
func eventsOf(payloads []map[string]any) []string {
	out := make([]string, 0, len(payloads))
	for _, p := range payloads {
		out = append(out, fmt.Sprintf("%v %v", p["event"], p["kind"]))
	}
	return out
}

// startWebhook starts a webhook reading source, naming routes from ix, nil
// for none, and stops it when the test ends.
func startWebhook(t *testing.T, cfg alerting.AlertWebhookConfig, source alerting.AlertSource, ix *rider.Index, timing alerting.AlertWebhookTiming) *alerting.AlertWebhook {
	t.Helper()
	h := alerting.NewAlertWebhook(cfg, source, alertingtest.OffRouteSettings, func() *rider.Index { return ix }, timing)
	t.Cleanup(h.Stop)
	return h
}

// alertOn is a quiet alert on vehicleID's trip id.
func alertOn(vehicleID string, id int64) alerting.AlertEntry {
	trip := alertingtest.AlertTrip(vehicleID, alertingtest.AlertT0)
	trip.ID = id
	return alertingtest.Alert(alerting.AlertQuiet, alertingtest.AlertT0, trip, alertingtest.AlertT0.Add(5*time.Minute))
}

func TestAlertWebhook_RaisedThenCleared(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, alertingtest.WebhookTiming())

	receiver.WaitFor(t, 1)
	waitForChecks(t, source, 5)
	assert.Equal(t, 1, receiver.Count(), "an alert that stays is posted once")

	source.Set(nil)
	receiver.WaitFor(t, 2)
	waitForChecks(t, source, 5)
	assert.Equal(t, 2, receiver.Count(), "a cleared alert is posted once")
	assert.Equal(t, []string{"raised quiet", "cleared quiet"}, eventsOf(receiver.Payloads(t)))
}

func TestAlertWebhook_PostsOnlySelectedKinds(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	alertingtest.ConfigFor(t, receiver)
	t.Setenv("ALERT_WEBHOOK_KINDS", "off_route, bunched")
	cfg, err := alerting.AlertWebhookConfigFromEnv()
	require.NoError(t, err)

	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, *cfg, source, nil, idleWebhookTiming())
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet), alertingtest.WebhookAlert(alerting.AlertOffRoute))
	h.Check(alertingtest.AlertT0.Add(15 * time.Minute))
	source.Set(nil)
	h.Check(alertingtest.AlertT0.Add(16 * time.Minute))

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, h.Drain(ctx))
	assert.Equal(t, []string{"raised off_route", "cleared off_route"}, eventsOf(receiver.Payloads(t)))
}

func TestAlertWebhook_NoRepeatWhileTheAlertStays(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, idleWebhookTiming())

	// A not-moving vehicle whose GPS creeps has its since move on while the
	// alert stays.
	for _, since := range []time.Duration{2 * time.Minute, 3 * time.Minute, time.Minute} {
		alert := alertingtest.WebhookAlert(alerting.AlertNotMoving)
		alert.Since = alertingtest.AlertT0.Add(since)
		source.Set(nil, alert)
		h.Check(alertingtest.AlertT0.Add(15 * time.Minute))
	}
	source.Set(nil)
	h.Check(alertingtest.AlertT0.Add(16 * time.Minute))

	// Posts go out in order, so once the clear is in nothing is still to come.
	receiver.WaitFor(t, 2)
	assert.Equal(t, []string{"raised not_moving", "cleared not_moving"}, eventsOf(receiver.Payloads(t)))
	assert.Equal(t, "2026-11-14T09:02:00Z", receiver.Payloads(t)[1]["since"], "the clear names the since it was raised with")
}

func TestAlertWebhook_ClearsBeforeRaises(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, idleWebhookTiming())

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertNotMoving), alertOn("bus-8", 8))
	h.Check(alertingtest.AlertT0)
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet), alertOn("bus-8", 8))
	h.Check(alertingtest.AlertT0)

	receiver.WaitFor(t, 4)
	assert.Equal(t, []string{"raised not_moving", "raised quiet", "cleared not_moving", "raised quiet"}, eventsOf(receiver.Payloads(t)))
	assert.Equal(t, []any{"bus-7", "bus-8", "bus-7", "bus-7"}, valuesOf(receiver.Payloads(t), "vehicle_id"))
}

func TestAlertWebhook_ClearsLongestRunningFirst(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, idleWebhookTiming())

	alerts := make([]alerting.AlertEntry, 0, 6)
	want := make([]any, 0, 6)
	for i := int64(1); i <= 6; i++ {
		alert := alertOn("bus-"+strconv.FormatInt(i, 10), i)
		alert.Since = alertingtest.AlertT0.Add(time.Duration(i) * time.Minute)
		alerts = append(alerts, alert)
		want = append(want, alert.Trip.VehicleID)
	}
	source.Set(nil, alerts...)
	h.Check(alertingtest.AlertT0)
	source.Set(nil)
	h.Check(alertingtest.AlertT0)

	receiver.WaitFor(t, 12)
	assert.Equal(t, want, valuesOf(receiver.Payloads(t)[6:], "vehicle_id"))
}

func valuesOf(payloads []map[string]any, key string) []any {
	out := make([]any, 0, len(payloads))
	for _, p := range payloads {
		out = append(out, p[key])
	}
	return out
}

func TestAlertWebhook_FailedCheckChangesNothing(t *testing.T) {
	logs := alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, idleWebhookTiming())

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)
	source.Set(errors.New("database down"))
	h.Check(alertingtest.AlertT0)
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)
	source.Set(nil)
	h.Check(alertingtest.AlertT0)

	receiver.WaitFor(t, 2)
	assert.Equal(t, []string{"raised quiet", "cleared quiet"}, eventsOf(receiver.Payloads(t)))
	assert.Contains(t, logs.String(), "alert webhook: list alerts")
	assert.Contains(t, logs.String(), "database down")
}

func TestAlertWebhook_Payload(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	cfg.PublicURL = "https://tracker.example.org"
	h := startWebhook(t, cfg, source, ridertest.PlainFixtureIndex(t), idleWebhookTiming())

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)

	post := receiver.Post(0)
	assert.Equal(t, "application/json", post.Header.Get("Content-Type"))
	assert.Empty(t, post.Header.Get("X-Alert-Signature"), "unsigned without a secret")
	assert.Empty(t, post.Header.Get("X-Alert-Timestamp"))
	p := receiver.Payloads(t)[0]
	assert.NotEmpty(t, p["id"])
	delete(p, "id")
	// The whole body, so a field added later has to be added here on purpose.
	assert.Equal(t, map[string]any{
		"event":            "raised",
		"kind":             "quiet",
		"vehicle_id":       "bus-7",
		"vehicle_label":    "Bus 7",
		"route_id":         "R1",
		"route_short_name": "1",
		"gtfs_trip_id":     "T1",
		"trip_id":          float64(7),
		"since":            "2026-11-14T09:02:00Z",
		"link":             "https://tracker.example.org/admin/trips/7",
		// 09:02 UTC is 01:02 in the feed's Los Angeles.
		"text": "Bus 7 on route 1 has gone quiet: no report since 01:02. https://tracker.example.org/admin/trips/7",
	}, p)
}

func TestAlertWebhook_NoDriverOrPosition(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, ridertest.PlainFixtureIndex(t), idleWebhookTiming())

	alert := alertingtest.WebhookAlert(alerting.AlertOffRoute)
	require.Equal(t, "Achieng", alert.Trip.DriverName, "the alert names a driver for the body to leave out")
	source.Set(nil, alert)
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)

	body := strings.ToLower(string(receiver.Post(0).Body))
	for _, leaked := range []string{"achieng", "driver", "email", "user", "lat", "lon", "position"} {
		assert.NotContains(t, body, leaked)
	}
}

func TestAlertWebhook_NoLinkWithoutPublicURL(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, ridertest.PlainFixtureIndex(t), idleWebhookTiming())

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)

	payload := receiver.Payloads(t)[0]
	_, hasLink := payload["link"]
	assert.False(t, hasLink)
	assert.Equal(t, "Bus 7 on route 1 has gone quiet: no report since 01:02.", payload["text"])
}

func TestAlertWebhook_Text(t *testing.T) {
	notStarted := alertingtest.WebhookAlert(alerting.AlertNotStarted)
	notStarted.NextTrip = &alerting.AlertNextTrip{GtfsTripID: "T5", RouteID: "R2", BlockID: "B1"}
	unlabelled := alertingtest.WebhookAlert(alerting.AlertQuiet)
	unlabelled.Trip.VehicleLabel = ""
	routeOnly := alertingtest.WebhookAlert(alerting.AlertQuiet)
	routeOnly.Trip.RouteID = ""
	unknownRoute := alertingtest.WebhookAlert(alerting.AlertQuiet)
	unknownRoute.Trip.RouteID = "R9"
	bunched := alertingtest.WebhookAlert(alerting.AlertBunched)
	bunched.Ahead = &alerting.AlertAhead{VehicleID: "bus-12", VehicleLabel: "Bus 12", SpacingS: 75, ScheduledGapS: 600}
	bunchedBehindUnlabelled := alertingtest.WebhookAlert(alerting.AlertBunched)
	bunchedBehindUnlabelled.Ahead = &alerting.AlertAhead{VehicleID: "bus-12", SpacingS: 45, ScheduledGapS: 300}

	tests := []struct {
		name  string
		event string
		alert alerting.AlertEntry
		noIx  bool
		text  string
	}{
		{"quiet raised", alerting.AlertRaised, alertingtest.WebhookAlert(alerting.AlertQuiet), false, "Bus 7 on route 1 has gone quiet: no report since 01:02."},
		{"quiet cleared", alerting.AlertCleared, alertingtest.WebhookAlert(alerting.AlertQuiet), false, "Cleared: Bus 7 on route 1, gone quiet since 01:02."},
		{"not moving raised", alerting.AlertRaised, alertingtest.WebhookAlert(alerting.AlertNotMoving), false, "Bus 7 on route 1 is not moving: under 50 m since 01:02."},
		{"not moving cleared", alerting.AlertCleared, alertingtest.WebhookAlert(alerting.AlertNotMoving), false, "Cleared: Bus 7 on route 1, not moving since 01:02."},
		{"off route raised", alerting.AlertRaised, alertingtest.WebhookAlert(alerting.AlertOffRoute), false, "Bus 7 on route 1 is off route: over 60 m from it since 01:02."},
		{"off route cleared", alerting.AlertCleared, alertingtest.WebhookAlert(alerting.AlertOffRoute), false, "Cleared: Bus 7 on route 1, off route since 01:02."},
		{"not started raised", alerting.AlertRaised, notStarted, false, "Bus 7 has not started its next trip: route 2, block B1, due at 01:02."},
		{"not started cleared", alerting.AlertCleared, notStarted, false, "Cleared: Bus 7, next trip not started: route 2, block B1, due at 01:02."},
		{"bunched raised", alerting.AlertRaised, bunched, false, "Bus 7 on route 1 is bunched: 1 min 15 s behind Bus 12, every 10 min, since 01:02."},
		{"bunched cleared", alerting.AlertCleared, bunched, false, "Cleared: Bus 7 on route 1, bunched since 01:02."},
		{"bunched behind a vehicle with no label", alerting.AlertRaised, bunchedBehindUnlabelled, false, "Bus 7 on route 1 is bunched: 45 s behind bus-12, every 5 min, since 01:02."},
		{"no label", alerting.AlertRaised, unlabelled, false, "bus-7 on route 1 has gone quiet: no report since 01:02."},
		{"no route", alerting.AlertRaised, routeOnly, false, "Bus 7 has gone quiet: no report since 01:02."},
		{"route not in the schedule", alerting.AlertRaised, unknownRoute, false, "Bus 7 on route R9 has gone quiet: no report since 01:02."},
		{"no schedule", alerting.AlertRaised, alertingtest.WebhookAlert(alerting.AlertQuiet), true, "Bus 7 on route R1 has gone quiet: no report since 09:02."},
	}
	ix := ridertest.PlainFixtureIndex(t)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			index := ix
			if tc.noIx {
				index = nil
			}
			h := alerting.WordingWebhook(alerting.AlertWebhookConfig{}, alertingtest.OffRouteSettings, func() *rider.Index { return index })
			assert.Equal(t, tc.text, h.Event(tc.event, tc.alert).Payload().Text)
		})
	}
}

func TestAlertWebhook_NotStartedNamesTheTripNotStarted(t *testing.T) {
	alert := alertingtest.WebhookAlert(alerting.AlertNotStarted)
	alert.NextTrip = &alerting.AlertNextTrip{GtfsTripID: "T5", RouteID: "R2", BlockID: "B1"}
	ix := ridertest.PlainFixtureIndex(t)
	h := alerting.WordingWebhook(alerting.AlertWebhookConfig{PublicURL: "https://tracker.example.org"}, alertingtest.OffRouteSettings, func() *rider.Index { return ix })

	p := h.Event(alerting.AlertRaised, alert).Payload()
	assert.Equal(t, "R2", p.RouteID)
	assert.Equal(t, "2", p.RouteShortName)
	assert.Equal(t, "T5", p.GtfsTripID)
	assert.Equal(t, int64(7), p.TripID, "the trip whose page opens is the vehicle's last")
	assert.Equal(t, "https://tracker.example.org/admin/trips/7", p.Link)
}

func TestAlertWebhook_GoogleChatGetsTextOnly(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	cfg.TextOnly = true
	h := startWebhook(t, cfg, source, ridertest.PlainFixtureIndex(t), idleWebhookTiming())

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)

	assert.Equal(t, map[string]any{"text": "Bus 7 on route 1 has gone quiet: no report since 01:02."}, receiver.Payloads(t)[0])
}

func TestAlertWebhook_Signature(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	cfg.Secret = []byte("webhook-signing-secret")
	h := startWebhook(t, cfg, source, nil, idleWebhookTiming())

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)

	post := receiver.Post(0)
	timestamp := post.Header.Get("X-Alert-Timestamp")
	sent, err := strconv.ParseInt(timestamp, 10, 64)
	require.NoError(t, err, "the timestamp is Unix seconds")
	assert.InDelta(t, time.Now().Unix(), sent, 10)

	// Verified the way configuration.md tells a receiver to.
	mac := hmac.New(sha256.New, []byte("webhook-signing-secret"))
	mac.Write([]byte(timestamp + "." + string(post.Body)))
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	got := post.Header.Get("X-Alert-Signature")
	assert.True(t, hmac.Equal([]byte(want), []byte(got)), "signature %q, want %q", got, want)

	other := hmac.New(sha256.New, []byte("another-secret"))
	other.Write([]byte(timestamp + "." + string(post.Body)))
	assert.NotEqual(t, "sha256="+hex.EncodeToString(other.Sum(nil)), got)
}

func TestAlertWebhook_RetryAfterDefersDurablePostAndContinuesQueue(t *testing.T) {
	for _, statusCode := range []int{
		http.StatusTooManyRequests,
		http.StatusServiceUnavailable,
	} {
		statusCode := statusCode
		t.Run(http.StatusText(statusCode), func(t *testing.T) {
			alertingtest.CaptureWebhookLogs(t)

			var mu sync.Mutex
			var received []string
			var receivedAt []time.Time

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Errorf("decode webhook payload: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				vehicleID, ok := payload["vehicle_id"].(string)
				if !ok {
					t.Errorf("webhook payload has no vehicle_id: %#v", payload)
					w.WriteHeader(http.StatusBadRequest)
					return
				}

				mu.Lock()
				received = append(received, vehicleID)
				receivedAt = append(receivedAt, time.Now())
				count := len(received)
				mu.Unlock()

				if count == 1 {
					w.Header().Set("Retry-After", "2")
					w.WriteHeader(statusCode)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(server.Close)

			store := &fakeWebhookStore{}
			timing := idleWebhookTiming()
			timing.Backoff = []time.Duration{
				time.Millisecond,
				time.Millisecond,
				time.Millisecond,
			}
			h := alerting.NewAlertWebhookWithStore(
				alertingtest.WebhookConfigAt(t, server.URL),
				&alertingtest.ScriptedAlerts{},
				alertingtest.OffRouteSettings,
				nil,
				timing,
				store,
			)
			t.Cleanup(h.Stop)

			h.Enqueue(h.Event(alerting.AlertRaised, alertOn("bus-1", 1)))
			require.Eventually(t, func() bool {
				mu.Lock()
				defer mu.Unlock()
				return len(received) == 1
			}, 2*time.Second, time.Millisecond)

			// The first event is deferred. Its clear must stay behind it,
			// while a different alert can still be delivered.
			h.Enqueue(h.Event(alerting.AlertCleared, alertOn("bus-1", 1)))
			h.Enqueue(h.Event(alerting.AlertRaised, alertOn("bus-2", 2)))

			require.Eventually(t, func() bool {
				mu.Lock()
				defer mu.Unlock()
				return len(received) >= 2
			}, time.Second, time.Millisecond)

			mu.Lock()
			firstTwo := append([]string(nil), received[:2]...)
			mu.Unlock()
			assert.Equal(t, []string{"bus-1", "bus-2"}, firstTwo)

			require.Eventually(t, func() bool {
				store.mu.Lock()
				defer store.mu.Unlock()
				return len(store.deliveredIDs) == 3
			}, 5*time.Second, time.Millisecond)

			mu.Lock()
			got := append([]string(nil), received...)
			times := append([]time.Time(nil), receivedAt...)
			mu.Unlock()

			require.Len(t, got, 4)
			assert.Equal(t, []string{"bus-1", "bus-2", "bus-1", "bus-1"}, got)
			assert.GreaterOrEqual(t, times[2].Sub(times[0]), 1900*time.Millisecond,
				"the retry must respect Retry-After")
		})
	}
}

// TestAlertWebhook_Retries posts one alert and then its clear, which the
// receiver always takes. The clear is sent only once the alert's post has
// settled, so its arrival says every retry has been made.
func TestAlertWebhook_Retries(t *testing.T) {
	tests := []struct {
		name     string
		answers  []int
		attempts int
		logged   string
	}{
		{"5xx then success", []int{503, 502}, 3, ""},
		{"5xx every time", []int{500, 503, 502, 504}, 4, "answered 504"},
		{"429 is retried", []int{429}, 2, ""},
		{"400 is not", []int{400}, 1, "answered 400"},
		{"404 is not", []int{404}, 1, "answered 404"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logs := alertingtest.CaptureWebhookLogs(t)
			receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK, tc.answers...)
			source := &alertingtest.ScriptedAlerts{}
			h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, idleWebhookTiming())

			source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
			h.Check(alertingtest.AlertT0)
			source.Set(nil)
			h.Check(alertingtest.AlertT0)

			receiver.WaitFor(t, tc.attempts+1)
			events := eventsOf(receiver.Payloads(t))
			require.Len(t, events, tc.attempts+1)
			for _, e := range events[:tc.attempts] {
				assert.Equal(t, "raised quiet", e)
			}
			assert.Equal(t, "cleared quiet", events[tc.attempts])
			if tc.logged == "" {
				assert.NotContains(t, logs.String(), "post failed")
				return
			}
			assert.Equal(t, 1, logs.Count("alert webhook: post failed"))
			assert.Contains(t, logs.String(), tc.logged)
		})
	}
}

func TestAlertWebhook_Timeout(t *testing.T) {
	logs := alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	receiver.HoldPosts()
	source := &alertingtest.ScriptedAlerts{}
	timing := idleWebhookTiming()
	timing.Timeout = 50 * time.Millisecond
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, timing)

	start := time.Now()
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)

	require.Eventually(t, func() bool { return logs.Count("post failed") == 1 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, 1+len(timing.Backoff), receiver.Count(), "a timeout is retried")
	assert.Contains(t, logs.String(), `error="no answer within 50ms"`)
	assert.Less(t, time.Since(start), 2*time.Second, "each attempt gave up at the timeout")
}

func TestAlertWebhook_QueueFullDropsTheOldest(t *testing.T) {
	logs := alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	release := receiver.HoldPosts()
	timing := idleWebhookTiming()
	timing.QueueSize = 2
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), &alertingtest.ScriptedAlerts{}, nil, timing)

	h.Enqueue(h.Event(alerting.AlertRaised, alertOn("bus-1", 1)))
	// bus-1's post is with the receiver, so the queue is empty again.
	receiver.WaitFor(t, 1)
	for i := int64(2); i <= 5; i++ {
		h.Enqueue(h.Event(alerting.AlertRaised, alertOn("bus-"+strconv.FormatInt(i, 10), i)))
	}
	assert.Equal(t, 2, logs.Count("queue full"))
	assert.Contains(t, logs.String(), "vehicle_id=bus-2")
	assert.Contains(t, logs.String(), "vehicle_id=bus-3")

	close(release)
	receiver.WaitFor(t, 3)
	assert.Equal(t, []any{"bus-1", "bus-4", "bus-5"}, valuesOf(receiver.Payloads(t), "vehicle_id"))
}

func TestAlertWebhook_RedirectIsNotFollowed(t *testing.T) {
	logs := alertingtest.CaptureWebhookLogs(t)
	var followed, posted atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		followed.Add(1)
	}))
	t.Cleanup(elsewhere.Close)
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posted.Add(1)
		http.Redirect(w, r, elsewhere.URL, http.StatusFound)
	}))
	t.Cleanup(redirecting.Close)
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alerting.AlertWebhookConfig{}.PostingTo(redirecting.URL), source, nil, idleWebhookTiming())

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)

	require.Eventually(t, func() bool { return logs.Count("post failed") == 1 }, 5*time.Second, time.Millisecond)
	assert.Contains(t, logs.String(), "a redirect, which is not followed")
	assert.Equal(t, int32(1), posted.Load(), "a redirect is not retried")
	assert.Zero(t, followed.Load())
}

// failuresFor counts the logged post failures for vehicleID.
func failuresFor(logs *alertingtest.LockedLogs, vehicleID string) int {
	n := 0
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "alert webhook: post failed") && strings.Contains(line, "vehicle_id="+vehicleID+" ") {
			n++
		}
	}
	return n
}

// TestAlertWebhook_LogsOncePerAlert fails every post: bus-7's alert and its
// clear log one line between them, and the same alert raised again is a new
// alert that logs one more.
func TestAlertWebhook_LogsOncePerAlert(t *testing.T) {
	logs := alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusInternalServerError)
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, idleWebhookTiming())

	source.Set(nil, alertOn("bus-7", 7))
	h.Check(alertingtest.AlertT0)
	source.Set(nil)
	h.Check(alertingtest.AlertT0)
	source.Set(nil, alertOn("bus-7", 7))
	h.Check(alertingtest.AlertT0)
	source.Set(nil, alertOn("bus-7", 7), alertOn("bus-8", 8))
	h.Check(alertingtest.AlertT0)

	// bus-8's post is the last, so once it has failed every other has.
	require.Eventually(t, func() bool { return failuresFor(logs, "bus-8") == 1 }, 5*time.Second, time.Millisecond)
	attempts := 1 + len(idleWebhookTiming().Backoff)
	events := eventsOf(receiver.Payloads(t))
	require.Len(t, events, 4*attempts)
	assert.Equal(t, "cleared quiet", events[attempts])
	assert.Equal(t, 2, failuresFor(logs, "bus-7"))
}

// TestAlertWebhook_DroppedClearEndsTheAlert drops bus-7's clear from a full
// queue: the alert is over, so when it is raised again its failure is logged
// again.
func TestAlertWebhook_DroppedClearEndsTheAlert(t *testing.T) {
	logs := alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusInternalServerError)
	timing := idleWebhookTiming()
	timing.QueueSize = 1
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), &alertingtest.ScriptedAlerts{}, nil, timing)
	attempts := 1 + len(timing.Backoff)

	h.Enqueue(h.Event(alerting.AlertRaised, alertOn("bus-7", 7)))
	require.Eventually(t, func() bool { return failuresFor(logs, "bus-7") == 1 }, 5*time.Second, time.Millisecond)

	release := receiver.HoldPosts()
	h.Enqueue(h.Event(alerting.AlertRaised, alertOn("bus-8", 8)))
	receiver.WaitFor(t, attempts+1)
	h.Enqueue(h.Event(alerting.AlertCleared, alertOn("bus-7", 7)))
	h.Enqueue(h.Event(alerting.AlertRaised, alertOn("bus-9", 9)))
	require.Equal(t, 1, logs.Count("queue full"))
	close(release)

	h.Enqueue(h.Event(alerting.AlertRaised, alertOn("bus-7", 7)))
	require.Eventually(t, func() bool { return failuresFor(logs, "bus-7") == 2 }, 5*time.Second, time.Millisecond)
}

// newEchoServer answers every connection with the first line of its request
// and hangs up: a reply that is not HTTP, and that quotes the URL's path.
func newEchoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, _ := bufio.NewReader(conn).ReadString('\n')
				_, _ = io.WriteString(conn, line+"\r\n")
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// TestAlertWebhook_LogsNeitherTheURLNorTheSecret fails a post each way it can
// fail, with receivers that quote the path back where they can, and checks
// the log says why with nothing of the path or the secret.
func TestAlertWebhook_LogsNeitherTheURLNorTheSecret(t *testing.T) {
	const token = "XyZ0webhookToken"
	const secret = "s3cret-signing-key"
	// A receiver that does not know the webhook, saying so with its path.
	notFound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no webhook at "+r.URL.Path, http.StatusNotFound)
	}))
	t.Cleanup(notFound.Close)
	failing := alertingtest.NewWebhookReceiver(t, http.StatusInternalServerError)
	echo := newEchoServer(t)
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(untrusted.Close)
	// Bind and close after the sibling servers are already listening so none of
	// them can be reassigned its freed port.
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	tests := []struct {
		name   string
		base   string
		logged string
	}{
		{"404 quoting the path", notFound.URL, `error="answered 404"`},
		{"5xx", failing.URL, `error="answered 500"`},
		{"reply not HTTP, quoting the request", echo, `error="no valid HTTP answer"`},
		{"unreachable", closed.URL, "refused"},
		{"untrusted certificate", untrusted.URL, "failed to verify certificate"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logs := alertingtest.CaptureWebhookLogs(t)
			base, err := url.Parse(tc.base)
			require.NoError(t, err)
			source := &alertingtest.ScriptedAlerts{}
			cfg := alerting.AlertWebhookConfig{
				Host:   base.Host,
				Secret: []byte(secret),
			}.PostingTo(tc.base + "/services/T000/B000/" + token)
			h := startWebhook(t, cfg, source, nil, idleWebhookTiming())

			source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
			h.Check(alertingtest.AlertT0)

			require.Eventually(t, func() bool { return logs.Count("post failed") == 1 }, 5*time.Second, time.Millisecond)
			assert.Contains(t, logs.String(), "host="+cfg.Host)
			assert.Contains(t, logs.String(), tc.logged)
			assert.NotContains(t, logs.String(), token)
			assert.NotContains(t, logs.String(), "/services/")
			assert.NotContains(t, logs.String(), secret)
		})
	}
}

func TestAlertWebhook_StopIsIdempotent(t *testing.T) {
	logs := alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	receiver.HoldPosts()
	source := &alertingtest.ScriptedAlerts{}
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, alertingtest.WebhookTiming())

	// A post in flight and checks still ticking.
	receiver.WaitFor(t, 1)
	waitForChecks(t, source, 2)

	stopReturns(t, h)
	stopReturns(t, h)
	checks := source.CallCount()
	assert.NotContains(t, logs.String(), "post failed", "a post cut short by Stop did not fail")
	assert.Equal(t, checks, source.CallCount())
	assert.Equal(t, 1, receiver.Count())
}

func TestAlertWebhook_StopDuringBackoff(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusServiceUnavailable)
	source := &alertingtest.ScriptedAlerts{}
	timing := idleWebhookTiming()
	timing.Backoff = []time.Duration{time.Hour}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, timing)

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)

	stopReturns(t, h)
	assert.Equal(t, 1, receiver.Count())
}

// stopReturns calls h.Stop and fails the test unless it returns: Stop waits for
// both of the webhook's goroutines, so its return says neither is left.
func stopReturns(t *testing.T, h *alerting.AlertWebhook) {
	t.Helper()
	stopped := make(chan struct{})
	go func() {
		h.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return")
	}
}

// lastPost waits for h to settle a post and returns it.
func lastPost(t *testing.T, h *alerting.AlertWebhook) alerting.AlertWebhookDelivery {
	t.Helper()
	require.Eventually(t, func() bool { return h.Status().Last != nil }, 5*time.Second, time.Millisecond)
	return *h.Status().Last
}

func TestAlertWebhook_StatusBeforeAnyPost(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	before := time.Now()
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), &alertingtest.ScriptedAlerts{}, nil, idleWebhookTiming())

	s := h.Status()
	assert.Equal(t, alertingtest.ConfigFor(t, receiver).Host, s.Host)
	assert.Nil(t, s.Last)
	assert.Zero(t, s.Waiting)
	assert.False(t, s.Sending)
	assert.WithinDuration(t, before, s.Started, time.Second)
}

func TestAlertWebhook_StatusAfterASend(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, idleWebhookTiming())
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	before := time.Now()
	h.Check(alertingtest.AlertT0)

	last := lastPost(t, h)
	assert.True(t, last.Sent)
	assert.Zero(t, last.Status)
	assert.Empty(t, last.Problem)
	assert.Equal(t, []string{alerting.AlertRaised, alerting.AlertQuiet, "bus-7"}, []string{last.Event, last.Kind, last.VehicleID})
	assert.WithinDuration(t, before, last.At, time.Second)
}

// A post that fails says why in plain words, and the status the receiver
// answered: a 4xx at once, a 5xx after its retries.
func TestAlertWebhook_StatusAfterAFailure(t *testing.T) {
	for _, tc := range []struct {
		status  int
		problem string
	}{
		{http.StatusNotFound, "Answered 404 Not Found"},
		{http.StatusInternalServerError, "Answered 500 Internal Server Error"},
		{599, "Answered 599"},
		{http.StatusMovedPermanently, "Answered 301, a redirect, which is not followed. Set ALERT_WEBHOOK_URL to where it leads."},
	} {
		t.Run(tc.problem, func(t *testing.T) {
			alertingtest.CaptureWebhookLogs(t)
			receiver := alertingtest.NewWebhookReceiver(t, tc.status)
			source := &alertingtest.ScriptedAlerts{}
			h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, idleWebhookTiming())
			source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
			h.Check(alertingtest.AlertT0)

			last := lastPost(t, h)
			assert.False(t, last.Sent)
			assert.Equal(t, tc.status, last.Status)
			assert.Equal(t, tc.problem, last.Problem)
		})
	}
}

func TestAlertWebhook_StatusAfterNoAnswer(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	t.Run("nothing listening", func(t *testing.T) {
		gone := httptest.NewServer(http.NotFoundHandler())
		cfg := alerting.AlertWebhookConfig{Host: strings.TrimPrefix(gone.URL, "http://")}.PostingTo(gone.URL + "/hook")
		gone.Close()
		source := &alertingtest.ScriptedAlerts{}
		h := startWebhook(t, cfg, source, nil, idleWebhookTiming())
		source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
		h.Check(alertingtest.AlertT0)

		last := lastPost(t, h)
		assert.False(t, last.Sent)
		assert.Zero(t, last.Status, "no answer, so no status")
		assert.Equal(t, "Could not connect to "+cfg.Host, last.Problem)
	})
	t.Run("too slow", func(t *testing.T) {
		receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
		receiver.HoldPosts()
		timing := idleWebhookTiming()
		timing.Timeout = 20 * time.Millisecond
		source := &alertingtest.ScriptedAlerts{}
		h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, timing)
		source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
		h.Check(alertingtest.AlertT0)

		last := lastPost(t, h)
		assert.Zero(t, last.Status)
		assert.Equal(t, "No answer within 20ms", last.Problem)
	})
}

// The posts waiting are counted, and the one being sent is told apart.
func TestAlertWebhook_StatusCountsThePostsWaiting(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	release := receiver.HoldPosts()
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, idleWebhookTiming())
	source.Set(nil, alertOn("bus-1", 1), alertOn("bus-2", 2), alertOn("bus-3", 3))
	h.Check(alertingtest.AlertT0)

	require.Eventually(t, func() bool { s := h.Status(); return s.Sending && s.Waiting == 2 }, 5*time.Second, time.Millisecond,
		"one held at the receiver, two behind it")
	close(release)
	require.Eventually(t, func() bool { s := h.Status(); return !s.Sending && s.Waiting == 0 }, 5*time.Second, time.Millisecond)
	assert.True(t, h.Status().Last.Sent)
}

// Read while the sender works, under -race: the page takes its snapshot
// under the webhook's own lock.
func TestAlertWebhook_StatusWhileSending(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK, http.StatusInternalServerError, http.StatusOK, http.StatusNotFound)
	source := &alertingtest.ScriptedAlerts{}
	h := startWebhook(t, alertingtest.ConfigFor(t, receiver), source, nil, alertingtest.WebhookTiming())

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 20 {
			source.Set(nil, alertOn(fmt.Sprintf("bus-%d", i%4), int64(i%4)))
			time.Sleep(time.Millisecond)
		}
	}()
	for {
		s := h.Status()
		if s.Last != nil {
			_ = s.Last.Problem
		}
		select {
		case <-done:
			require.Eventually(t, func() bool { return h.Status().Last != nil }, 5*time.Second, time.Millisecond)
			return
		default:
		}
	}
}

// Status reads sending, last, and waiting in one snapshot so a delivery
// finishing during the outbox count cannot pair stale Sending=true with Last
// or subtract stale sending from the DB pending count.
func TestAlertWebhook_StatusWithStoreIsConsistentWhileSending(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	release := receiver.HoldPosts()
	source := &alertingtest.ScriptedAlerts{}
	countStarted := make(chan struct{})
	countGate := make(chan struct{})
	store := &fakeWebhookStore{
		onCountPending: func() {
			close(countStarted)
			<-countGate
		},
	}
	h := alerting.NewAlertWebhookWithStore(alertingtest.ConfigFor(t, receiver), source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	source.Set(nil, alertOn("bus-1", 1))
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)

	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(countGate) }) })

	got := make(chan alerting.AlertWebhookStatus, 1)
	go func() {
		got <- h.Status()
	}()
	<-countStarted

	// Finish the in-flight delivery while CountPendingAlertWebhooks is blocked.
	close(release)
	require.Eventually(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.deliveredIDs) == 1
	}, 5*time.Second, time.Millisecond)

	releaseOnce.Do(func() { close(countGate) })
	s := <-got
	assert.False(t, s.Sending, "delivery finished before status snapshot")
	assert.Equal(t, 0, s.Waiting)
	require.NotNil(t, s.Last)
	assert.True(t, s.Last.Sent)
}

func TestAlertWebhook_StatusWithStoreCountsWaitingAndMemoryFallback(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	release := receiver.HoldPosts()
	source := &alertingtest.ScriptedAlerts{}
	store := &fakeWebhookStore{}
	h := alerting.NewAlertWebhookWithStore(alertingtest.ConfigFor(t, receiver), source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	// Two outbox rows: one sending, one waiting.
	source.Set(nil, alertOn("bus-1", 1), alertOn("bus-2", 2))
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)
	require.Eventually(t, func() bool {
		s := h.Status()
		return s.Sending && s.Waiting == 1
	}, 5*time.Second, time.Millisecond)

	// Enqueue failure falls back to memory (outboxID == 0); it must still be counted in Waiting.
	store.mu.Lock()
	store.failEnqueue = true
	store.mu.Unlock()
	source.Set(nil, alertOn("bus-1", 1), alertOn("bus-2", 2), alertOn("bus-3", 3))
	h.Check(alertingtest.AlertT0)
	require.Eventually(t, func() bool {
		s := h.Status()
		return s.Sending && s.Waiting == 2
	}, 5*time.Second, time.Millisecond)

	close(release)
	require.Eventually(t, func() bool {
		s := h.Status()
		return !s.Sending && s.Waiting == 0
	}, 5*time.Second, time.Millisecond)
}

// A status read taken while settle is marking the outbox row must not count
// the row that has already been posted: sending stays set until the store
// write returns, so the row CountPendingAlertWebhooks still counts is
// subtracted instead of reported as waiting.
func TestAlertWebhook_StatusDoesNotCountTheRowBeingSettled(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	markStarted := make(chan struct{})
	markGate := make(chan struct{})
	var startedOnce sync.Once
	store := &fakeWebhookStore{
		onMarkDelivered: func() {
			startedOnce.Do(func() { close(markStarted) })
			<-markGate
		},
	}
	h := alerting.NewAlertWebhookWithStore(alertingtest.ConfigFor(t, receiver), source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	source.Set(nil, alertOn("bus-1", 1))
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)

	var gateOnce sync.Once
	t.Cleanup(func() { gateOnce.Do(func() { close(markGate) }) })
	<-markStarted

	// The row is posted and its mark is in flight: the store still counts it,
	// but nothing is waiting.
	s := h.Status()
	assert.True(t, s.Sending, "the row is still being settled")
	assert.Equal(t, 0, s.Waiting)

	gateOnce.Do(func() { close(markGate) })
	require.Eventually(t, func() bool {
		s := h.Status()
		return !s.Sending && s.Waiting == 0
	}, 5*time.Second, time.Millisecond)
}

// When a memory-only post is sending while an unrelated outbox row is pending in
// the store, status() must not subtract that row from Waiting: sendingFromOutbox
// is false, so the pending outbox row is correctly preserved in the count.
func TestAlertWebhook_StatusWithMemoryPostSendingDoesNotSubtractUnrelatedOutbox(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	release := receiver.HoldPosts()
	source := &alertingtest.ScriptedAlerts{}
	store := &fakeWebhookStore{failEnqueue: true}
	h := alerting.NewAlertWebhookWithStore(alertingtest.ConfigFor(t, receiver), source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	// Post bus-1 while enqueue fails: this post is memory-only (outboxID == 0).
	source.Set(nil, alertOn("bus-1", 1))
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)

	// While the memory-only post is sending, an unrelated outbox row is pending in the store.
	// NextAttemptAt in the future keeps it waiting in the outbox without being claimed immediately.
	store.mu.Lock()
	store.enqueued = append(store.enqueued, alerting.WebhookOutboxEntry{
		ID:            101,
		EventID:       "evt-101",
		Payload:       []byte(`{"kind":"off_route"}`),
		NextAttemptAt: time.Now().Add(time.Hour),
		CreatedAt:     time.Now(),
	})
	store.mu.Unlock()

	// A memory-only post is in flight: Sending=true and sendingFromOutbox=false.
	// The unrelated outbox row must still be counted as Waiting (1), not subtracted.
	require.Eventually(t, func() bool {
		s := h.Status()
		return s.Sending && s.Waiting == 1
	}, 5*time.Second, time.Millisecond)

	close(release)
	require.Eventually(t, func() bool {
		s := h.Status()
		return !s.Sending && s.Waiting == 1
	}, 5*time.Second, time.Millisecond)
}

// The Prometheus Pending count must include the posts held in memory, the way
// Waiting does, and subtract the outbox row being sent.
func TestAlertWebhook_StatsCountsMemoryOnlyPosts(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	release := receiver.HoldPosts()
	source := &alertingtest.ScriptedAlerts{}
	store := &fakeWebhookStore{failEnqueue: true}
	h := alerting.NewAlertWebhookWithStore(alertingtest.ConfigFor(t, receiver), source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	// Fail enqueue so posts are memory-only.
	// Two alerts: one gets picked up and held sending, the other waits in queue.
	source.Set(nil, alertOn("bus-1", 1), alertOn("bus-2", 2))
	h.Check(alertingtest.AlertT0)
	receiver.WaitFor(t, 1)

	require.Eventually(t, func() bool {
		s := h.Stats(context.Background())
		return s.Pending == 1
	}, 5*time.Second, time.Millisecond)

	close(release)
	require.Eventually(t, func() bool {
		s := h.Stats(context.Background())
		return s.Pending == 0 && s.Delivered == 2
	}, 5*time.Second, time.Millisecond)
}

type clearCall struct {
	id int64
	at time.Time
}

type fakeWebhookStore struct {
	mu                  sync.Mutex
	trackOpenHistory    bool
	openAlerts          []alerting.OpenAlertRecord
	clearedHistory      map[int64]time.Time
	clearAlertCalls     []clearCall
	clearLeftOpenCalls  []time.Time
	unsentCleared       []alerting.ClearedAlertRecord
	enqueued            []alerting.WebhookOutboxEntry
	deliveredIDs        []int64
	failedIDs           []int64
	claims              map[int64]time.Time
	nextID              int64
	nextAlertID         int64
	failDeliver         bool
	failEnqueue         bool
	hasPendingFn        func(context.Context, string, int64, string, time.Time) (bool, error)
	onCountPending      func()
	onMarkDelivered     func()
	onListOpen          func()
	beforeClearLeftOpen func()
}

func (s *fakeWebhookStore) RaiseAlert(_ context.Context, a alerting.AlertEntry) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trackOpenHistory {
		gtfsTripID, routeID := a.Trip.GtfsTripID, a.Trip.RouteID
		if a.NextTrip != nil {
			gtfsTripID, routeID = a.NextTrip.GtfsTripID, a.NextTrip.RouteID
		}
		for _, r := range s.openAlerts {
			if r.Kind == a.Kind && r.TripID == a.Trip.ID && r.GtfsTripID == gtfsTripID {
				return r.ID, nil
			}
		}
		s.nextAlertID++
		s.openAlerts = append(s.openAlerts, alerting.OpenAlertRecord{
			ID:           s.nextAlertID,
			Kind:         a.Kind,
			VehicleID:    a.Trip.VehicleID,
			VehicleLabel: a.Trip.VehicleLabel,
			TripID:       a.Trip.ID,
			GtfsTripID:   gtfsTripID,
			RouteID:      routeID,
			RaisedAt:     a.Since,
			HasOutbox:    true,
		})
		return s.nextAlertID, nil
	}
	s.nextAlertID++
	return s.nextAlertID, nil
}

func (s *fakeWebhookStore) ClearAlert(_ context.Context, id int64, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearAlertCalls = append(s.clearAlertCalls, clearCall{id: id, at: at})
	if s.clearedHistory == nil {
		s.clearedHistory = make(map[int64]time.Time)
	}
	if _, alreadyCleared := s.clearedHistory[id]; !alreadyCleared {
		s.clearedHistory[id] = at
	}
	s.openAlerts = slices.DeleteFunc(s.openAlerts, func(r alerting.OpenAlertRecord) bool {
		return r.ID == id
	})
	return nil
}

func (s *fakeWebhookStore) ClearAlertsLeftOpen(_ context.Context, keep []int64, at time.Time) (int64, error) {
	s.mu.Lock()
	hook := s.beforeClearLeftOpen
	s.mu.Unlock()
	if hook != nil {
		hook()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearLeftOpenCalls = append(s.clearLeftOpenCalls, at)
	kept := make(map[int64]bool, len(keep))
	for _, id := range keep {
		kept[id] = true
	}
	if s.clearedHistory == nil {
		s.clearedHistory = make(map[int64]time.Time)
	}
	var cleared int64
	s.openAlerts = slices.DeleteFunc(s.openAlerts, func(r alerting.OpenAlertRecord) bool {
		if kept[r.ID] {
			return false
		}
		if _, alreadyCleared := s.clearedHistory[r.ID]; !alreadyCleared {
			s.clearedHistory[r.ID] = at
		}
		cleared++
		return true
	})
	return cleared, nil
}

func (s *fakeWebhookStore) ListOpenAlertHistory(_ context.Context) ([]alerting.OpenAlertRecord, error) {
	s.mu.Lock()
	out := slices.Clone(s.openAlerts)
	hook := s.onListOpen
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return out, nil
}

func (s *fakeWebhookStore) ListUnsentClearedAlertHistory(_ context.Context) ([]alerting.ClearedAlertRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.unsentCleared), nil
}

func (s *fakeWebhookStore) EnqueueAlertWebhook(_ context.Context, entry alerting.WebhookOutboxEntry) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failEnqueue {
		return 0, errors.New("enqueue failed")
	}
	s.nextID++
	entry.ID = s.nextID
	s.enqueued = append(s.enqueued, entry)
	return entry.ID, nil
}

func (s *fakeWebhookStore) ClaimPendingAlertWebhooks(_ context.Context, now time.Time, limit int) ([]alerting.WebhookOutboxEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claims == nil {
		s.claims = make(map[int64]time.Time)
	}
	delivered := make(map[int64]bool)
	for _, id := range s.deliveredIDs {
		delivered[id] = true
	}
	failed := make(map[int64]bool)
	for _, id := range s.failedIDs {
		failed[id] = true
	}

	claimedInBatch := make(map[int64]bool)
	var res []alerting.WebhookOutboxEntry
	for _, e := range s.enqueued {
		if delivered[e.ID] || failed[e.ID] {
			continue
		}
		if claimExpiry, claimed := s.claims[e.ID]; claimed && claimExpiry.After(now) {
			continue
		}
		if !e.NextAttemptAt.IsZero() && e.NextAttemptAt.After(now) {
			continue
		}

		// Don't claim if an earlier row for the same alert is still pending.
		hasPendingEarlier := false
		for _, r := range s.enqueued {
			if r.ID < e.ID && !delivered[r.ID] && !failed[r.ID] {
				var pR, pC map[string]any
				if json.Unmarshal(r.Payload, &pR) == nil && json.Unmarshal(e.Payload, &pC) == nil {
					tripR, _ := pR["trip_id"].(float64)
					tripC, _ := pC["trip_id"].(float64)
					if pR["kind"] == pC["kind"] && int64(tripR) == int64(tripC) && pR["gtfs_trip_id"] == pC["gtfs_trip_id"] {
						hasPendingEarlier = true
						break
					}
				}
			}
		}
		if hasPendingEarlier {
			continue
		}

		s.claims[e.ID] = now.Add(5 * time.Minute)
		claimedInBatch[e.ID] = true
		res = append(res, e)
		if len(res) >= limit {
			break
		}
	}
	return res, nil
}

func (s *fakeWebhookStore) ListScheduledAlertWebhookRetries(_ context.Context, limit int) ([]alerting.WebhookRetrySchedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delivered := make(map[int64]bool)
	for _, id := range s.deliveredIDs {
		delivered[id] = true
	}
	failed := make(map[int64]bool)
	for _, id := range s.failedIDs {
		failed[id] = true
	}

	var out []alerting.WebhookRetrySchedule
	for _, entry := range s.enqueued {
		if delivered[entry.ID] || failed[entry.ID] || entry.Attempts == 0 || !entry.NextAttemptAt.After(time.Now()) {
			continue
		}
		out = append(out, alerting.WebhookRetrySchedule{
			ID:            entry.ID,
			NextAttemptAt: entry.NextAttemptAt,
		})
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (s *fakeWebhookStore) HasPendingAlertWebhook(ctx context.Context, kind string, tripID int64, gtfsTripID string, createdBefore time.Time) (bool, error) {
	s.mu.Lock()
	fn := s.hasPendingFn
	s.mu.Unlock()

	if fn == nil {
		return false, nil
	}
	return fn(ctx, kind, tripID, gtfsTripID, createdBefore)
}

func (s *fakeWebhookStore) MarkAlertWebhookDelivered(_ context.Context, id int64, _ time.Time, _ int) error {
	s.mu.Lock()
	hook := s.onMarkDelivered
	s.mu.Unlock()
	if hook != nil {
		hook()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failDeliver {
		return errors.New("database connection lost")
	}
	delete(s.claims, id)
	s.deliveredIDs = append(s.deliveredIDs, id)
	return nil
}

func (s *fakeWebhookStore) FailAlertWebhookAttempt(_ context.Context, id int64, nextAttempt time.Time, attempts, maxAttempts int, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.claims, id)
	if attempts >= maxAttempts && maxAttempts > 0 {
		s.failedIDs = append(s.failedIDs, id)
	} else {
		for i := range s.enqueued {
			if s.enqueued[i].ID == id {
				s.enqueued[i].Attempts = attempts
				s.enqueued[i].NextAttemptAt = nextAttempt
				break
			}
		}
	}
	return nil
}

func (s *fakeWebhookStore) ReleaseClaimedAlertWebhooks(_ context.Context, ids []int64, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		delete(s.claims, id)
	}
	return nil
}

func (s *fakeWebhookStore) StartAlertWebhookAttempt(_ context.Context, attemptKey string, outboxID int64, startedAt time.Time) (alerting.WebhookAttempt, error) {
	return alerting.WebhookAttempt{
		AttemptKey: attemptKey,
		OutboxID:   outboxID,
		StartedAt:  startedAt,
		Outcome:    alerting.WebhookAttemptInProgress,
	}, nil
}

func (s *fakeWebhookStore) CompleteAlertWebhookAttempt(_ context.Context, c alerting.WebhookAttemptCompletion) (alerting.WebhookAttempt, error) {
	return alerting.WebhookAttempt{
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

func (s *fakeWebhookStore) RecordAlertWebhookAttemptRetryDecision(_ context.Context, d alerting.WebhookAttemptRetryDecision) (alerting.WebhookAttempt, error) {
	return alerting.WebhookAttempt{
		AttemptKey:    d.AttemptKey,
		RetryDecision: d.RetryDecision,
		NextAttemptAt: d.NextAttemptAt,
	}, nil
}

func (s *fakeWebhookStore) CountPendingAlertWebhooks(_ context.Context) (int, error) {
	s.mu.Lock()
	hook := s.onCountPending
	s.mu.Unlock()
	if hook != nil {
		hook()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	delivered := make(map[int64]bool)
	for _, id := range s.deliveredIDs {
		delivered[id] = true
	}
	failed := make(map[int64]bool)
	for _, id := range s.failedIDs {
		failed[id] = true
	}
	count := 0
	for _, e := range s.enqueued {
		if !delivered[e.ID] && !failed[e.ID] {
			count++
		}
	}
	return count, nil
}

func (s *fakeWebhookStore) PruneDeliveredAlertWebhooks(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func TestAlertWebhook_EventIDPersistsAcrossRetries(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK, http.StatusInternalServerError)
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	store := &fakeWebhookStore{}
	timing := idleWebhookTiming()
	timing.Backoff = []time.Duration{10 * time.Millisecond}
	h := alerting.NewAlertWebhookWithStore(cfg, source, alertingtest.OffRouteSettings, nil, timing, store)
	t.Cleanup(h.Stop)

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)

	receiver.WaitFor(t, 2)
	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 2)

	firstID := payloads[0]["id"]
	secondID := payloads[1]["id"]
	assert.NotEmpty(t, firstID)
	assert.Equal(t, firstID, secondID, "the event ID must remain identical across delivery retries")

	require.Eventually(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.deliveredIDs) == 1
	}, 2*time.Second, 10*time.Millisecond)
}

func TestAlertWebhook_StartupReconciliation_PreventsDuplicateRaised(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	store := &fakeWebhookStore{
		openAlerts: []alerting.OpenAlertRecord{
			{
				ID:         101,
				Kind:       alerting.AlertQuiet,
				VehicleID:  "bus-7",
				TripID:     7,
				GtfsTripID: "T1",
				RouteID:    "R1",
				RaisedAt:   alertingtest.AlertT0.Add(2 * time.Minute),
				HasOutbox:  true,
			},
		},
	}
	h := alerting.NewAlertWebhookWithStore(cfg, source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0.Add(5 * time.Minute))

	store.mu.Lock()
	enqueuedCount := len(store.enqueued)
	store.mu.Unlock()
	assert.Zero(t, enqueuedCount, "active alert from store with outbox record should not be enqueued on startup")
	assert.Zero(t, receiver.Count(), "active alert from store with outbox record should not be re-emitted as raised on startup")
}

func TestAlertWebhook_StartupReconciliation_PostsRaisedWhenNotInOutbox(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	store := &fakeWebhookStore{
		openAlerts: []alerting.OpenAlertRecord{
			{
				ID:         101,
				Kind:       alerting.AlertQuiet,
				VehicleID:  "bus-7",
				TripID:     7,
				GtfsTripID: "T1",
				RouteID:    "R1",
				RaisedAt:   alertingtest.AlertT0.Add(2 * time.Minute),
				HasOutbox:  false, // Open in history, but never saved in outbox!
			},
		},
	}
	h := alerting.NewAlertWebhookWithStore(cfg, source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0.Add(5 * time.Minute))

	receiver.WaitFor(t, 1)
	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 1)
	assert.Equal(t, "raised", payloads[0]["event"], "open alert missing from outbox must be posted as raised")
}

func TestAlertWebhook_RestartDeliversPendingOutboxPostWithSameID(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)

	// Receiver 1 is down/failing
	store := &fakeWebhookStore{}
	source := &alertingtest.ScriptedAlerts{}
	cfgDown := alerting.AlertWebhookConfig{
		Host: "127.0.0.1:1",
	}.PostingTo("http://127.0.0.1:1/down")

	timing := idleWebhookTiming()
	timing.Backoff = []time.Duration{time.Hour}
	h1 := alerting.NewAlertWebhookWithStore(cfgDown, source, alertingtest.OffRouteSettings, nil, timing, store)

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h1.Check(alertingtest.AlertT0)

	// Wait until enqueued
	require.Eventually(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.enqueued) == 1
	}, 2*time.Second, 10*time.Millisecond)

	// Stop webhook 1 first: this calls ReleaseClaimedAlertWebhooks and releases the claimed row!
	h1.Stop()

	store.mu.Lock()
	originalEventID := store.enqueued[0].EventID
	store.openAlerts = []alerting.OpenAlertRecord{
		{
			ID:           101,
			Kind:         alerting.AlertQuiet,
			VehicleID:    "bus-7",
			VehicleLabel: "Bus 7",
			TripID:       7,
			GtfsTripID:   "T1",
			RouteID:      "R1",
			RaisedAt:     alertingtest.AlertT0,
			HasOutbox:    true,
		},
	}
	store.mu.Unlock()

	// Receiver is now UP: start webhook 2 with same store
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	cfgUp := alertingtest.ConfigFor(t, receiver)
	h2 := alerting.NewAlertWebhookWithStore(cfgUp, source, alertingtest.OffRouteSettings, nil, timing, store)
	t.Cleanup(h2.Stop)

	// Webhook 2 claims pending outbox post and delivers it
	receiver.WaitFor(t, 1)

	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 1)
	assert.Equal(t, originalEventID, payloads[0]["id"], "post from outbox must keep its original event ID")
	assert.Equal(t, "raised", payloads[0]["event"])

	// Further check should not re-post
	h2.Check(alertingtest.AlertT0.Add(time.Minute))
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 1, receiver.Count(), "active alert must not be re-emitted")
}

func TestAlertWebhook_ClearedWaitsForPendingRaised(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	store := &fakeWebhookStore{}
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	timing := idleWebhookTiming()

	h := alerting.NewAlertWebhookWithStore(cfg, source, alertingtest.OffRouteSettings, nil, timing, store)
	t.Cleanup(h.Stop)

	// Enqueue raised and cleared in outbox
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)

	source.Set(nil)
	h.Check(alertingtest.AlertT0.Add(time.Minute))

	receiver.WaitFor(t, 2)
	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 2)
	assert.Equal(t, "raised", payloads[0]["event"], "raised must be received before cleared")
	assert.Equal(t, "cleared", payloads[1]["event"])
}

func TestAlertWebhook_StartupReconciliation_ClearsAfterSettle(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	alertingtest.ConfigFor(t, receiver)
	// A raise queued before the configuration change still gets its clear.
	t.Setenv("ALERT_WEBHOOK_KINDS", "off_route")
	cfg, err := alerting.AlertWebhookConfigFromEnv()
	require.NoError(t, err)
	store := &fakeWebhookStore{
		openAlerts: []alerting.OpenAlertRecord{
			{
				ID:         101,
				Kind:       alerting.AlertQuiet,
				VehicleID:  "bus-7",
				TripID:     7,
				GtfsTripID: "T1",
				RouteID:    "R1",
				RaisedAt:   alertingtest.AlertT0,
				HasOutbox:  true,
			},
		},
	}
	h := alerting.NewAlertWebhookWithStore(*cfg, source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	source.Set(nil)

	// Check 1: within settle period
	h.Check(alertingtest.AlertT0.Add(5 * time.Minute))
	assert.Zero(t, receiver.Count(), "alert should not clear prematurely during settle window")

	// Check 2: after settle period (20 minutes after start)
	h.Check(alertingtest.AlertT0.Add(20 * time.Minute))
	receiver.WaitFor(t, 1)

	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 1)
	assert.Equal(t, "cleared", payloads[0]["event"])
	assert.Equal(t, "quiet", payloads[0]["kind"])
	assert.Equal(t, "bus-7", payloads[0]["vehicle_id"])

	store.mu.Lock()
	assert.Equal(t, alertingtest.AlertT0.Add(5*time.Minute), store.clearedHistory[101], "unseen pre-restart alert must clear at started rather than now")
	store.mu.Unlock()
}

func TestAlertWebhook_StartupReconciliation_ClearTimestamps(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	reappeared := alertOn("bus-8", 8)
	store := &fakeWebhookStore{
		openAlerts: []alerting.OpenAlertRecord{
			{
				ID:         101,
				Kind:       alerting.AlertQuiet,
				VehicleID:  "bus-7",
				TripID:     7,
				GtfsTripID: "T1",
				RouteID:    "R1",
				RaisedAt:   alertingtest.AlertT0,
				HasOutbox:  true,
			},
			{
				ID:         102,
				Kind:       reappeared.Kind,
				VehicleID:  reappeared.Trip.VehicleID,
				TripID:     reappeared.Trip.ID,
				GtfsTripID: reappeared.Trip.GtfsTripID,
				RouteID:    reappeared.Trip.RouteID,
				RaisedAt:   alertingtest.AlertT0,
				HasOutbox:  true,
			},
		},
	}
	h := alerting.NewAlertWebhookWithStore(alertingtest.ConfigFor(t, receiver), source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	startTime := alertingtest.AlertT0.Add(5 * time.Minute)
	clearTime := alertingtest.AlertT0.Add(20 * time.Minute)

	// Only bus-8 reappears during settle; bus-7 stays absent.
	source.Set(nil, reappeared)
	h.Check(startTime)

	// Both clear past the settle window.
	source.Set(nil)
	h.Check(clearTime)
	receiver.WaitFor(t, 2)

	store.mu.Lock()
	assert.Equal(t, startTime, store.clearedHistory[101], "pre-restart alert that never returned clears at started")
	assert.Equal(t, clearTime, store.clearedHistory[102], "pre-restart alert observed during settle clears at now")
	store.mu.Unlock()
}

func TestStartAlertJobs_PreRestartClearUsesWatchingSince(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	cfg := alertingtest.ConfigFor(t, receiver)
	watchingSince := time.Now().Add(-20 * time.Minute)
	watcher := alerting.NewAlertWatcher(&alertingtest.TripLister{}, alertingtest.OffRouteSettings)
	watcher.SetWatchingSince(watchingSince)

	listed := make(chan struct{})
	var listedOnce sync.Once
	store := &fakeWebhookStore{
		openAlerts: []alerting.OpenAlertRecord{
			{
				ID:         101,
				Kind:       alerting.AlertQuiet,
				VehicleID:  "bus-7",
				TripID:     7,
				GtfsTripID: "T1",
				RouteID:    "R1",
				RaisedAt:   watchingSince.Add(-10 * time.Minute),
				HasOutbox:  true,
			},
		},
		onListOpen: func() {
			listedOnce.Do(func() { close(listed) })
		},
		beforeClearLeftOpen: func() {
			select {
			case <-listed:
			case <-time.After(2 * time.Second):
			}
		},
	}
	timing := alertingtest.WebhookTiming()
	stop := alerting.StartAlertJobs(store, watcher, func() *rider.Index { return nil }, &cfg, timing)
	t.Cleanup(stop)

	receiver.WaitFor(t, 1)
	require.Eventually(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.clearAlertCalls) > 0 && len(store.clearLeftOpenCalls) > 0
	}, 5*time.Second, time.Millisecond)

	store.mu.Lock()
	assert.Contains(t, store.clearAlertCalls, clearCall{id: 101, at: watchingSince}, "alertWebhook.ClearAlert must pass alerts.watchingSince")
	assert.Contains(t, store.clearLeftOpenCalls, watchingSince, "AlertRecorder.ClearAlertsLeftOpen must pass alerts.watchingSince")
	assert.Equal(t, watchingSince, store.clearedHistory[101])
	store.mu.Unlock()
}

func TestAlertWebhook_GracefulDrain(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	h := alerting.NewAlertWebhook(cfg, source, alertingtest.OffRouteSettings, nil, idleWebhookTiming())
	t.Cleanup(h.Stop)

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer drainCancel()
	err := h.Drain(drainCtx)
	require.NoError(t, err)
	assert.Equal(t, 1, receiver.Count())
}

func TestAlertWebhook_StatsCounters(t *testing.T) {
	t.Run("delivered", func(t *testing.T) {
		receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
		source := &alertingtest.ScriptedAlerts{}
		cfg := alertingtest.ConfigFor(t, receiver)
		store := &fakeWebhookStore{}
		timing := idleWebhookTiming()

		h := alerting.NewAlertWebhookWithStore(cfg, source, alertingtest.OffRouteSettings, nil, timing, store)
		t.Cleanup(h.Stop)

		ctx := context.Background()
		initial := h.Stats(ctx)
		assert.Equal(t, 0, initial.Pending)
		assert.Equal(t, uint64(0), initial.Delivered)
		assert.Equal(t, uint64(0), initial.Failed)
		assert.Equal(t, uint64(0), initial.Attempts)

		// Emit one alert
		source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
		h.Check(alertingtest.AlertT0)
		receiver.WaitFor(t, 1)

		require.Eventually(t, func() bool {
			s := h.Stats(ctx)
			return s.Delivered == 1 && s.Failed == 0 && s.Attempts == 1 && s.Pending == 0
		}, 2*time.Second, 10*time.Millisecond)
	})

	t.Run("failed", func(t *testing.T) {
		alertingtest.CaptureWebhookLogs(t)
		receiver := alertingtest.NewWebhookReceiver(t, http.StatusInternalServerError)
		source := &alertingtest.ScriptedAlerts{}
		cfg := alertingtest.ConfigFor(t, receiver)
		store := &fakeWebhookStore{}
		timing := idleWebhookTiming()
		expectedAttempts := 1 + len(timing.Backoff)
		timing.MaxAttempts = expectedAttempts

		h := alerting.NewAlertWebhookWithStore(cfg, source, alertingtest.OffRouteSettings, nil, timing, store)
		t.Cleanup(h.Stop)

		ctx := context.Background()
		source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
		h.Check(alertingtest.AlertT0)
		receiver.WaitFor(t, expectedAttempts)

		require.Eventually(t, func() bool {
			s := h.Stats(ctx)
			return s.Delivered == 0 && s.Failed == 1 && s.Attempts == uint64(expectedAttempts) && s.Pending == 0
		}, 2*time.Second, 10*time.Millisecond)
	})
}

func TestAlertWebhook_FailedMarkDeliveredDoesNotBlockOtherAlerts(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	store := &fakeWebhookStore{}
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	timing := idleWebhookTiming()

	h := alerting.NewAlertWebhookWithStore(cfg, source, alertingtest.OffRouteSettings, nil, timing, store)
	t.Cleanup(h.Stop)

	// Simulate MarkAlertWebhookDelivered failing for bus-7's quiet alert
	store.mu.Lock()
	store.failDeliver = true
	store.mu.Unlock()

	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)

	// Wait until raised post is received by receiver
	receiver.WaitFor(t, 1)

	// Clear bus-7's alert
	source.Set(nil)
	h.Check(alertingtest.AlertT0.Add(time.Minute))

	// Now raise a new alert for a different vehicle (bus-8)
	source.Set(nil, alertingtest.Alert(alerting.AlertNotMoving, alertingtest.AlertT0.Add(2*time.Minute), alertingtest.AlertTrip("bus-8", alertingtest.AlertT0), alertingtest.AlertT0.Add(6*time.Minute)))
	h.Check(alertingtest.AlertT0.Add(2 * time.Minute))

	// Bus-8's alert must be delivered without being blocked by bus-7's held clear!
	receiver.WaitFor(t, 2)
	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 2)
	assert.Equal(t, "bus-7", payloads[0]["vehicle_id"])
	assert.Equal(t, "bus-8", payloads[1]["vehicle_id"])
}

func TestAlertWebhook_ClearFollowedByNewRaisePreservesOrder(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	store := &fakeWebhookStore{}
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	timing := idleWebhookTiming()

	h := alerting.NewAlertWebhookWithStore(cfg, source, alertingtest.OffRouteSettings, nil, timing, store)
	t.Cleanup(h.Stop)

	// 1. Initial raised
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0)

	// 2. Cleared
	source.Set(nil)
	h.Check(alertingtest.AlertT0.Add(time.Minute))

	// 3. Raised again
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h.Check(alertingtest.AlertT0.Add(2 * time.Minute))

	// All 3 events delivered in proper sequence: raised, cleared, raised
	receiver.WaitFor(t, 3)
	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 3)
	assert.Equal(t, "raised", payloads[0]["event"])
	assert.Equal(t, "cleared", payloads[1]["event"])
	assert.Equal(t, "raised", payloads[2]["event"])
}

func TestAlertWebhook_AlertReturningWithSameSinceIsDelivered(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	store := &fakeWebhookStore{}
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	timing := idleWebhookTiming()

	h := alerting.NewAlertWebhookWithStore(cfg, source, alertingtest.OffRouteSettings, nil, timing, store)
	t.Cleanup(h.Stop)

	// Raise alert at AlertT0 with fixed Since time
	alert := alertingtest.WebhookAlert(alerting.AlertNotMoving)
	source.Set(nil, alert)
	h.Check(alertingtest.AlertT0)

	// Clear alert
	source.Set(nil)
	h.Check(alertingtest.AlertT0.Add(time.Minute))

	// Vehicle reports again: alert returns with the exact same Since timestamp
	source.Set(nil, alert)
	h.Check(alertingtest.AlertT0.Add(2 * time.Minute))

	receiver.WaitFor(t, 3)
	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 3)
	assert.Equal(t, "raised", payloads[0]["event"])
	assert.Equal(t, "cleared", payloads[1]["event"])
	assert.Equal(t, "raised", payloads[2]["event"])
	assert.NotEqual(t, payloads[0]["id"], payloads[2]["id"], "returning alert must have a fresh random UUID event ID")
}

func TestAlertWebhook_OutboxLogsOncePerAlertOnFailure(t *testing.T) {
	logs := alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusNotFound)
	source := &alertingtest.ScriptedAlerts{}
	cfg := alertingtest.ConfigFor(t, receiver)
	store := &fakeWebhookStore{}
	timing := idleWebhookTiming()

	h := alerting.NewAlertWebhookWithStore(cfg, source, alertingtest.OffRouteSettings, nil, timing, store)
	t.Cleanup(h.Stop)

	// Post 3 different alerts from outbox, all failing with 404
	source.Set(nil, alertOn("bus-1", 1), alertOn("bus-2", 2), alertOn("bus-3", 3))
	h.Check(alertingtest.AlertT0)

	receiver.WaitFor(t, 3)

	// Should log 3 separate errors, one for each alert key
	require.Eventually(t, func() bool {
		return failuresFor(logs, "bus-1") == 1 && failuresFor(logs, "bus-2") == 1 && failuresFor(logs, "bus-3") == 1
	}, 5*time.Second, 10*time.Millisecond)
}

func TestAlertWebhook_StartupReconciliation_EnqueuesUnsentClearedFromCrash(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	trip := alertingtest.AlertTrip("bus-7", alertingtest.AlertT0)
	store := &fakeWebhookStore{
		unsentCleared: []alerting.ClearedAlertRecord{
			{
				ID:           202,
				Kind:         alerting.AlertQuiet,
				TripID:       trip.ID,
				GtfsTripID:   trip.GtfsTripID,
				VehicleID:    trip.VehicleID,
				VehicleLabel: trip.VehicleLabel,
				RouteID:      trip.RouteID,
				RaisedAt:     alertingtest.AlertT0,
				ClearedAt:    alertingtest.AlertT0.Add(10 * time.Minute),
			},
		},
	}
	h := alerting.NewAlertWebhookWithStore(alertingtest.ConfigFor(t, receiver), source, alertingtest.OffRouteSettings, nil, idleWebhookTiming(), store)
	t.Cleanup(h.Stop)

	receiver.WaitFor(t, 1)
	assert.Equal(t, 1, receiver.Count())
	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 1)
	assert.Equal(t, "cleared", payloads[0]["event"])
	assert.Equal(t, alerting.AlertQuiet, payloads[0]["kind"])
}

func TestAlertWebhook_TransientClearClosesHistoryAndPreventsDuplicateClearedOnRestart(t *testing.T) {
	receiver1 := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	store := &fakeWebhookStore{trackOpenHistory: true}
	timing := idleWebhookTiming()

	h1 := alerting.NewAlertWebhookWithStore(alertingtest.ConfigFor(t, receiver1), source, alertingtest.OffRouteSettings, nil, timing, store)

	// 1. Transient alert is raised and cleared before AlertRecorder sees it.
	source.Set(nil, alertingtest.WebhookAlert(alerting.AlertQuiet))
	h1.Check(alertingtest.AlertT0)

	clearTime := alertingtest.AlertT0.Add(time.Minute)
	source.Set(nil)
	h1.Check(clearTime)

	receiver1.WaitFor(t, 2)
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer drainCancel()
	require.NoError(t, h1.Drain(drainCtx))
	h1.Stop()

	store.mu.Lock()
	require.Empty(t, store.openAlerts, "transient clear must remove the alert from open history")
	assert.Equal(t, clearTime, store.clearedHistory[1])
	require.Len(t, store.enqueued, 2)
	require.NotNil(t, store.enqueued[1].AlertHistoryID)
	assert.Equal(t, int64(1), *store.enqueued[1].AlertHistoryID)
	store.mu.Unlock()

	// 2. Restart past the settle window must not emit a duplicate cleared webhook,
	// and a subsequent recurrence must receive a fresh alert_history ID.
	receiver2 := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	h2 := alerting.NewAlertWebhookWithStore(alertingtest.ConfigFor(t, receiver2), source, alertingtest.OffRouteSettings, nil, timing, store)
	t.Cleanup(h2.Stop)

	h2.Check(clearTime.Add(20 * time.Minute))
	drainCtx2, drainCancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer drainCancel2()
	require.NoError(t, h2.Drain(drainCtx2))
	assert.Equal(t, 0, receiver2.Count(), "restart must not emit a duplicate cleared webhook")

	recurred := alertingtest.WebhookAlert(alerting.AlertQuiet)
	recurred.Since = clearTime.Add(21 * time.Minute)
	source.Set(nil, recurred)
	h2.Check(clearTime.Add(21 * time.Minute))
	receiver2.WaitFor(t, 1)

	store.mu.Lock()
	require.Len(t, store.enqueued, 3)
	require.NotNil(t, store.enqueued[2].AlertHistoryID)
	assert.Equal(t, int64(2), *store.enqueued[2].AlertHistoryID, "recurrence must create a new history row instead of reusing the cleared one")
	store.mu.Unlock()
}

func TestAlertWebhook_HeldFallbackRemainsAheadOfNewFallback(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}

	lookupStarted := make(chan struct{})
	releaseLookup := make(chan struct{})
	var lookupMu sync.Mutex
	lookupCalls := 0

	store := &fakeWebhookStore{
		failEnqueue: true,
		hasPendingFn: func(ctx context.Context, _ string, _ int64, _ string, _ time.Time) (bool, error) {
			lookupMu.Lock()
			lookupCalls++
			call := lookupCalls
			lookupMu.Unlock()

			if call == 1 {
				close(lookupStarted)
				select {
				case <-releaseLookup:
					return true, nil
				case <-ctx.Done():
					return false, ctx.Err()
				}
			}
			return false, nil
		},
	}

	h := alerting.NewAlertWebhookWithStore(
		alertingtest.ConfigFor(t, receiver),
		source,
		alertingtest.OffRouteSettings,
		nil,
		idleWebhookTiming(),
		store,
	)
	t.Cleanup(h.Stop)

	// The raise becomes an in-memory fallback and pauses during its pending-row lookup.
	source.Set(nil, alertOn("bus-1", 1))
	h.Check(alertingtest.AlertT0)

	select {
	case <-lookupStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the first pending-row lookup")
	}

	// Add a later fallback for the same alert while the earlier one is held.
	source.Set(nil)
	h.Check(alertingtest.AlertT0.Add(time.Minute))
	close(releaseLookup)

	receiver.WaitFor(t, 2)
	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 2)
	assert.Equal(t, "raised", payloads[0]["event"], "the held event must stay ahead")
	assert.Equal(t, "cleared", payloads[1]["event"])
}

func TestAlertWebhook_HeldFallbackCountsWaitingAndPending(t *testing.T) {
	ctx := context.Background()
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	store := &fakeWebhookStore{}

	h := alerting.NewAlertWebhookWithStore(
		alertingtest.ConfigFor(t, receiver),
		source,
		alertingtest.OffRouteSettings,
		nil,
		idleWebhookTiming(),
		store,
	)
	t.Cleanup(h.Stop)

	// A held in-memory fallback is counted when the database count succeeds.
	h.SetHeldCountsForTest(1, 1)

	assert.Equal(t, 1, h.Status().Waiting)
	assert.Equal(t, 1, h.Stats(ctx).Pending)
}

func TestAlertWebhook_PendingFallbackDoesNotBlockOtherAlert(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	store := &fakeWebhookStore{
		failEnqueue: true,
		hasPendingFn: func(_ context.Context, _ string, tripID int64, _ string, _ time.Time) (bool, error) {
			return tripID == 1, nil
		},
	}

	h := alerting.NewAlertWebhookWithStore(
		alertingtest.ConfigFor(t, receiver),
		source,
		alertingtest.OffRouteSettings,
		nil,
		idleWebhookTiming(),
		store,
	)
	t.Cleanup(h.Stop)

	source.Set(nil, alertOn("bus-1", 1), alertOn("bus-2", 2))
	h.Check(alertingtest.AlertT0)

	receiver.WaitFor(t, 1)
	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 1)
	assert.Equal(t, "bus-2", payloads[0]["vehicle_id"])
}

func TestAlertWebhook_PendingLookupErrorHoldsFallbackButNotOtherAlert(t *testing.T) {
	alertingtest.CaptureWebhookLogs(t)

	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	store := &fakeWebhookStore{
		failEnqueue: true,
		hasPendingFn: func(_ context.Context, _ string, tripID int64, _ string, _ time.Time) (bool, error) {
			if tripID == 1 {
				return false, errors.New("lookup unavailable")
			}
			return false, nil
		},
	}

	h := alerting.NewAlertWebhookWithStore(
		alertingtest.ConfigFor(t, receiver),
		source,
		alertingtest.OffRouteSettings,
		nil,
		idleWebhookTiming(),
		store,
	)
	t.Cleanup(h.Stop)

	source.Set(nil, alertOn("bus-1", 1), alertOn("bus-2", 2))
	h.Check(alertingtest.AlertT0)

	receiver.WaitFor(t, 1)
	payloads := receiver.Payloads(t)
	require.Len(t, payloads, 1)
	assert.Equal(t, "bus-2", payloads[0]["vehicle_id"])
}

func TestAlertWebhook_StopPersistsHeldFallback(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	store := &fakeWebhookStore{
		hasPendingFn: func(
			_ context.Context,
			_ string,
			tripID int64,
			_ string,
			_ time.Time,
		) (bool, error) {
			return tripID == 1, nil
		},
	}

	h := alerting.NewAlertWebhookWithStore(
		alertingtest.ConfigFor(t, receiver),
		source,
		alertingtest.OffRouteSettings,
		nil,
		idleWebhookTiming(),
		store,
	)
	t.Cleanup(h.Stop)

	// Enqueue a durable raise first.
	source.Set(nil, alertOn("bus-1", 1))
	h.Check(alertingtest.AlertT0)

	// Make the clear fall back to memory and remain held behind that raise.
	store.mu.Lock()
	store.failEnqueue = true
	store.mu.Unlock()

	source.Set(nil)
	h.Check(alertingtest.AlertT0.Add(time.Minute))

	// Shutdown persistence can now write the held fallback.
	store.mu.Lock()
	store.failEnqueue = false
	store.mu.Unlock()

	h.Stop()

	store.mu.Lock()
	enqueued := append([]alerting.WebhookOutboxEntry(nil), store.enqueued...)
	store.mu.Unlock()

	var cleared []alerting.WebhookOutboxEntry
	for _, entry := range enqueued {
		if entry.EventType == "cleared" {
			cleared = append(cleared, entry)
		}
	}

	require.Len(t, cleared, 1)
	assert.NotEmpty(t, cleared[0].EventID)
	assert.NotNil(t, cleared[0].AlertHistoryID)
}

func TestAlertWebhookRecoveredClearDoesNotPrecedeRaisedEvent(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}

	raisedAt := alertingtest.AlertT0
	clearedAt := raisedAt
	raisedEventCreatedAt := raisedAt
	wantCreatedAt := raisedEventCreatedAt.Add(time.Microsecond)

	store := &fakeWebhookStore{
		unsentCleared: []alerting.ClearedAlertRecord{{
			ID:                   7,
			Kind:                 string(alerting.AlertQuiet),
			VehicleID:            "bus-1",
			VehicleLabel:         "Bus 1",
			TripID:               1,
			GtfsTripID:           "trip-1",
			RouteID:              "route-1",
			RaisedAt:             raisedAt,
			ClearedAt:            clearedAt,
			RaisedEventCreatedAt: raisedEventCreatedAt,
		}},
	}

	h := alerting.NewAlertWebhookWithStore(
		alertingtest.ConfigFor(t, receiver),
		source,
		alertingtest.OffRouteSettings,
		nil,
		idleWebhookTiming(),
		store,
	)
	t.Cleanup(h.Stop)

	require.Eventually(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.enqueued) == 1
	}, 2*time.Second, 10*time.Millisecond)

	store.mu.Lock()
	entry := store.enqueued[0]
	store.mu.Unlock()

	assert.Equal(t, "cleared", entry.EventType)
	assert.Equal(t, wantCreatedAt, entry.CreatedAt,
		"recovered clear must not be ordered before its raised webhook")
}

func TestAlertWebhook_DrainWaitsForHeldFallback(t *testing.T) {
	receiver := alertingtest.NewWebhookReceiver(t, http.StatusOK)
	source := &alertingtest.ScriptedAlerts{}
	lookupStarted := make(chan struct{}, 1)

	store := &fakeWebhookStore{
		failEnqueue: true,
		hasPendingFn: func(
			_ context.Context,
			_ string,
			_ int64,
			_ string,
			_ time.Time,
		) (bool, error) {
			select {
			case lookupStarted <- struct{}{}:
			default:
			}
			return true, nil
		},
	}

	h := alerting.NewAlertWebhookWithStore(
		alertingtest.ConfigFor(t, receiver),
		source,
		alertingtest.OffRouteSettings,
		nil,
		idleWebhookTiming(),
		store,
	)
	t.Cleanup(h.Stop)

	source.Set(nil, alertOn("bus-1", 1))
	h.Check(alertingtest.AlertT0)

	select {
	case <-lookupStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the pending-row lookup")
	}

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer drainCancel()

	err := h.Drain(drainCtx)
	require.ErrorIs(t, err, context.DeadlineExceeded,
		"Drain must keep waiting while a fallback is held")
}
