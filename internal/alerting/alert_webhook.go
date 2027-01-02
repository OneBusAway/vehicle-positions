package alerting

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/google/uuid"
)

// The two events the webhook sends for each alert.
const (
	alertRaised  = "raised"
	alertCleared = "cleared"
)

// The headers that carry a signed post's signature, as configuration.md
// describes them to whoever verifies it.
const (
	alertWebhookTimestampHeader = "X-Alert-Timestamp"
	alertWebhookSignatureHeader = "X-Alert-Signature"
)

// googleChatHost is Google Chat's webhook host. Google Chat refuses a message
// with any field it does not know, so it is sent only the text.
const googleChatHost = "chat.googleapis.com"

// AlertWebhookTiming is how often the webhook works the alerts out and how it
// sends them. The server always passes DefaultAlertWebhookTiming. The fields
// are there to be set by the tests that start the jobs, which cannot wait 30
// seconds for a check.
type AlertWebhookTiming struct {
	// Interval is the time between two checks.
	Interval time.Duration
	// Timeout bounds one attempt at a post.
	Timeout time.Duration
	// Backoff is the wait before each retry in the first claim's inline burst;
	// there are as many inline retries as waits.
	Backoff []time.Duration
	// RetrySchedule is the delay before each durable retry round after the
	// first claim's inline burst fails, clamped to the last entry beyond the
	// slice. Empty slices use the default schedule.
	RetrySchedule []time.Duration
	// MaxAttempts caps the counted delivery attempts across all durable claims
	// before an outbox row is marked failed; see uncounted for the others.
	// Non-positive values use the default cap.
	MaxAttempts int
	// MaxRetryAfter caps a receiver-requested Retry-After delay. Non-positive
	// values use the 24-hour default.
	MaxRetryAfter time.Duration
	// QueueSize is how many posts may wait to be sent.
	QueueSize int
}

// DefaultAlertWebhookTiming is the timing main uses.
//
// A check every 30 seconds is the Alerts page's reload, so a phone hears of an
// alert no later than a dispatcher watching the page sees it. A check is the
// read a load of the page makes, so it costs the database what one open Alerts
// page already does, and 30 seconds is a sixth of the shortest default
// threshold, ALERT_QUIET_AFTER.
//
// A chat service answers in well under a second, so the 5-second timeout only
// has to ride out a slow mobile link. On the first claim, retries after 1, 2
// and 4 seconds outlast a dropped connection or a receiver restarting, and the
// worst case for that inline burst, four timeouts and the three waits, is 27
// seconds, under one check. If a durable post still fails transiently after
// that burst, it is scheduled back in the outbox for single-attempt rounds
// after 30s, 1m, 2m, 5m, 15m and 30m up to 10 total attempts: 27s for the
// first burst, 53m30s of waits and 30s of timeouts across the six follow-up
// attempts, or 54m27s in the worst case without a Retry-After.
// A pilot fleet does not raise or clear 100 alerts between two checks, so the
// queue fills only when the receiver has been down a while, and then the
// newest posts are the ones worth keeping.
func DefaultAlertWebhookTiming() AlertWebhookTiming {
	return AlertWebhookTiming{
		Interval:      30 * time.Second,
		Timeout:       5 * time.Second,
		Backoff:       []time.Duration{time.Second, 2 * time.Second, 4 * time.Second},
		RetrySchedule: []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute},
		MaxAttempts:   10,
		MaxRetryAfter: 24 * time.Hour,
		QueueSize:     100,
	}
}

// AlertWebhookConfig is where the alert webhook posts and what it puts in.
type AlertWebhookConfig struct {
	// url is ALERT_WEBHOOK_URL. A chat service's webhook URL carries its
	// credential in the path, so the URL is never logged.
	url string
	// Host is the URL's host, all of it the logs name.
	Host string
	// Secret is ALERT_WEBHOOK_SECRET, nil when posts go unsigned.
	Secret []byte
	// TextOnly is set for Google Chat, which gets only the text.
	TextOnly bool
	// PublicURL is PUBLIC_URL with no trailing slash, "" when posts carry no
	// link.
	PublicURL string
	// kinds limits new raises to ALERT_WEBHOOK_KINDS. Nil includes every kind.
	kinds map[string]struct{}
}

// AlertWebhookConfigFromEnv reads ALERT_WEBHOOK_URL, ALERT_WEBHOOK_SECRET,
// ALERT_WEBHOOK_KINDS and PUBLIC_URL. It returns nil when ALERT_WEBHOOK_URL
// is unset. Invalid settings fail at startup. PUBLIC_URL is checked even when
// the webhook is off.
func AlertWebhookConfigFromEnv() (*AlertWebhookConfig, error) {
	publicURL, err := parsePublicURL(os.Getenv("PUBLIC_URL"))
	if err != nil {
		return nil, err
	}
	raw := strings.TrimSpace(os.Getenv("ALERT_WEBHOOK_URL"))
	if raw == "" {
		return nil, nil
	}
	u, err := parseHTTPURL("ALERT_WEBHOOK_URL", raw)
	if err != nil {
		return nil, err
	}
	kinds, err := parseWebhookKinds(os.Getenv("ALERT_WEBHOOK_KINDS"))
	if err != nil {
		return nil, err
	}
	cfg := &AlertWebhookConfig{
		url:       raw,
		Host:      u.Host,
		TextOnly:  strings.EqualFold(u.Hostname(), googleChatHost),
		PublicURL: publicURL,
		kinds:     kinds,
	}
	if secret := os.Getenv("ALERT_WEBHOOK_SECRET"); secret != "" {
		cfg.Secret = []byte(secret)
	}
	return cfg, nil
}

func parseWebhookKinds(raw string) (map[string]struct{}, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	kinds := make(map[string]struct{})
	for value := range strings.SplitSeq(raw, ",") {
		kind := strings.TrimSpace(value)
		switch kind {
		case AlertQuiet, AlertNotMoving, AlertOffRoute, AlertNotStarted, AlertBunched:
			kinds[kind] = struct{}{}
		default:
			return nil, fmt.Errorf("ALERT_WEBHOOK_KINDS must contain comma-separated alert kinds: %s, %s, %s, %s, %s",
				AlertQuiet, AlertNotMoving, AlertOffRoute, AlertNotStarted, AlertBunched)
		}
	}
	return kinds, nil
}

