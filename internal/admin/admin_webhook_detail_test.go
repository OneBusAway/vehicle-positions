package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

type failingWebhookDetailStore struct {
	*admintest.NoopStore
	getErr      error
	attemptsErr error
}

func (f *failingWebhookDetailStore) GetAlertWebhookOutbox(ctx context.Context, id int64) (alerting.WebhookOutboxEntry, error) {
	if f.getErr != nil {
		return alerting.WebhookOutboxEntry{}, f.getErr
	}
	return f.NoopStore.GetAlertWebhookOutbox(ctx, id)
}

func (f *failingWebhookDetailStore) ListAlertWebhookAttempts(ctx context.Context, outboxID int64, limit, offset int) (alerting.WebhookAttemptPage, error) {
	if f.attemptsErr != nil {
		return alerting.WebhookAttemptPage{}, f.attemptsErr
	}
	return f.NoopStore.ListAlertWebhookAttempts(ctx, outboxID, limit, offset)
}

func TestWebhookDetailPage_PermissionsAndDisabledWebhook(t *testing.T) {
	ui := newTestAdminUI(t)
	ui.alerts = alertingtest.QuietWatcher()
	st := ui.alertWebhooks.(*admintest.NoopStore)

	id, err := st.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		EventID:   "evt-perm-1",
		EventType: "raised",
		Payload:   []byte(`{"event":"raised","kind":"quiet","trip_id":10,"gtfs_trip_id":"T-PERM","vehicle_id":"bus-1","vehicle_label":"Bus 1"}`),
		Status:    "failed",
		Attempts:  2,
		CreatedAt: alertingtest.AlertT0,
	})
	require.NoError(t, err)

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	target := fmt.Sprintf("/admin/alerts/webhooks/%d", id)

	// Unauthenticated visitor is redirected to login.
	req := httptest.NewRequest(http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Contains(t, w.Header().Get("Location"), "/admin/login")

	// Viewer and admin can both read the page even when webhook sending is disabled.
	for _, role := range []string{model.RoleViewer, model.RoleAdmin} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.AddCookie(admintest.CookieFor(t, role))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code, "role=%s", role)
		body := w.Body.String()
		assert.Contains(t, body, "Gone quiet for Bus 1, raised")
		assert.Contains(t, body, "evt-perm-1")
		assert.NotContains(t, body, "/retry")
		assert.NotContains(t, body, "/retry-all")
	}
}

func TestWebhookDetailPage_MixedOutcomesTruthfulnessAndResetCounter(t *testing.T) {
	ui := newTestAdminUI(t)
	st := ui.alertWebhooks.(*admintest.NoopStore)

	base := alertingtest.AlertT0
	deliveredAt := base.Add(3 * time.Minute)
	id, err := st.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		EventID:     "evt-mixed-1",
		EventType:   "raised",
		Payload:     []byte(`{"event":"raised","kind":"off_route","trip_id":22,"gtfs_trip_id":"T-MIX","vehicle_id":"bus-22","vehicle_label":"Bus 22"}`),
		Status:      "delivered",
		Attempts:    1, // Reset after manual retry even though 3 historical attempts exist.
		CreatedAt:   base,
		DeliveredAt: &deliveredAt,
	})
	require.NoError(t, err)

	status429 := 429
	status200 := 200
	dur1 := int64(120)
	dur2 := int64(45)
	raZero := int64(0)
	completed1 := base.Add(10 * time.Second)
	completed3 := base.Add(3 * time.Minute)
	next1 := base.Add(time.Minute)

	// Oldest: failed with Retry-After=0 (must differ from absent) and clamped, scheduled retry.
	st.SeedAlertWebhookAttempt(alerting.WebhookAttempt{
		ID:                10,
		AttemptKey:        "att-10",
		OutboxID:          id,
		StartedAt:         base.Add(9 * time.Second),
		CompletedAt:       &completed1,
		DurationMs:        &dur1,
		HTTPStatus:        &status429,
		Outcome:           alerting.WebhookAttemptFailed,
		FailureReason:     alerting.WebhookFailureRateLimited,
		RetryAfterMs:      &raZero,
		RetryAfterClamped: true,
		RetryDecision:     alerting.WebhookRetryDecisionScheduled,
		NextAttemptAt:     &next1,
	})
	// Middle: unfinished in_progress attempt (unknown outcome, missing retry decision != "none").
	st.SeedAlertWebhookAttempt(alerting.WebhookAttempt{
		ID:         11,
		AttemptKey: "att-11",
		OutboxID:   id,
		StartedAt:  base.Add(time.Minute),
		Outcome:    alerting.WebhookAttemptInProgress,
	})
	// Newest: succeeded attempt with explicit RetryDecision="none" and absent Retry-After.
	st.SeedAlertWebhookAttempt(alerting.WebhookAttempt{
		ID:            12,
		AttemptKey:    "att-12",
		OutboxID:      id,
		StartedAt:     base.Add(3*time.Minute - time.Second),
		CompletedAt:   &completed3,
		DurationMs:    &dur2,
		HTTPStatus:    &status200,
		Outcome:       alerting.WebhookAttemptSucceeded,
		RetryDecision: alerting.WebhookRetryDecisionNone,
	})

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := requestAdminPage(t, mux, fmt.Sprintf("/admin/alerts/webhooks/%d", id)).Body.String()
	// Outbox state separated from attempt history, counter=1 shown without renumbering attempts.
	assert.Contains(t, body, "Current outbox state")
	assert.Contains(t, body, "Outbox attempt counter")
	assert.Contains(t, body, "#12")
	assert.Contains(t, body, "#11")
	assert.Contains(t, body, "#10")
	// Newest appears before oldest.
	assert.Less(t, strings.Index(body, "att-12"), strings.Index(body, "att-11"))
	assert.Less(t, strings.Index(body, "att-11"), strings.Index(body, "att-10"))

	// Unfinished attempt: outcome unknown, unrecorded decision (not "None"),
	// and unrecorded Retry-After (not "Not present").
	assert.Contains(t, body, "Unfinished (outcome unknown)")
	assert.Contains(t, body, "Unrecorded")
	assert.Contains(t, body, `<td class="num nowrap"><span class="muted">Unrecorded</span></td>`)

	// Retry-After 0 ms (clamped) vs Not present (on completed attempt).
	assert.Contains(t, body, "0 ms (clamped)")
	assert.Contains(t, body, `<td class="num nowrap"><span class="muted">Not present</span></td>`)

	// Explicit "none" decision vs missing decision.
	assert.Contains(t, body, "None (no retry)")
	assert.Contains(t, body, "Rate limited (HTTP 429)")
	assert.Contains(t, body, "Retry scheduled")

	// No pruning marker does not prove complete history.
	assert.Contains(t, body, "No pruning marker is recorded on this outbox entry")
}

func TestWebhookDetailPage_EmptyAndPrunedHistory(t *testing.T) {
	ui := newTestAdminUI(t)
	st := ui.alertWebhooks.(*admintest.NoopStore)

	id, err := st.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		EventID:   "evt-empty-1",
		EventType: "raised",
		Payload:   []byte(`{"event":"raised","kind":"quiet","trip_id":30,"vehicle_id":"bus-30"}`),
		Status:    "pending",
		CreatedAt: alertingtest.AlertT0,
	})
	require.NoError(t, err)

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	// Page 1 empty without pruning marker.
	body1 := requestAdminPage(t, mux, fmt.Sprintf("/admin/alerts/webhooks/%d", id)).Body.String()
	assert.Contains(t, body1, "No retained attempt history available")
	assert.Contains(t, body1, "No delivery attempt records are currently available for this outbox entry.")
	assert.Contains(t, body1, "No pruning marker is recorded")
	assert.NotContains(t, body1, "No attempts recorded")
	assert.NotContains(t, body1, "have been recorded for this post yet")

	// Page 1 empty with pruning marker: must not claim attempts were never recorded.
	st.SetAlertWebhookAttemptsPrunedAt(id, alertingtest.AlertT0.Add(time.Hour))
	body1Pruned := requestAdminPage(t, mux, fmt.Sprintf("/admin/alerts/webhooks/%d", id)).Body.String()
	assert.Contains(t, body1Pruned, "No retained attempt history available")
	assert.Contains(t, body1Pruned, "No delivery attempt records are currently available for this outbox entry.")
	assert.Contains(t, body1Pruned, "Older attempts before")
	assert.Contains(t, body1Pruned, "may have been pruned")
	assert.NotContains(t, body1Pruned, "No attempts recorded")
	assert.NotContains(t, body1Pruned, "have been recorded for this post yet")

	// Page 2 empty with pruning marker.
	body2 := requestAdminPage(t, mux, fmt.Sprintf("/admin/alerts/webhooks/%d?attempt_page=2", id)).Body.String()
	assert.Contains(t, body2, "No attempts on page 2")
	assert.Contains(t, body2, "Go to page 1")
	assert.Contains(t, body2, "Older attempts before")
	assert.Contains(t, body2, "may have been pruned")
}