// parsePublicURL reads PUBLIC_URL, the address dispatchers open the admin site
// at, such as https://tracker.example.org. It returns "" when it is unset.
func parsePublicURL(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	u, err := parseHTTPURL("PUBLIC_URL", v)
	if err != nil {
		return "", err
	}
	if u.User != nil {
		return "", errors.New("PUBLIC_URL must not carry a username or password: it is sent in every alert")
	}
	if u.RawQuery != "" {
		return "", errors.New("PUBLIC_URL must not have a query")
	}
	if u.Fragment != "" {
		return "", errors.New("PUBLIC_URL must not have a fragment")
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

// parseHTTPURL parses raw, the value of the setting name, as an http or https
// URL with a host. Its errors name the setting and what is wrong with it, never
// the value: they go to the startup log, and the value can be a credential.
func parseHTTPURL(name, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		// Not wrapped: url.Parse's error repeats the value.
		return nil, fmt.Errorf("%s is not a valid URL", name)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, fmt.Errorf("%s must start with http:// or https://", name)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("%s has no host", name)
	}
	return u, nil
}

// AlertSource is where the webhook reads the alerts: the AlertWatcher.
type AlertSource interface {
	List(ctx context.Context, now time.Time) ([]AlertEntry, error)
}

// OpenAlertRecord is an alert that is currently open in alert_history.
type OpenAlertRecord struct {
	ID           int64
	Kind         string
	VehicleID    string
	VehicleLabel string
	TripID       int64
	GtfsTripID   string
	RouteID      string
	RaisedAt     time.Time
	HasOutbox    bool
}

// ClearedAlertRecord is an alert cleared in alert_history whose clear may need
// reconciliation if not yet recorded in the outbox.
type ClearedAlertRecord struct {
	ID                   int64
	Kind                 string
	VehicleID            string
	VehicleLabel         string
	TripID               int64
	GtfsTripID           string
	RouteID              string
	RaisedAt             time.Time
	ClearedAt            time.Time
	RaisedEventCreatedAt time.Time
}

// WebhookOutboxEntry is a durable alert webhook delivery record.
type WebhookOutboxEntry struct {
	ID             int64
	EventID        string
	AlertHistoryID *int64
	EventType      string
	Payload        []byte
	Status         string
	Attempts       int
	NextAttemptAt  time.Time
	LastError      string
	CreatedAt      time.Time
	AlertOver      bool
	Superseded     bool
	DeliveredAt    *time.Time
}

// WebhookDeliveryCountCap caps CountRecentAlertWebhooks so counting stops
// at 501; a count of 501 means "more than 500".
const WebhookDeliveryCountCap = 501

// WebhookDeliveryFilter narrows the outbox rows returned by
// ListRecentAlertWebhooks and CountRecentAlertWebhooks. Status is "",
// "delivered", "failed", or "pending" ("" matches all statuses).
type WebhookDeliveryFilter struct {
	Status    string
	Kind      string
	TripQuery string
	Limit     int
	Offset    int
}

// WebhookRetrySchedule is a pending outbox event scheduled for a future retry.
type WebhookRetrySchedule struct {
	ID            int64
	NextAttemptAt time.Time
}

// AlertWebhookStore is where the alert webhook persists outbox deliveries
// and reconciles active alerts across restarts.
type AlertWebhookStore interface {
	RaiseAlert(ctx context.Context, a AlertEntry) (int64, error)
	ClearAlert(ctx context.Context, id int64, at time.Time) error
	ListOpenAlertHistory(ctx context.Context) ([]OpenAlertRecord, error)
	ListUnsentClearedAlertHistory(ctx context.Context) ([]ClearedAlertRecord, error)
	EnqueueAlertWebhook(ctx context.Context, entry WebhookOutboxEntry) (int64, error)
	ClaimPendingAlertWebhooks(ctx context.Context, now time.Time, limit int) ([]WebhookOutboxEntry, error)
	ListScheduledAlertWebhookRetries(ctx context.Context, limit int) ([]WebhookRetrySchedule, error)
	HasPendingAlertWebhook(ctx context.Context, kind string, tripID int64, gtfsTripID string, createdBefore time.Time) (bool, error)
	ReleaseClaimedAlertWebhooks(ctx context.Context, ids []int64, now time.Time) error
	CountPendingAlertWebhooks(ctx context.Context) (int, error)
	MarkAlertWebhookDelivered(ctx context.Context, id int64, at time.Time, attempts int) error
	FailAlertWebhookAttempt(ctx context.Context, id int64, nextAttempt time.Time, attempts int, maxAttempts int, lastErr string) error
	PruneDeliveredAlertWebhooks(ctx context.Context, cutoff time.Time) (int64, error)
	StartAlertWebhookAttempt(ctx context.Context, attemptKey string, outboxID int64, startedAt time.Time) (WebhookAttempt, error)
	CompleteAlertWebhookAttempt(ctx context.Context, completion WebhookAttemptCompletion) (WebhookAttempt, error)
	RecordAlertWebhookAttemptRetryDecision(ctx context.Context, decision WebhookAttemptRetryDecision) (WebhookAttempt, error)
}

// alertKey tells one alert from another. A trip has at most one alert of each
// kind at a time, and a not-started alert is about the trip after it. The
// since is left out: a not-moving vehicle's can shift while the alert stays.
type alertKey struct {
	kind     string
	tripID   int64
	nextTrip string
}

func keyOf(a AlertEntry) alertKey {
	key := alertKey{kind: a.Kind, tripID: a.Trip.ID}
	if a.NextTrip != nil {
		key.nextTrip = a.NextTrip.GtfsTripID
	}
	return key
}

// alertWebhookPayload is the body of a post. It carries what a dispatcher
// needs to find the vehicle and the trip, and no driver, email or position:
// it leaves the server for a chat service.
type alertWebhookPayload struct {
	ID           string `json:"id"`
	Event        string `json:"event"`
	Kind         string `json:"kind"`
	VehicleID    string `json:"vehicle_id"`
	VehicleLabel string `json:"vehicle_label"`
	// RouteID, RouteShortName and GtfsTripID are the trip a not-started
	// alert is about, the trip running for the others. RouteShortName is ""
	// when the schedule gives the route none.
	RouteID        string `json:"route_id"`
	RouteShortName string `json:"route_short_name"`
	GtfsTripID     string `json:"gtfs_trip_id"`
	// TripID is the trip whose page Link opens: the one running, or for a
	// not-started alert the vehicle's last.
	TripID int64     `json:"trip_id"`
	Since  time.Time `json:"since"`
	Link   string    `json:"link,omitempty"`
	Text   string    `json:"text"`
}

type alertWebhookEvent struct {
	key            alertKey
	payload        alertWebhookPayload
	outboxID       int64
	alertHistoryID *int64
	attempts       int
	// createdAt is when the event was built, so an in-memory fallback waits
	// only behind durable rows for the same alert that are older than it.
	createdAt time.Time
}

type webhookDeliveryResult struct {
	attempts       int
	err            error
	retryAt        time.Time
	attemptKey     string
	metadataBudget *webhookMetadataBudget
	nonRetryable   bool
	// retryAfter is how long the receiver asked to be left alone.
	retryAfter time.Duration
}

// uncounted takes back the attempt of a post the receiver put off with a
// Retry-After. A rate limit puts most posts of a burst off many times, and they
// would all run out of attempts if those counted. The random extra wait keeps
// the posts of a burst from coming back together, and as it grows with the
// post's age, a receiver that keeps asking for a second is not asked every
// second. The attempts of a post an hour old count, so it is given up in the
// end. One attempt always stays on record, because none would mean a new post.
func (r webhookDeliveryResult) uncounted(age time.Duration) webhookDeliveryResult {
	if r.retryAfter <= 0 || age >= time.Hour {
		return r
	}
	r.attempts = max(r.attempts-1, 1)
	r.retryAt = time.Now().Add(r.retryAfter + rand.N(max(age/5, 1)))
	return r
}

// alertWebhook posts each alert to ALERT_WEBHOOK_URL once when it is raised and
// once when it clears. One goroutine works the alerts out every interval, as a
// load of the Alerts page does, and queues what changed; another sends the
// queue in order. Neither runs on a request, and a slow or dead receiver holds
// up only the sends.
type alertWebhook struct {
	cfg      AlertWebhookConfig
	source   AlertSource
	store    AlertWebhookStore
	settings AlertSettings
	schedule func() *rider.Index
	timing   AlertWebhookTiming
	client   *http.Client

	// open is the alerts raised and not cleared, each as it was raised. Only
	// open is the alerts whose raise has been queued, keyed by alertKey; only
	// the checking goroutine uses it. openIDs holds each raised alert's
	// alert_history ID when recorded (which may lag behind open after a
	// transient RaiseAlert failure) and is updated by check under mu so admin
	// retry checks can read it safely.
	open    map[alertKey]AlertEntry
	openIDs map[alertKey]int64

	// fromStart is alerts that were already open before this run started.
	fromStart map[alertKey]AlertEntry

	// settled and started track the post-start settle window; check updates
	// them under mu so status and admin retry checks read consistent values.
	settled        bool
	settleDuration time.Duration

	started time.Time

	deliveredCount atomic.Uint64
	failedCount    atomic.Uint64
	attemptCount   atomic.Uint64

	mu sync.Mutex
	// queue is the posts waiting, oldest first.
	queue []alertWebhookEvent
	// heldCount is the number temporarily removed from queue while the sender
	// checks whether an older durable post must go first.
	heldCount         int
	heldFallbackCount int
	// retryDeadlines keeps Retry-After deadlines when all outbox schedule writes fail.
	// It is process-local and protected by mu.
	retryDeadlines map[int64]time.Time
	// sending is set while a post taken off the queue is being sent, its
	// retries included. sendingFromOutbox records whether that post came from
	// the durable outbox (outboxID != 0).
	sending           bool
	sendingFromOutbox bool
	// last is the most recent post sent or given up on, nil until one is.
	// A delivery is never changed once made, so a status may keep it.
	last *AlertWebhookDelivery
	// failed is the alerts whose failed post has been logged, so a second
	// failure for the same alert is not.
	failed map[alertKey]struct{}
	// wake tells the sending goroutine a post has been queued.
	wake chan struct{}

	// claimedIDs holds IDs of outbox entries currently claimed and in flight.
	claimedIDs map[int64]struct{}

	checkDone chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	once      sync.Once
}

// newAlertWebhook starts the webhook: alerts are read from source, judged by
// settings, and named from the routes and in the timezone of the schedule
// index returns.
func newAlertWebhook(cfg AlertWebhookConfig, source AlertSource, settings AlertSettings, index func() *rider.Index, timing AlertWebhookTiming) *alertWebhook {
	return newAlertWebhookWithStore(cfg, source, settings, index, timing, nil)
}

// newAlertWebhookWithStore starts the webhook with an optional durable outbox
// store for event persistence and startup reconciliation.
func newAlertWebhookWithStore(cfg AlertWebhookConfig, source AlertSource, settings AlertSettings, index func() *rider.Index, timing AlertWebhookTiming, store AlertWebhookStore) *alertWebhook {
	return newAlertWebhookWithStoreAt(cfg, source, settings, index, timing, store, time.Now())
}

// newAlertWebhookWithStoreAt starts the webhook with an explicit start time so
// StartAlertJobs can align its pre-restart settle and clear timestamp with AlertRecorder.
func newAlertWebhookWithStoreAt(cfg AlertWebhookConfig, source AlertSource, settings AlertSettings, index func() *rider.Index, timing AlertWebhookTiming, store AlertWebhookStore, started time.Time) *alertWebhook {
	// A background job outlives any request, so it owns its context.
	ctx, cancel := context.WithCancel(context.Background())
	h := &alertWebhook{
		cfg:            cfg,
		source:         source,
		store:          store,
		settings:       settings,
		schedule:       index,
		timing:         timing,
		settleDuration: alertHistorySettle(settings),
		client: &http.Client{
			Timeout: timing.Timeout,
			// A redirect is not followed: on a 301 or 302 Go would resend the
			// POST as a GET with no body and count the page it lands on as
			// sent.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		started:    started,
		open:       make(map[alertKey]AlertEntry),
		openIDs:    make(map[alertKey]int64),
		fromStart:  make(map[alertKey]AlertEntry),
		failed:     make(map[alertKey]struct{}),
		wake:       make(chan struct{}, 1),
		claimedIDs: make(map[int64]struct{}),
		checkDone:  make(chan struct{}),
		ctx:        ctx,
		cancel:     cancel,
	}
	if store != nil {
		h.initFromStore(ctx)
	}
	h.wg.Go(h.checkEvery)
	h.wg.Go(h.sendQueued)
	return h
}

func (h *alertWebhook) initFromStore(ctx context.Context) {
	if h.store == nil {
		return
	}
	initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := h.store.ListOpenAlertHistory(initCtx)
	if err != nil {
		slog.Error("alert webhook: list open alerts", "error", err)
		return
	}
	for _, r := range rows {
		if !r.HasOutbox {
			continue
		}
		key := keyFromOpenRow(r.Kind, r.TripID, r.GtfsTripID)
		a := AlertEntry{
			Kind:  r.Kind,
			Since: r.RaisedAt,
			Trip: model.TripSummary{
				ID:           r.TripID,
				VehicleID:    r.VehicleID,
				VehicleLabel: r.VehicleLabel,
				GtfsTripID:   r.GtfsTripID,
				RouteID:      r.RouteID,
			},
		}
		if r.Kind == AlertNotStarted {
			a.NextTrip = &AlertNextTrip{
				GtfsTripID: r.GtfsTripID,
				RouteID:    r.RouteID,
			}
			if h.schedule != nil {
				if ix := h.schedule(); ix != nil {
					if tr, ok := ix.Trip(r.GtfsTripID); ok {
						a.NextTrip.BlockID = tr.BlockID
					}
				}
			}
		}
		h.open[key] = a
		h.openIDs[key] = r.ID
		h.fromStart[key] = a
	}

	unsent, err := h.store.ListUnsentClearedAlertHistory(initCtx)
	if err != nil {
		slog.Error("alert webhook: list unsent cleared alerts", "error", err)
		return
	}
	for _, r := range unsent {
		id := r.ID
		a := AlertEntry{
			Kind:  r.Kind,
			Since: r.RaisedAt,
			Trip: model.TripSummary{
				ID:           r.TripID,
				VehicleID:    r.VehicleID,
				VehicleLabel: r.VehicleLabel,
				GtfsTripID:   r.GtfsTripID,
				RouteID:      r.RouteID,
			},
		}
		if r.Kind == AlertNotStarted {
			a.NextTrip = &AlertNextTrip{
				GtfsTripID: r.GtfsTripID,
				RouteID:    r.RouteID,
			}
			if h.schedule != nil {
				if ix := h.schedule(); ix != nil {
					if tr, ok := ix.Trip(r.GtfsTripID); ok {
						a.NextTrip.BlockID = tr.BlockID
					}
				}
			}
		}
		ev := h.eventWithHistory(alertCleared, a, &id)
		ev.createdAt = r.ClearedAt
		if !ev.createdAt.After(r.RaisedEventCreatedAt) {
			ev.createdAt = r.RaisedEventCreatedAt.Add(time.Microsecond)
		}
		h.enqueue(ev)
	}
}

func keyFromOpenRow(kind string, tripID int64, gtfsTripID string) alertKey {
	var nextTrip string
	if kind == AlertNotStarted {
		nextTrip = gtfsTripID
	}
	return alertKey{
		kind:     kind,
		tripID:   tripID,
		nextTrip: nextTrip,
	}
}

// Drain waits for posts currently in the queue to be sent, bounded by ctx.
func (h *alertWebhook) Drain(ctx context.Context) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		h.mu.Lock()
		empty := len(h.queue) == 0 && h.heldCount == 0 && !h.sending
		h.mu.Unlock()
		if empty {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// Wake signals the webhook worker to claim pending outbox items immediately.
func (h *alertWebhook) Wake() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// Stop cancels a check or a post in flight and waits for both goroutines to
// exit. Posts still queued are not sent. Safe to call more than once.
func (h *alertWebhook) Stop() {
	h.once.Do(func() {
		select {
		case <-h.checkDone:
		default:
			close(h.checkDone)
		}
		h.cancel()
	})
	h.wg.Wait()
	h.persistQueuedFallbacks()
	h.releaseClaimed()
}

func (h *alertWebhook) releaseClaimed() {
	h.mu.Lock()
	if len(h.claimedIDs) == 0 || h.store == nil {
		h.mu.Unlock()
		return
	}
	ids := make([]int64, 0, len(h.claimedIDs))
	for id := range h.claimedIDs {
		ids = append(ids, id)
	}
	h.claimedIDs = make(map[int64]struct{})
	h.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h.store.ReleaseClaimedAlertWebhooks(ctx, ids, time.Now()); err != nil {
		slog.Error("alert webhook: release claimed outbox on stop", "error", err)
	}
}

func (h *alertWebhook) persistQueuedFallbacks() {
	if h.store == nil {
		return
	}

	// Bound the entire shutdown flush, not each individual write.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	h.mu.Lock()
	queued := append([]alertWebhookEvent(nil), h.queue...)
	h.mu.Unlock()

	for _, ev := range queued {
		if ev.outboxID != 0 {
			continue
		}

		if ev.alertHistoryID == nil {
			slog.Warn(
				"alert webhook: skip shutdown persistence for fallback without alert history",
				"id", ev.payload.ID,
			)
			continue
		}

		body, err := json.Marshal(ev.payload)
		if err != nil {
			slog.Error("alert webhook: encode queued fallback for shutdown",
				"id", ev.payload.ID, "error", err)
			continue
		}

		createdAt := ev.createdAt
		if createdAt.IsZero() {
			createdAt = time.Now()
		}

		_, err = h.store.EnqueueAlertWebhook(ctx, WebhookOutboxEntry{
			EventID:        ev.payload.ID,
			AlertHistoryID: ev.alertHistoryID,
			EventType:      ev.payload.Event,
			Payload:        body,
			NextAttemptAt:  time.Now(),
			CreatedAt:      createdAt,
		})
		if err != nil {
			slog.Error("alert webhook: persist queued fallback on shutdown",
				"id", ev.payload.ID, "error", err)
		}
	}
}

func (h *alertWebhook) checkEvery() {
	ticker := time.NewTicker(h.timing.Interval)
	defer ticker.Stop()
	for {
		select {
		case now := <-ticker.C:
			h.check(now)
		case <-h.checkDone:
			return
		case <-h.ctx.Done():
			return
		}
	}
}

// check works the alerts out at now and queues a post for each alert raised
// and each cleared since the last check. The clears go first, so a vehicle
// whose alert changes kind is cleared of the one before it is raised for the
// other. A check that fails changes nothing: an outage neither raises nor
// clears an alert.
func (h *alertWebhook) check(now time.Time) {
	ctx, cancel := context.WithTimeout(h.ctx, h.timing.Interval)
	defer cancel()
	alerts, err := h.source.List(ctx, now)
	if err != nil {
		if h.ctx.Err() == nil {
			slog.Error("alert webhook: list alerts", "error", err)
		}
		return
	}

	current := make(map[alertKey]AlertEntry, len(alerts))
	for _, a := range alerts {
		key := keyOf(a)
		current[key] = a
		delete(h.fromStart, key)
	}
	h.mu.Lock()
	if now.Before(h.started) {
		h.started = now
	}
	startedAt := h.started
	settling := !h.settled && now.Before(startedAt.Add(h.settleDuration))
	if !settling && len(h.fromStart) > 0 {
		h.settled = true
	}
	h.mu.Unlock()

	cleared := make([]AlertEntry, 0)
	var settledFromStart map[alertKey]struct{}
	for key, a := range h.open {
		if _, ok := current[key]; !ok {
			if _, openAtStart := h.fromStart[key]; openAtStart {
				if settling {
					continue
				}
				if settledFromStart == nil {
					settledFromStart = make(map[alertKey]struct{})
				}
				settledFromStart[key] = struct{}{}
			}
			delete(h.fromStart, key)
			delete(h.open, key)
			cleared = append(cleared, a)
		}
	}
	sortAlerts(cleared)
	for _, a := range cleared {
		key := keyOf(a)
		var histID *int64
		h.mu.Lock()
		if id, ok := h.openIDs[key]; ok {
			histID = &id
			delete(h.openIDs, key)
		}
		h.mu.Unlock()
		if h.store != nil && histID != nil {
			// Alerts left open before restart that never reappeared during settle
			// went away while down or unobservable at startup, so match
			// AlertRecorder's ClearAlertsLeftOpen by stamping startedAt instead of now.
			clearAt := now
			if _, fromStart := settledFromStart[key]; fromStart {
				clearAt = startedAt
			}
			if err := h.store.ClearAlert(h.ctx, *histID, clearAt); err != nil && h.ctx.Err() == nil {
				slog.Error("alert webhook: clear alert", "kind", a.Kind, "trip_id", a.Trip.ID, "error", err)
			}
		}
		h.enqueue(h.eventWithHistory(alertCleared, a, histID))
	}
	for _, a := range alerts {
		// Leave tracked alerts eligible for their clear, even if their kind
		// was deselected after their raise was queued before a restart.
		if _, allowed := h.cfg.kinds[a.Kind]; h.cfg.kinds != nil && !allowed {
			continue
		}
		key := keyOf(a)
		if _, ok := h.open[key]; ok {
			// A transient RaiseAlert failure leaves the alert tracked in memory
			// but without an alert_history ID. Retry so clears and admin retry
			// can reference the row (#1692).
			if h.store != nil {
				h.mu.Lock()
				_, hasID := h.openIDs[key]
				h.mu.Unlock()
				if !hasID {
					if id, err := h.store.RaiseAlert(h.ctx, a); err != nil {
						if h.ctx.Err() == nil {
							slog.Error("alert webhook: raise alert", "kind", a.Kind, "trip_id", a.Trip.ID, "error", err)
						}
					} else {
						h.mu.Lock()
						h.openIDs[key] = id
						h.mu.Unlock()
					}
				}
			}
			continue
		}
		var histID *int64
		if h.store != nil {
			// alertWebhook creates and clears alert_history rows when it observes
			// transitions so outbox events keep their alert_history_id and transient
			// alerts cleared between AlertRecorder checks do not stay open until restart.
			// Both RaiseAlert and ClearAlert are idempotent with AlertRecorder.
			id, err := h.store.RaiseAlert(h.ctx, a)
			if err != nil {
				if h.ctx.Err() == nil {
					slog.Error("alert webhook: raise alert", "kind", a.Kind, "trip_id", a.Trip.ID, "error", err)
				}
			} else {
				histID = &id
				h.mu.Lock()
				h.openIDs[key] = id
				h.mu.Unlock()
			}
		}
		h.open[key] = a
		h.enqueue(h.eventWithHistory(alertRaised, a, histID))
	}
}

// event is the post for a, raised or cleared.
func (h *alertWebhook) event(event string, a AlertEntry) alertWebhookEvent {
	return h.eventWithHistory(event, a, nil)
}

func (h *alertWebhook) eventWithHistory(event string, a AlertEntry, histID *int64) alertWebhookEvent {
	key := keyOf(a)
	since := a.Since.UTC().Truncate(time.Microsecond)
	p := alertWebhookPayload{
		ID:           uuid.NewString(),
		Event:        event,
		Kind:         a.Kind,
		VehicleID:    a.Trip.VehicleID,
		VehicleLabel: a.Trip.VehicleLabel,
		RouteID:      a.Trip.RouteID,
		GtfsTripID:   a.Trip.GtfsTripID,
		TripID:       a.Trip.ID,
		Since:        since,
	}
	if a.NextTrip != nil {
		p.RouteID, p.GtfsTripID = a.NextTrip.RouteID, a.NextTrip.GtfsTripID
	}
	route := p.RouteID
	zone := time.UTC
	if h.schedule != nil {
		if ix := h.schedule(); ix != nil {
			if r, ok := ix.Route(p.RouteID); ok {
				p.RouteShortName = r.ShortName
				route = cmp.Or(r.ShortName, r.LongName, r.ID)
			}
			zone = ix.Timezone()
		}
	}
	vehicle := cmp.Or(a.Trip.VehicleLabel, a.Trip.VehicleID)
	p.Text = alertText(event, a, vehicle, route, a.Since.In(zone).Format("15:04"), h.settings)
	if h.cfg.PublicURL != "" {
		p.Link = h.cfg.PublicURL + "/admin/trips/" + strconv.FormatInt(a.Trip.ID, 10)
		p.Text += " " + p.Link
	}
	return alertWebhookEvent{key: key, alertHistoryID: histID, payload: p, createdAt: time.Now()}
}

// alertText is one sentence on a, for a chat service to show as it is. at is
// the alert's since, in the schedule's timezone. A clear says only that the
// alert has gone, not why: the vehicle may have reported or moved, or its trip
// may have ended.
func alertText(event string, a AlertEntry, vehicle, route, at string, settings AlertSettings) string {
	if a.Kind == AlertNotStarted {
		var blockPart string
		if a.NextTrip != nil && a.NextTrip.BlockID != "" {
			blockPart = fmt.Sprintf(", block %s", a.NextTrip.BlockID)
		}
		var next string
		if route != "" {
			next = fmt.Sprintf("route %s%s, due at %s", route, blockPart, at)
		} else if a.NextTrip != nil && a.NextTrip.BlockID != "" {
			next = fmt.Sprintf("block %s, due at %s", a.NextTrip.BlockID, at)
		} else {
			next = fmt.Sprintf("due at %s", at)
		}
		if event == alertCleared {
			return fmt.Sprintf("Cleared: %s, next trip not started: %s.", vehicle, next)
		}
		return fmt.Sprintf("%s has not started its next trip: %s.", vehicle, next)
	}

	subject := vehicle
	if route != "" {
		subject += " on route " + route
	}
	if event == alertCleared {
		return fmt.Sprintf("Cleared: %s, %s since %s.", subject, alertPhrase(a.Kind), at)
	}
	switch a.Kind {
	case AlertQuiet:
		return fmt.Sprintf("%s has gone quiet: no report since %s.", subject, at)
	case AlertOffRoute:
		return fmt.Sprintf("%s is off route: over %.0f m from it since %s.", subject, settings.OffRouteDistance, at)
	case AlertBunched:
		return fmt.Sprintf("%s is bunched: %s, since %s.", subject, AheadWords(a.Ahead), at)
	default:
		return fmt.Sprintf("%s is not moving: under %.0f m since %s.", subject, StoppedRadius, at)
	}
}

// alertPhrase is an alert kind as a clear names it.
func alertPhrase(kind string) string {
	switch kind {
	case AlertQuiet:
		return "gone quiet"
	case AlertOffRoute:
		return "off route"
	case AlertBunched:
		return "bunched"
	default:
		return "not moving"
	}
}

// AheadWords says how far behind the vehicle ahead a bunched vehicle is
// running, against how often the stop is served: "1 min 15 s behind Bus 12,
// every 10 min". The Alerts page and the webhook both say it so, in
// reporting.FormatGap's words, as the Analytics run rows say a gap.
func AheadWords(a *AlertAhead) string {
	return fmt.Sprintf("%s behind %s, every %s",
		reporting.FormatGap(time.Duration(a.SpacingS)*time.Second), cmp.Or(a.VehicleLabel, a.VehicleID),
		reporting.FormatGap(time.Duration(a.ScheduledGapS)*time.Second))
}

// enqueue adds ev to the queue without waiting, so a slow receiver never holds
// up a check. When the queue is full (including held posts), it evicts the
// oldest queued post, or drops the incoming post if the queue is empty and
// held or in-flight posts fill capacity.
func (h *alertWebhook) enqueue(ev alertWebhookEvent) {
	if ev.createdAt.IsZero() {
		ev.createdAt = time.Now()
	}
	if h.store != nil {
		body, err := json.Marshal(ev.payload)
		if err == nil {
			id, err := h.store.EnqueueAlertWebhook(h.ctx, WebhookOutboxEntry{
				EventID:        ev.payload.ID,
				AlertHistoryID: ev.alertHistoryID,
				EventType:      ev.payload.Event,
				Payload:        body,
				NextAttemptAt:  time.Now(),
				CreatedAt:      ev.createdAt,
			})
			if err == nil {
				if id == 0 {
					return
				}
				ev.outboxID = id
				select {
				case h.wake <- struct{}{}:
				default:
				}
				return
			} else if h.ctx.Err() == nil {
				slog.Error("alert webhook: enqueue outbox", "error", err, "id", ev.payload.ID)
			}
		}
	}

	h.mu.Lock()

	var dropped alertWebhookEvent
	dropNew := false

	full := len(h.queue)+h.heldCount >= h.timing.QueueSize
	if full {
		if len(h.queue) == 0 {
			// All capacity is held or in flight, so there is no queued item to
			// evict safely. Drop this incoming post instead.
			dropped = ev
			dropNew = true
			if ev.payload.Event == alertCleared {
				delete(h.failed, ev.key)
			}
		} else {
			dropped = h.queue[0]
			h.queue = h.queue[1:]
			if dropped.outboxID != 0 {
				delete(h.claimedIDs, dropped.outboxID)
			}
			if dropped.payload.Event == alertCleared {
				delete(h.failed, dropped.key)
			}
		}
	}

	if !dropNew {
		h.queue = append(h.queue, ev)
	}
	h.mu.Unlock()

	if full {
		slog.Warn("alert webhook: queue full, dropped a post",
			"event", dropped.payload.Event,
			"kind", dropped.payload.Kind,
			"vehicle_id", dropped.payload.VehicleID)
		if !dropNew && h.store != nil && dropped.outboxID != 0 {
			// Release the lease now so an evicted row is claimable again
			// immediately instead of waiting out the claim lease after Stop.
			releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if err := h.store.ReleaseClaimedAlertWebhooks(releaseCtx, []int64{dropped.outboxID}, time.Now()); err != nil {
				slog.Error("alert webhook: release evicted outbox claim", "id", dropped.outboxID, "error", err)
			}
			cancel()
		}
	}
	if dropNew {
		return
	}
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func (h *alertWebhook) sendQueued() {
	ticker := time.NewTicker(h.timing.Interval)
	defer ticker.Stop()

	if h.store != nil {
		_ = h.claimPending()
	}

	for {
		h.mu.Lock()
		candidates := len(h.queue)
		h.mu.Unlock()

		if candidates == 0 {
			if h.store != nil && h.claimPending() {
				continue
			}
			select {
			case <-h.wake:
				continue
			case <-ticker.C:
				continue
			case <-h.ctx.Done():
				return
			}
		}

		blockedForAlert := make(map[alertKey]time.Time)
		heldEvents := make([]alertWebhookEvent, 0)
		held := 0
		progress := false

		hold := func(ev alertWebhookEvent) {
			heldEvents = append(heldEvents, ev)
			h.mu.Lock()
			h.heldCount++
			if ev.outboxID == 0 {
				h.heldFallbackCount++
			}
			h.sending = false
			h.sendingFromOutbox = false
			h.mu.Unlock()
			held++
		}

		restoreHeld := func() {
			if len(heldEvents) == 0 {
				return
			}

			h.mu.Lock()
			queue := make([]alertWebhookEvent, 0, len(heldEvents)+len(h.queue))
			queue = append(queue, heldEvents...)
			queue = append(queue, h.queue...)
			h.queue = queue
			h.heldCount -= len(heldEvents)
			for _, ev := range heldEvents {
				if ev.outboxID == 0 {
					h.heldFallbackCount--
				}
			}
			h.mu.Unlock()

			heldEvents = nil
		}

		// Scan only this queue snapshot. Keep held events aside until the scan
		// finishes, then restore them ahead of posts enqueued during the scan.
		for i := 0; i < candidates; i++ {
			ev, ok := h.next()
			if !ok {
				break
			}

			if ev.outboxID != 0 {
				now := time.Now()
				h.mu.Lock()
				deadline, guarded := h.retryDeadlines[ev.outboxID]
				if guarded && !deadline.After(now) {
					delete(h.retryDeadlines, ev.outboxID)
					guarded = false
				}
				h.mu.Unlock()

				if guarded {
					if cutoff, exists := blockedForAlert[ev.key]; !exists || ev.createdAt.Before(cutoff) {
						blockedForAlert[ev.key] = ev.createdAt
					}
					hold(ev)
					continue
				}
			}

			if cutoff, blocked := blockedForAlert[ev.key]; blocked &&
				!ev.createdAt.Before(cutoff) {
				hold(ev)
				continue
			}

			if ev.outboxID == 0 && h.store != nil {
				pending, err := h.hasPendingDurable(ev)
				if err != nil || pending {
					if cutoff, exists := blockedForAlert[ev.key]; !exists ||
						ev.createdAt.Before(cutoff) {
						blockedForAlert[ev.key] = ev.createdAt
					}
					hold(ev)
					continue
				}
			}

			result := h.deliverWithOutbox(ev.payload, ev.attempts, ev.outboxID != 0, ev.outboxID)
			if ev.outboxID != 0 {
				result = result.uncounted(time.Since(ev.createdAt))
			}
			if h.ctx.Err() != nil {
				if result.err == nil || (!result.retryAt.IsZero() && result.err != nil) {
					h.settle(ev, result)
				} else if result.err != nil && result.attemptKey != "" {
					h.recordRetryDecision(result.metadataBudget, result.attemptKey, WebhookRetryDecisionCanceled, nil)
				}
				restoreHeld()
				return
			}

			h.settle(ev, result)
			progress = true
		}

		restoreHeld()

		if held == 0 {
			continue
		}

		if h.store != nil && h.claimPending() {
			continue
		}

		h.mu.Lock()
		queued := len(h.queue)
		h.mu.Unlock()

		// Scan newly enqueued work, or recheck after progress, before sleeping.
		if progress || queued > held {
			continue
		}

		select {
		case <-h.wake:
		case <-ticker.C:
		case <-h.ctx.Done():
			return
		}
	}
}

func (h *alertWebhook) claimPending() bool {
	if h.store == nil || h.ctx.Err() != nil {
		return false
	}
	// Prune expired in-memory Retry-After guards on every claim cycle so rows
	// delivered by another instance do not linger in retryDeadlines.
	now := time.Now()
	h.mu.Lock()
	for id, deadline := range h.retryDeadlines {
		if !deadline.After(now) {
			delete(h.retryDeadlines, id)
		}
	}
	h.mu.Unlock()

	claimCtx, cancel := context.WithTimeout(h.ctx, 2*time.Second)
	defer cancel()

	entries, err := h.store.ClaimPendingAlertWebhooks(claimCtx, now, 10)
	if err != nil {
		if h.ctx.Err() == nil {
			slog.Error("alert webhook: claim pending outbox", "error", err)
		}
		return false
	}
	if len(entries) == 0 {
		return false
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.claimedIDs == nil {
		h.claimedIDs = make(map[int64]struct{})
	}

	added := false
	now = time.Now()
	for _, entry := range entries {
		if _, alreadyClaimed := h.claimedIDs[entry.ID]; alreadyClaimed {
			continue
		}
		if deadline, guarded := h.retryDeadlines[entry.ID]; guarded && deadline.After(now) {
			continue
		}

		var p alertWebhookPayload
		if err := json.Unmarshal(entry.Payload, &p); err != nil {
			continue
		}
		key := keyFromOpenRow(p.Kind, p.TripID, p.GtfsTripID)
		h.claimedIDs[entry.ID] = struct{}{}
		h.queue = append(h.queue, alertWebhookEvent{
			outboxID:  entry.ID,
			payload:   p,
			key:       key,
			attempts:  entry.Attempts,
			createdAt: entry.CreatedAt,
		})
		added = true
	}
	return added
}

// hasPendingDurable reports whether the outbox still holds an older pending
// row for ev's alert, so an in-memory post that fell back when its own
// enqueue failed cannot overtake a durable one for the same alert (#1297).
func (h *alertWebhook) hasPendingDurable(ev alertWebhookEvent) (bool, error) {
	ctx, cancel := context.WithTimeout(h.ctx, 2*time.Second)
	defer cancel()

	pending, err := h.store.HasPendingAlertWebhook(
		ctx,
		ev.payload.Kind,
		ev.payload.TripID,
		ev.payload.GtfsTripID,
		ev.createdAt,
	)
	if err != nil {
		if h.ctx.Err() == nil {
			slog.Error(
				"alert webhook: check pending outbox for alert",
				"error", err,
				"id", ev.payload.ID,
			)
		}
		return false, err
	}
	return pending, nil
}

func (h *alertWebhook) next() (alertWebhookEvent, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.queue) == 0 {
		return alertWebhookEvent{}, false
	}
	ev := h.queue[0]
	h.queue = h.queue[1:]
	if h.last != nil && h.last.EventID == ev.payload.ID {
		last := *h.last
		last.RetryAt = time.Time{}
		h.last = &last
	}
	h.sending = true
	h.sendingFromOutbox = ev.outboxID != 0
	return ev, true
}

// settle records the outcome of a post. A Retry-After response with attempts
// remaining is returned to the durable outbox for a later claim, leaving this
// sender free to work on another alert.
func (h *alertWebhook) settle(ev alertWebhookEvent, result webhookDeliveryResult) {
	deferred := !result.retryAt.IsZero() && result.err != nil
	if result.err == nil {
		h.deliveredCount.Add(1)
	} else if !deferred {
		h.failedCount.Add(1)
	}
	defer func() {
		h.mu.Lock()
		h.sending = false
		h.sendingFromOutbox = false
		h.mu.Unlock()
	}()

	h.mu.Lock()
	// RetryAt reaches the status only once the outbox write below has
	// committed: a deadline the store refused must not be shown as scheduled.
	h.last = newAlertWebhookDelivery(ev, result.err, time.Now(), time.Time{})
	_, logged := h.failed[ev.key]
	switch {
	case ev.payload.Event == alertCleared:
		delete(h.failed, ev.key)
	case result.err != nil && !deferred:
		h.failed[ev.key] = struct{}{}
	}
	h.mu.Unlock()

	if deferred {
		slog.Warn("alert webhook: retry scheduled", "host", h.cfg.Host,
			"event", ev.payload.Event, "kind", ev.payload.Kind, "vehicle_id", ev.payload.VehicleID,
			"next_attempt_at", result.retryAt, "error", result.err)
	} else if result.err != nil && !logged {
		slog.Error("alert webhook: post failed", "host", h.cfg.Host,
			"event", ev.payload.Event, "kind", ev.payload.Kind, "vehicle_id", ev.payload.VehicleID, "error", result.err)
	}

	if h.store == nil || ev.outboxID == 0 {
		return
	}
	h.mu.Lock()
	delete(h.claimedIDs, ev.outboxID)
	h.mu.Unlock()

	storeCtx, storeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer storeCancel()
	switch {
	case result.err == nil:
		if storeErr := h.store.MarkAlertWebhookDelivered(storeCtx, ev.outboxID, time.Now(), result.attempts); storeErr != nil {
			slog.Error("alert webhook: mark delivered", "id", ev.outboxID, "error", storeErr)
		}
	case deferred:
		var storeErr error
		for attempt := 0; attempt < 3; attempt++ {
			storeErr = h.store.FailAlertWebhookAttempt(
				storeCtx,
				ev.outboxID,
				result.retryAt,
				result.attempts,
				h.maxAttempts(),
				result.err.Error(),
			)
			if storeErr == nil || attempt == 2 {
				break
			}
			select {
			case <-time.After(time.Duration(attempt+1) * 100 * time.Millisecond):
			case <-storeCtx.Done():
				attempt = 2
			}
		}
		if storeErr != nil {
			h.recordRetryDecision(result.metadataBudget, result.attemptKey, WebhookRetryDecisionScheduleFailed, nil)
			h.mu.Lock()
			if h.retryDeadlines == nil {
				h.retryDeadlines = make(map[int64]time.Time)
			}
			h.retryDeadlines[ev.outboxID] = result.retryAt
			h.mu.Unlock()

			slog.Error("alert webhook: schedule retry", "id", ev.outboxID, "error", storeErr)
		} else {
			nextAt := result.retryAt
			h.recordRetryDecision(result.metadataBudget, result.attemptKey, WebhookRetryDecisionScheduled, &nextAt)
			h.mu.Lock()
			delete(h.retryDeadlines, ev.outboxID)
			if h.last != nil && h.last.EventID == ev.payload.ID {
				last := *h.last
				last.RetryAt = result.retryAt
				h.last = &last
			}
			h.mu.Unlock()
		}

		delay := time.Until(result.retryAt)
		if delay > 0 {
			time.AfterFunc(delay, h.Wake)
		}
	default:
		if storeErr := h.store.FailAlertWebhookAttempt(storeCtx, ev.outboxID, time.Now(), result.attempts, result.attempts, result.err.Error()); storeErr != nil {
			slog.Error("alert webhook: mark failed attempt", "id", ev.outboxID, "error", storeErr)
			return
		}
		decision := WebhookRetryDecisionExhausted
		if result.nonRetryable {
			decision = WebhookRetryDecisionTerminal
		}
		h.recordRetryDecision(result.metadataBudget, result.attemptKey, decision, nil)
	}
}

func (h *alertWebhook) maxWebhookAttempts() int {
	return 1 + len(h.timing.Backoff)
}

func (h *alertWebhook) retrySchedule() []time.Duration {
	if len(h.timing.RetrySchedule) > 0 {
		return h.timing.RetrySchedule
	}
	return defaultWebhookRetrySchedule
}

func (h *alertWebhook) maxAttempts() int {
	if h.timing.MaxAttempts > 0 {
		return h.timing.MaxAttempts
	}
	return defaultMaxWebhookAttempts
}

func (h *alertWebhook) retryDelay(attempts int) time.Duration {
	schedule := h.retrySchedule()
	// Offset by the initial inline burst so RetrySchedule[0] is the delay
	// after the burst finishes; clamp mid-burst callers and beyond-slice
	// rounds to the ends of the schedule.
	idx := attempts - h.maxWebhookAttempts()
	if idx < 0 {
		idx = 0
	} else if idx >= len(schedule) {
		idx = len(schedule) - 1
	}
	return schedule[idx]
}

// deliver posts p. On a durable event's first claim it runs the inline burst
// with Backoff sleeps; later claims make a single attempt without sleeping.
// A transient failure that ends a round before maxAttempts() schedules a
// durable retry at max(scheduleDelay, Retry-After). A valid Retry-After during
// the inline burst defers immediately instead of sleeping in the sender.
func (h *alertWebhook) deliver(p alertWebhookPayload, previousAttempts int, durable bool) webhookDeliveryResult {
	return h.deliverWithOutbox(p, previousAttempts, durable, 0)
}

// webhookAttemptMetadataBudget bounds cumulative attempt-history metadata
// writes per outbox delivery round. With a 10-row claim batch and a 5-minute
// lease, 100ms per round caps worst-case metadata waiting at ~1s per batch
// without delaying authoritative outbox updates or HTTP retries.
const webhookAttemptMetadataBudget = 100 * time.Millisecond

type webhookMetadataBudget struct {
	remaining time.Duration
}

func newWebhookMetadataBudget() *webhookMetadataBudget {
	return &webhookMetadataBudget{remaining: webhookAttemptMetadataBudget}
}

// run executes fn with a context bounded by the remaining metadata budget,
// deducting only time spent in fn. Once exhausted, fn is skipped.
func (b *webhookMetadataBudget) run(parentCtx context.Context, fn func(context.Context)) bool {
	if b == nil || b.remaining <= 0 {
		return false
	}
	// Read before the context's time starts to run, so that when fn uses up all
	// of it, nothing of the budget is left.
	start := time.Now()
	ctx, cancel := context.WithTimeout(parentCtx, b.remaining)
	fn(ctx)
	cancel()
	b.remaining -= time.Since(start)
	if b.remaining < 0 {
		b.remaining = 0
	}
	return true
}

func (h *alertWebhook) deliverWithOutbox(p alertWebhookPayload, previousAttempts int, durable bool, outboxID int64) webhookDeliveryResult {
	var body []byte
	var err error
	if h.cfg.TextOnly {
		body, err = json.Marshal(struct {
			Text string `json:"text"`
		}{p.Text})
	} else {
		body, err = json.Marshal(p)
	}
	if err != nil {
		return webhookDeliveryResult{attempts: previousAttempts, err: &webhookFailure{plain: "The post could not be encoded", err: fmt.Errorf("encode the post: %w", err)}}
	}

	var maxAttempts, roundLimit int
	if durable {
		maxAttempts = h.maxAttempts()
		if previousAttempts == 0 {
			roundLimit = min(h.maxWebhookAttempts(), maxAttempts)
		} else {
			roundLimit = previousAttempts + 1
		}
	} else {
		maxAttempts = h.maxWebhookAttempts()
		roundLimit = maxAttempts
	}
	var budget *webhookMetadataBudget
	if durable && outboxID != 0 && h.store != nil {
		budget = newWebhookMetadataBudget()
	}
	attempts := previousAttempts
	for attempts < roundLimit {
		var (
			attemptKey    string
			attemptStart  time.Time
			startRecorded bool
		)
		if budget != nil {
			attemptKey = uuid.NewString()
			attemptStart = time.Now().UTC()
			var startErr error
			if ran := budget.run(h.ctx, func(recCtx context.Context) {
				_, startErr = h.store.StartAlertWebhookAttempt(recCtx, attemptKey, outboxID, attemptStart)
			}); ran {
				if startErr != nil {
					slog.Warn("alert webhook: start attempt record", "outbox_id", outboxID, "error", startErr)
				} else {
					startRecorded = true
				}
			}
		}

		postStart := time.Now()
		postRes := h.post(body)
		postElapsed := time.Since(postStart)
		var recordedKey string
		if startRecorded && h.recordAttemptCompletion(budget, attemptKey, outboxID, attemptStart, postElapsed, postRes) {
			recordedKey = attemptKey
		}

		attempts++
		h.attemptCount.Add(1)
		if postRes.err == nil {
			return webhookDeliveryResult{attempts: attempts}
		}
		if !postRes.retry {
			return webhookDeliveryResult{
				attempts:       attempts,
				err:            postRes.err,
				attemptKey:     recordedKey,
				metadataBudget: budget,
				nonRetryable:   true,
			}
		}
		if durable && postRes.retryAfter > 0 && attempts < roundLimit {
			backoff := h.timing.Backoff[attempts-1]
			delay := max(postRes.retryAfter, backoff)
			return webhookDeliveryResult{
				attempts:       attempts,
				err:            postRes.err,
				retryAt:        time.Now().Add(delay),
				attemptKey:     recordedKey,
				metadataBudget: budget,
				retryAfter:     postRes.retryAfter,
			}
		}
		if attempts == roundLimit {
			if durable && attempts < maxAttempts {
				// A transport attempt cut off by server shutdown has no HTTP
				// response to honor. Release it for the next startup instead of
				// persisting a backoff window that delays the post (#1660). A real
				// 429/503 Retry-After received during shutdown keeps its wait.
				if h.ctx.Err() != nil && postRes.status == 0 {
					h.recordRetryDecision(budget, recordedKey, WebhookRetryDecisionCanceled, nil)
					return webhookDeliveryResult{
						attempts:       attempts,
						err:            postRes.err,
						attemptKey:     recordedKey,
						metadataBudget: budget,
					}
				}
				delay := max(postRes.retryAfter, h.retryDelay(attempts))
				return webhookDeliveryResult{
					attempts:       attempts,
					err:            postRes.err,
					retryAt:        time.Now().Add(delay),
					attemptKey:     recordedKey,
					metadataBudget: budget,
					retryAfter:     postRes.retryAfter,
				}
			}
			if h.ctx.Err() != nil && postRes.status == 0 {
				h.recordRetryDecision(budget, recordedKey, WebhookRetryDecisionCanceled, nil)
				return webhookDeliveryResult{
					attempts:       attempts,
					err:            postRes.err,
					attemptKey:     recordedKey,
					metadataBudget: budget,
				}
			}
			return webhookDeliveryResult{
				attempts:       attempts,
				err:            postRes.err,
				attemptKey:     recordedKey,
				metadataBudget: budget,
				retryAfter:     postRes.retryAfter,
			}
		}
		select {
		case <-time.After(h.timing.Backoff[attempts-1]):
			if h.ctx.Err() != nil {
				h.recordRetryDecision(budget, recordedKey, WebhookRetryDecisionCanceled, nil)
				return webhookDeliveryResult{attempts: attempts, err: h.ctx.Err()}
			}
			h.recordRetryDecision(budget, recordedKey, WebhookRetryDecisionInlineRetry, nil)
		case <-h.ctx.Done():
			h.recordRetryDecision(budget, recordedKey, WebhookRetryDecisionCanceled, nil)
			return webhookDeliveryResult{attempts: attempts, err: h.ctx.Err()}
		}
	}
	return webhookDeliveryResult{attempts: attempts, err: errors.New("webhook retry limit reached")}
}

func (h *alertWebhook) recordAttemptCompletion(
	budget *webhookMetadataBudget,
	attemptKey string,
	outboxID int64,
	startedAt time.Time,
	postElapsed time.Duration,
	postRes postAttemptResult,
) bool {
	durationMs := max(int64(0), postElapsed.Milliseconds())
	completedAt := time.Now().UTC()
	if completedAt.Before(startedAt) {
		completedAt = startedAt
	}
	c := WebhookAttemptCompletion{
		AttemptKey:  attemptKey,
		CompletedAt: completedAt,
		DurationMs:  durationMs,
	}
	switch {
	case postRes.status >= 100 && postRes.status <= 599:
		s := postRes.status
		c.HTTPStatus = &s
	case postRes.status != 0:
		// Nonzero status outside 100-599 violates the schema check; record an
		// invalid_response failure with HTTPStatus unset.
		c.Outcome = WebhookAttemptFailed
		c.FailureReason = WebhookFailureInvalidResponse
	}
	if c.Outcome == "" {
		if postRes.err == nil {
			c.Outcome = WebhookAttemptSucceeded
			c.RetryDecision = WebhookRetryDecisionNone
		} else {
			c.Outcome = WebhookAttemptFailed
			c.FailureReason = postRes.failureReason
			if postRes.retryAfterPresent {
				ms := postRes.retryAfter.Milliseconds()
				c.RetryAfterMs = &ms
				c.RetryAfterClamped = postRes.retryAfterClamped
			}
		}
	}
	// Detach from h.ctx cancellation so an already-observed HTTP outcome (including
	// a 2xx response or a canceled transport error) still completes within the
	// remaining metadata budget rather than being left in_progress.
	var compErr error
	ran := budget.run(context.WithoutCancel(h.ctx), func(recCtx context.Context) {
		_, compErr = h.store.CompleteAlertWebhookAttempt(recCtx, c)
	})
	if !ran {
		return false
	}
	if compErr != nil {
		slog.Warn("alert webhook: complete attempt record", "outbox_id", outboxID, "error", compErr)
		return false
	}
	return true
}

func (h *alertWebhook) recordRetryDecision(budget *webhookMetadataBudget, attemptKey, decision string, nextAttemptAt *time.Time) {
	if budget == nil || attemptKey == "" || decision == "" {
		return
	}
	var err error
	if ran := budget.run(context.WithoutCancel(h.ctx), func(recCtx context.Context) {
		_, err = h.store.RecordAlertWebhookAttemptRetryDecision(recCtx, WebhookAttemptRetryDecision{
			AttemptKey:    attemptKey,
			RetryDecision: decision,
			NextAttemptAt: nextAttemptAt,
		})
	}); ran && err != nil {
		slog.Warn("alert webhook: record attempt retry decision", "attempt_key", attemptKey, "decision", decision, "error", err)
	}
}

// WebhookTestResult is the outcome of a single test post sent by SendTestWebhook.
// Status is the receiver's HTTP status, or 0 when no answer was received.
// Reason is a fixed code ("timeout", "tls", "connect", or "url") for status-0
// failures, and "" otherwise.
// Plain is "" on success, otherwise a plain-words reason derived from
// webhookFailure.plain — never an underlying error string, URL, or body.
type WebhookTestResult struct {
	Status int
	Reason string
	Plain  string
}

// sendTest posts a single test payload directly to ALERT_WEBHOOK_URL without
// enqueuing anything, writing history or outbox rows, or updating delivery
// counters or the last-post status.
func (h *alertWebhook) sendTest() WebhookTestResult {
	payload := struct {
		ID    string `json:"id"`
		Event string `json:"event"`
		Text  string `json:"text"`
	}{
		ID:    uuid.NewString(),
		Event: "test",
		Text:  "Test post from the vehicle tracker",
	}
	var (
		body []byte
		err  error
	)
	if h.cfg.TextOnly {
		body, err = json.Marshal(struct {
			Text string `json:"text"`
		}{Text: payload.Text})
	} else {
		body, err = json.Marshal(payload)
	}
	if err != nil {
		return WebhookTestResult{Status: 0, Plain: "The post could not be encoded"}
	}
	res := h.post(body)
	if res.err == nil {
		return WebhookTestResult{Status: res.status}
	}
	var failure *webhookFailure
	if errors.As(res.err, &failure) {
		return WebhookTestResult{Status: res.status, Reason: failure.reason, Plain: failure.plain}
	}
	return WebhookTestResult{Status: res.status, Plain: "The post failed"}
}

type postAttemptResult struct {
	status            int
	retry             bool
	retryAfter        time.Duration
	retryAfterPresent bool
	retryAfterClamped bool
	failureReason     string
	err               error
}

// post makes one HTTP attempt. status is the HTTP status returned by the
// receiver, or 0 on request-build or transport failures. retryAfterPresent is
// true when a 429 or 503 response supplies an accepted Retry-After value.
func (h *alertWebhook) post(body []byte) postAttemptResult {
	req, err := http.NewRequestWithContext(h.ctx, http.MethodPost, h.cfg.url, bytes.NewReader(body))
	if err != nil {
		return postAttemptResult{
			failureReason: WebhookFailureURL,
			err:           &webhookFailure{reason: "url", plain: "The URL could not be used", err: errors.New("could not build the request")},
		}
	}
	req.Header.Set("Content-Type", "application/json")
	if h.cfg.Secret != nil {
		timestamp := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set(alertWebhookTimestampHeader, timestamp)
		req.Header.Set(alertWebhookSignatureHeader, "sha256="+signAlertWebhook(h.cfg.Secret, timestamp, body))
	}

	resp, err := h.client.Do(req)
	if err != nil {
		return postAttemptResult{
			retry:         true,
			failureReason: classifyTransportFailure(err),
			err:           h.noAnswer(err),
		}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))

	code := resp.StatusCode
	switch {
	case code >= 200 && code < 300:
		return postAttemptResult{status: code}
	case code >= 300 && code < 400:
		return postAttemptResult{
			status:        code,
			failureReason: WebhookFailureRedirect,
			err: &webhookFailure{
				status: code,
				plain:  fmt.Sprintf("Answered %d, a redirect, which is not followed. Set ALERT_WEBHOOK_URL to where it leads.", code),
				err:    fmt.Errorf("answered %d, a redirect, which is not followed: set ALERT_WEBHOOK_URL to where it leads", code),
			},
		}
	}
	plain := fmt.Sprintf("Answered %d", code)
	if name := http.StatusText(code); name != "" {
		plain += " " + name
	}
	var reason string
	switch {
	case code == http.StatusTooManyRequests:
		reason = WebhookFailureRateLimited
	case code >= 400 && code < 500:
		reason = WebhookFailureHTTP4xx
	case code >= 500 && code <= 599:
		reason = WebhookFailureHTTP5xx
	default:
		reason = WebhookFailureOther
	}
	res := postAttemptResult{
		status:        code,
		retry:         code >= 500 || code == http.StatusTooManyRequests,
		failureReason: reason,
		err:           &webhookFailure{status: code, plain: plain, err: fmt.Errorf("answered %d", code)},
	}
	if code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable {
		res.retryAfter, res.retryAfterPresent, res.retryAfterClamped = parseRetryAfterResult(resp.Header.Get("Retry-After"), time.Now(), h.maxRetryAfter())
	}
	return res
}

const (
	defaultMaxWebhookRetryAfter = 24 * time.Hour
	defaultMaxWebhookAttempts   = 10
)

var defaultWebhookRetrySchedule = []time.Duration{
	30 * time.Second,
	time.Minute,
	2 * time.Minute,
	5 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
}

func (h *alertWebhook) maxRetryAfter() time.Duration {
	if h.timing.MaxRetryAfter > 0 {
		return h.timing.MaxRetryAfter
	}
	return defaultMaxWebhookRetryAfter
}

// parseRetryAfter accepts delay-seconds and HTTP dates. Missing, malformed,
// past, and negative values return zero so normal backoff remains in effect.
func parseRetryAfter(value string, now time.Time, maxDelay time.Duration) time.Duration {
	delay, _, _ := parseRetryAfterResult(value, now, maxDelay)
	return delay
}

func parseRetryAfterResult(value string, now time.Time, maxDelay time.Duration) (delay time.Duration, present bool, clamped bool) {
	value = strings.TrimSpace(value)
	if value == "" || maxDelay <= 0 {
		return 0, false, false
	}
	digitsOnly := true
	for _, r := range value {
		if r < '0' || r > '9' {
			digitsOnly = false
			break
		}
	}
	if digitsOnly {
		seconds, err := strconv.ParseUint(value, 10, 64)
		if err != nil || seconds > uint64(maxDelay/time.Second) {
			return maxDelay, true, true
		}
		return time.Duration(seconds) * time.Second, true, false
	}
	when, err := http.ParseTime(value)
	if err != nil || !when.After(now) {
		return 0, false, false
	}
	delay = when.Sub(now)
	if delay > maxDelay {
		return maxDelay, true, true
	}
	return delay, true, false
}

// noAnswer says, for the log, why a post got no answer, in words that carry
// nothing of the URL past its host. Go's error repeats the URL, and when the
// reply is not HTTP it quotes the reply, which from a receiver that echoes the
// request is the path. So only a timeout, a failure to reach the host, which
// names its address, and an untrusted certificate are told apart.
func (h *alertWebhook) noAnswer(err error) error {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &webhookFailure{reason: "timeout", plain: "No answer within " + h.timing.Timeout.String(), err: fmt.Errorf("no answer within %s", h.timing.Timeout)}
	}
	var dialErr *net.OpError
	if errors.As(err, &dialErr) && dialErr.Op == "dial" {
		return &webhookFailure{reason: "connect", plain: "Could not connect to " + h.cfg.Host, err: dialErr}
	}
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return &webhookFailure{reason: "tls", plain: "The certificate of " + h.cfg.Host + " is not trusted", err: certErr}
	}
	return &webhookFailure{plain: "No valid HTTP answer", err: errors.New("no valid HTTP answer")}
}

// classifyTransportFailure maps a transport error from http.Client.Do into a
// sanitized migration-000047 failure category. Cancellation is checked before
// generic dial/connect errors so a canceled dial records WebhookFailureCanceled.
func classifyTransportFailure(err error) string {
	if errors.Is(err, context.Canceled) {
		return WebhookFailureCanceled
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return WebhookFailureTimeout
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return WebhookFailureTimeout
	}
	var dialErr *net.OpError
	if errors.As(err, &dialErr) && dialErr.Op == "dial" {
		return WebhookFailureConnect
	}
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return WebhookFailureTLS
	}
	return WebhookFailureInvalidResponse
}