func TestWebhookDetailPage_NextAttemptOnlyWhenAhead(t *testing.T) {
	ui := newTestAdminUI(t)
	st := ui.alertWebhooks.(*admintest.NoopStore)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	for _, tc := range []struct {
		name  string
		in    time.Duration
		shown bool
	}{
		{"ahead", time.Hour, true},
		{"passed", -time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, err := st.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
				EventID:       "evt-next-" + tc.name,
				EventType:     "raised",
				Payload:       []byte(`{"event":"raised","kind":"quiet","trip_id":31,"vehicle_id":"bus-31"}`),
				Status:        "pending",
				Attempts:      1,
				CreatedAt:     alertingtest.AlertT0,
				NextAttemptAt: time.Now().Add(tc.in),
			})
			require.NoError(t, err)

			body := requestAdminPage(t, mux, fmt.Sprintf("/admin/alerts/webhooks/%d", id)).Body.String()
			assert.Equal(t, tc.shown, strings.Contains(body, "Next scheduled attempt"))
		})
	}
}

func TestWebhookDetailPage_PaginationAndFilterPreservation(t *testing.T) {
	ui := newTestAdminUI(t)
	st := ui.alertWebhooks.(*admintest.NoopStore)

	id, err := st.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		EventID:   "evt-page-1",
		EventType: "raised",
		Payload:   []byte(`{"event":"raised","kind":"quiet","trip_id":40,"gtfs_trip_id":"T-PAGE","vehicle_id":"bus-40"}`),
		Status:    "failed",
		Attempts:  25,
		CreatedAt: alertingtest.AlertT0,
	})
	require.NoError(t, err)

	for i := 1; i <= alerting.DefaultWebhookAttemptLimit+3; i++ {
		st.SeedAlertWebhookAttempt(alerting.WebhookAttempt{
			ID:         int64(i),
			AttemptKey: fmt.Sprintf("att-p-%d", i),
			OutboxID:   id,
			StartedAt:  alertingtest.AlertT0.Add(time.Duration(i) * time.Second),
			Outcome:    alerting.WebhookAttemptFailed,
		})
	}

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	// Open /admin/alerts with both Cleared and Recent Deliveries filters + arbitrary/unsafe param.
	alertsBody := requestAdminPage(t, mux, "/admin/alerts?kind=quiet&route_id=R1&q=bus&wh_status=failed&wh_kind=quiet&wh_q=T-PAGE&return_to=https://evil.example&bogus=1").Body.String()
	expectedDetailHref := fmt.Sprintf(`href="/admin/alerts/webhooks/%d?kind=quiet&amp;q=bus&amp;route_id=R1&amp;wh_kind=quiet&amp;wh_q=T-PAGE&amp;wh_status=failed"`, id)
	assert.Contains(t, alertsBody, expectedDetailHref)

	// Open Details page 1 and check BackURL + Next attempt page link preserve filters and drop unsafe params.
	detail1 := requestAdminPage(t, mux, fmt.Sprintf("/admin/alerts/webhooks/%d?kind=quiet&route_id=R1&q=bus&wh_status=failed&wh_kind=quiet&wh_q=T-PAGE&return_to=https://evil.example", id)).Body.String()
	assert.Contains(t, detail1, `href="/admin/alerts?kind=quiet&amp;q=bus&amp;route_id=R1&amp;wh_kind=quiet&amp;wh_q=T-PAGE&amp;wh_status=failed#webhook-deliveries"`)
	assert.Contains(t, detail1, `attempt_page=2`)
	assert.Equal(t, alerting.DefaultWebhookAttemptLimit, strings.Count(detail1, `<span class="sub">att-p-`))
	assert.Contains(t, detail1, `<span class="sub">att-p-23</span>`)
	assert.Contains(t, detail1, `<span class="sub">att-p-4</span>`)
	assert.NotContains(t, detail1, `<span class="sub">att-p-3</span>`)
	assert.NotContains(t, detail1, `<span class="sub">att-p-2</span>`)
	assert.NotContains(t, detail1, `<span class="sub">att-p-1</span>`)
	assert.NotContains(t, detail1, "evil.example")

	// Open Details page 2 and check Prev link + remaining items.
	detail2 := requestAdminPage(t, mux, fmt.Sprintf("/admin/alerts/webhooks/%d?kind=quiet&route_id=R1&q=bus&wh_status=failed&wh_kind=quiet&wh_q=T-PAGE&attempt_page=2", id)).Body.String()
	assert.Equal(t, 3, strings.Count(detail2, `<span class="sub">att-p-`))
	assert.Contains(t, detail2, `<span class="sub">att-p-3</span>`)
	assert.Contains(t, detail2, `<span class="sub">att-p-1</span>`)
	assert.Contains(t, detail2, "Previous")
	assert.NotContains(t, detail2, "Next</a>")

	// Long zero-padded numeric wh_q accepted by Recent Deliveries is preserved across
	// Details, attempt pagination, and Back navigation; long nonnumeric wh_q is dropped.
	longNumericQ := strings.Repeat("0", 256) + "40"
	alertsLongNum := requestAdminPage(t, mux, "/admin/alerts?wh_q="+longNumericQ).Body.String()
	assert.Contains(t, alertsLongNum, fmt.Sprintf(`href="/admin/alerts/webhooks/%d?wh_q=40"`, id))

	detailLongNum := requestAdminPage(t, mux, fmt.Sprintf("/admin/alerts/webhooks/%d?wh_q=%s", id, longNumericQ)).Body.String()
	assert.Contains(t, detailLongNum, `href="/admin/alerts?wh_q=40#webhook-deliveries"`)
	assert.Contains(t, detailLongNum, fmt.Sprintf(`href="/admin/alerts/webhooks/%d?attempt_page=2&amp;wh_q=40"`, id))

	longNonNumericQ := strings.Repeat("x", 256)
	detailLongNonNum := requestAdminPage(t, mux, fmt.Sprintf("/admin/alerts/webhooks/%d?wh_q=%s", id, longNonNumericQ)).Body.String()
	assert.Contains(t, detailLongNonNum, `href="/admin/alerts#webhook-deliveries"`)
	assert.NotContains(t, detailLongNonNum, longNonNumericQ)
}