// webhookFailure is why a post failed: err in the words the log has always
// used, and plain in the words the Alerts page shows. Neither carries any of
// the URL past its host. status is the HTTP status the receiver answered, 0
// when it gave none. reason holds a fixed code ("timeout", "tls", "connect",
// "url", or "") — never free text or a host.
type webhookFailure struct {
	status int
	reason string
	plain  string
	err    error
}

func (f *webhookFailure) Error() string { return f.err.Error() }
func (f *webhookFailure) Unwrap() error { return f.err }

// AlertWebhookDelivery is the outcome of one post, sent or given up on after
// its retries.
type AlertWebhookDelivery struct {
	At        time.Time
	EventID   string
	Event     string
	Kind      string
	VehicleID string
	Sent      bool
	// Status is the HTTP status the receiver answered, 0 when it gave none.
	Status int
	// Problem says in plain words why a post failed; "" when it was sent.
	Problem string
	// RetryAt is when a deferred durable retry is due; zero when not deferred.
	RetryAt time.Time
}

func newAlertWebhookDelivery(ev alertWebhookEvent, err error, at, retryAt time.Time) *AlertWebhookDelivery {
	d := &AlertWebhookDelivery{
		At:        at,
		EventID:   ev.payload.ID,
		Event:     ev.payload.Event,
		Kind:      ev.payload.Kind,
		VehicleID: ev.payload.VehicleID,
		Sent:      err == nil,
		RetryAt:   retryAt,
	}
	if err == nil {
		return d
	}
	d.Problem = "The post failed"
	var f *webhookFailure
	if errors.As(err, &f) {
		d.Status, d.Problem = f.status, f.plain
	}
	return d
}