func TestWebhookDetailPage_ErrorsAndRedaction(t *testing.T) {
	ui := newTestAdminUI(t)
	st := ui.alertWebhooks.(*admintest.NoopStore)

	id, err := st.EnqueueAlertWebhook(context.Background(), alerting.WebhookOutboxEntry{
		EventID:   `evt-<script>alert(1)</script>`,
		EventType: "raised",
		Payload:   []byte(`{"event":"raised","kind":"quiet","vehicle_id":"bus-xss","vehicle_label":"<b>Bus</b>","secret_payload_field":"DO_NOT_LEAK","url":"https://hooks.slack.com/services/T00/B00/SECRET"}`),
		Status:    "failed",
		LastError: "raw last error secret https://hooks.slack.com/services/T00/B00/SECRET",
		CreatedAt: alertingtest.AlertT0,
	})
	require.NoError(t, err)

	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	// Invalid IDs and missing parent -> 404.
	for _, path := range []string{"/admin/alerts/webhooks/abc", "/admin/alerts/webhooks/0", "/admin/alerts/webhooks/-5", "/admin/alerts/webhooks/99999"} {
		res := requestAdminPage(t, mux, path)
		assert.Equal(t, http.StatusNotFound, res.Code, path)
	}

	// Redaction and HTML escaping.
	body := requestAdminPage(t, mux, fmt.Sprintf("/admin/alerts/webhooks/%d", id)).Body.String()
	assert.NotContains(t, body, "DO_NOT_LEAK")
	assert.NotContains(t, body, "secret_payload_field")
	assert.NotContains(t, body, "hooks.slack.com")
	assert.NotContains(t, body, "raw last error secret")
	assert.NotContains(t, body, "<script>alert(1)</script>")
	assert.Contains(t, body, "&lt;script&gt;alert(1)&lt;/script&gt;")
	assert.Contains(t, body, "&lt;b&gt;Bus&lt;/b&gt;")

	// Store error on parent -> 500.
	failParentUI := newTestAdminUI(t)
	failParentUI.alertWebhooks = &failingWebhookDetailStore{NoopStore: st, getErr: errors.New("db down")}
	failParentMux := http.NewServeMux()
	RegisterAdminUI(failParentMux, failParentUI)
	assert.Equal(t, http.StatusInternalServerError, requestAdminPage(t, failParentMux, fmt.Sprintf("/admin/alerts/webhooks/%d", id)).Code)

	// Store error on attempts only -> 200 with parent summary + unavailable history notice.
	failAttemptsUI := newTestAdminUI(t)
	failAttemptsUI.alertWebhooks = &failingWebhookDetailStore{NoopStore: st, attemptsErr: errors.New("attempts db down")}
	failAttemptsMux := http.NewServeMux()
	RegisterAdminUI(failAttemptsMux, failAttemptsUI)
	res := requestAdminPage(t, failAttemptsMux, fmt.Sprintf("/admin/alerts/webhooks/%d", id))
	assert.Equal(t, http.StatusOK, res.Code)
	assert.Contains(t, res.Body.String(), "Attempt history is unavailable")
	assert.Contains(t, res.Body.String(), "Current outbox state")
}