// AlertWebhookStatus is the webhook as the Alerts page shows it, read in one
// go so the page never sees the sender half way through a change.
type AlertWebhookStatus struct {
	// Host is the host of ALERT_WEBHOOK_URL, the only part of it shown: a
	// chat service's URL carries its credential in the path.
	Host    string
	Started time.Time
	// Waiting is the posts queued, Sending whether one is being sent.
	Waiting int
	Sending bool
	// RetryAt is the earliest future retry deadline in the durable outbox.
	RetryAt time.Time
	// Last is the most recent post sent or given up on, nil when none has
	// been since the server started.
	Last *AlertWebhookDelivery
}

func (h *alertWebhook) inSettleWindow(now time.Time) bool {
	h.mu.Lock()
	settled := h.settled
	started := h.started
	dur := h.settleDuration
	h.mu.Unlock()
	return !settled && now.Before(started.Add(dur))
}

func (h *alertWebhook) knowsAlertHistoryOpen(id int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, openID := range h.openIDs {
		if openID == id {
			return true
		}
	}
	return false
}

func (h *alertWebhook) allowsKind(kind string) bool {
	if h == nil || h.cfg.kinds == nil {
		return true
	}
	_, ok := h.cfg.kinds[kind]
	return ok
}

func (h *alertWebhook) status() AlertWebhookStatus {
	var dbCount int
	var hasDBCount bool
	var retries []WebhookRetrySchedule
	if h.store != nil {
		countCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		if count, err := h.store.CountPendingAlertWebhooks(countCtx); err == nil {
			dbCount = count
			hasDBCount = true
		}
		if rows, err := h.store.ListScheduledAlertWebhookRetries(countCtx, 20); err == nil {
			retries = rows
		} else if h.ctx.Err() == nil {
			slog.Error("alert webhook: list scheduled retries", "error", err)
		}
		cancel()
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	waiting := len(h.queue) + h.heldCount
	if hasDBCount {
		waiting = dbCount
		if h.sending && h.sendingFromOutbox && waiting > 0 {
			waiting--
		}
		for _, ev := range h.queue {
			if ev.outboxID == 0 {
				waiting++
			}
		}
		waiting += h.heldFallbackCount
	}

	var retryAt time.Time
	now := time.Now()
	for _, retry := range retries {
		if _, claimed := h.claimedIDs[retry.ID]; claimed {
			continue
		}
		// A deadline that has already passed is not a scheduled retry: the
		// row is due and simply not claimed yet (#1297).
		if !retry.NextAttemptAt.After(now) {
			continue
		}
		if retryAt.IsZero() || retry.NextAttemptAt.Before(retryAt) {
			retryAt = retry.NextAttemptAt
		}
	}
	if retryAt.IsZero() && h.last != nil && h.last.RetryAt.After(now) {
		retryAt = h.last.RetryAt
	}
	last := h.last
	if last != nil {
		lastCopy := *last
		if !lastCopy.RetryAt.After(now) {
			lastCopy.RetryAt = time.Time{}
		}
		last = &lastCopy
	}

	return AlertWebhookStatus{
		Host: h.cfg.Host, Started: h.started, Waiting: waiting,
		Sending: h.sending, RetryAt: retryAt, Last: last,
	}
}

// AlertWebhookStats holds cumulative delivery counters and current outbox queue depth
// for Prometheus metrics.
type AlertWebhookStats struct {
	Pending   int
	Delivered uint64
	Failed    uint64
	Attempts  uint64
}

func (h *alertWebhook) stats(ctx context.Context) AlertWebhookStats {
	var dbCount int
	var hasDBCount bool
	if h.store != nil {
		countCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if count, err := h.store.CountPendingAlertWebhooks(countCtx); err == nil {
			dbCount = count
			hasDBCount = true
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	pending := len(h.queue) + h.heldCount
	if h.store != nil {
		if hasDBCount {
			pending = dbCount
			if h.sending && h.sendingFromOutbox && pending > 0 {
				pending--
			}
			for _, ev := range h.queue {
				if ev.outboxID == 0 {
					pending++
				}
			}
			pending += h.heldFallbackCount
		} else {
			pending = -1
		}
	}

	return AlertWebhookStats{
		Pending:   pending,
		Delivered: h.deliveredCount.Load(),
		Failed:    h.failedCount.Load(),
		Attempts:  h.attemptCount.Load(),
	}
}

// signAlertWebhook is the hex HMAC-SHA256, keyed with secret, of the
// timestamp, a dot and the body. Signing the timestamp lets a receiver refuse
// a post replayed later.
func signAlertWebhook(secret []byte, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}
