package admin

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// webhookDetailView is the view model for GET /admin/alerts/webhooks/{id}.
type webhookDetailView struct {
	ID            int64
	EventID       string
	What          string
	Vehicle       string
	EventType     string
	Status        string
	Attempts      int
	CreatedAt     string
	DeliveredAt   string
	NextAttemptAt string
	AlertOver     bool
	Superseded    bool
	Timezone      string
	BackURL       string

	AttemptsError    bool
	AttemptsPrunedAt string
	AttemptRows      []webhookAttemptRow
	AttemptPage      int
	FirstPageURL     string
	PrevURL          string
	NextURL          string
}

// webhookAttemptRow is one persisted HTTP delivery attempt in the timeline.
type webhookAttemptRow struct {
	ID            int64
	AttemptKey    string
	StartedAt     string
	CompletedAt   string
	Duration      string
	Outcome       string
	HTTPStatus    string
	FailureLabel  string
	RetryAfter    string
	RetryDecision string
	NextAttemptAt string
}

// readAlertsReturnParams extracts and validates only the known Cleared and
// Recent Deliveries filter/page parameters so internal navigation never trusts
// arbitrary return URLs or unknown query parameters.
func readAlertsReturnParams(query url.Values) url.Values {
	v := url.Values{}
	if kind := query.Get("kind"); kind != "" {
		if _, ok := alertKindTitle(kind); ok {
			v.Set("kind", kind)
		}
	}
	if routeID := query.Get("route_id"); routeID != "" && httpx.ValidateListQuery(routeID) == nil {
		v.Set("route_id", routeID)
	}
	if q := strings.TrimSpace(withoutLineBreaks.Replace(query.Get("q"))); q != "" && httpx.ValidateListQuery(q) == nil {
		v.Set("q", q)
	}
	if page := adminPageNumber(query); page > 1 {
		v.Set("page", strconv.Itoa(page))
	}
	whStatus, whKind, whQ, whPage := readWebhookDeliveryFilter(query)
	if whStatus != "" {
		v.Set("wh_status", whStatus)
	}
	if whKind != "" {
		v.Set("wh_kind", whKind)
	}
	if whQ != "" {
		if httpx.ValidateListQuery(whQ) == nil {
			v.Set("wh_q", whQ)
		} else if tripID, err := strconv.ParseInt(whQ, 10, 64); err == nil {
			v.Set("wh_q", strconv.FormatInt(tripID, 10))
		}
	}
	if whPage > 1 {
		v.Set("wh_page", strconv.Itoa(whPage))
	}
	return v
}

func webhookAttemptPageNumber(query url.Values) int {
	if raw := query.Get("attempt_page"); raw != "" {
		if p, err := strconv.Atoi(raw); err == nil && p >= 1 && p <= maxAdminPage {
			return p
		}
	}
	return 1
}

func webhookDeliveryDetailURL(id int64, returnParams url.Values) string {
	base := "/admin/alerts/webhooks/" + strconv.FormatInt(id, 10)
	if len(returnParams) == 0 {
		return base
	}
	return base + "?" + returnParams.Encode()
}

func webhookAttemptPageURL(id int64, returnParams url.Values, attemptPage int) string {
	v := make(url.Values, len(returnParams)+1)
	for k, vals := range returnParams {
		cp := make([]string, len(vals))
		copy(cp, vals)
		v[k] = cp
	}
	if attemptPage > 1 {
		v.Set("attempt_page", strconv.Itoa(attemptPage))
	} else {
		v.Del("attempt_page")
	}
	base := "/admin/alerts/webhooks/" + strconv.FormatInt(id, 10)
	if len(v) == 0 {
		return base
	}
	return base + "?" + v.Encode()
}

func alertsReturnURL(returnParams url.Values) string {
	if len(returnParams) == 0 {
		return "/admin/alerts#webhook-deliveries"
	}
	return "/admin/alerts?" + returnParams.Encode() + "#webhook-deliveries"
}

func sanitizedWebhookFailureLabel(reason, outcome string) string {
	switch reason {
	case "":
		if outcome == alerting.WebhookAttemptInProgress {
			return "Unrecorded"
		}
		return "—"
	case alerting.WebhookFailureEncode:
		return "Payload encode error"
	case alerting.WebhookFailureURL:
		return "Invalid destination URL"
	case alerting.WebhookFailureTimeout:
		return "Request timed out"
	case alerting.WebhookFailureConnect:
		return "Connection failed"
	case alerting.WebhookFailureTLS:
		return "TLS error"
	case alerting.WebhookFailureInvalidResponse:
		return "Invalid HTTP response"
	case alerting.WebhookFailureRedirect:
		return "Redirect rejected"
	case alerting.WebhookFailureRateLimited:
		return "Rate limited (HTTP 429)"
	case alerting.WebhookFailureHTTP4xx:
		return "HTTP 4xx error"
	case alerting.WebhookFailureHTTP5xx:
		return "HTTP 5xx error"
	case alerting.WebhookFailureCanceled:
		return "Canceled"
	case alerting.WebhookFailureOther:
		return "Other delivery error"
	default:
		return "Delivery error"
	}
}

func formatWebhookRetryDecision(decision string) string {
	switch decision {
	case "":
		return "Unrecorded"
	case alerting.WebhookRetryDecisionNone:
		return "None (no retry)"
	case alerting.WebhookRetryDecisionInlineRetry:
		return "Inline retry"
	case alerting.WebhookRetryDecisionScheduled:
		return "Retry scheduled"
	case alerting.WebhookRetryDecisionScheduleFailed:
		return "Retry schedule failed"
	case alerting.WebhookRetryDecisionExhausted:
		return "Retries exhausted"
	case alerting.WebhookRetryDecisionTerminal:
		return "Terminal (not retried)"
	case alerting.WebhookRetryDecisionCanceled:
		return "Canceled"
	default:
		return decision
	}
}

func newWebhookDetailView(entry alerting.WebhookOutboxEntry, page alerting.WebhookAttemptPage, attemptsError bool, returnParams url.Values, attemptPage int, loc *time.Location, now time.Time) webhookDetailView {
	at := func(t time.Time) string { return t.In(loc).Format("15:04") + ", " + formatDay(t, loc, now) }
	atSec := func(t time.Time) string { return t.In(loc).Format("15:04:05") + ", " + formatDay(t, loc, now) }

	what, vehicle := webhookDeliverySummary(entry)
	status := cmp.Or(entry.Status, "pending")
	v := webhookDetailView{
		ID:            entry.ID,
		EventID:       cmp.Or(entry.EventID, "—"),
		What:          what,
		Vehicle:       vehicle,
		EventType:     entry.EventType,
		Status:        status,
		Attempts:      entry.Attempts,
		CreatedAt:     at(entry.CreatedAt),
		AlertOver:     entry.AlertOver,
		Superseded:    entry.Superseded,
		Timezone:      loc.String(),
		BackURL:       alertsReturnURL(returnParams),
		AttemptsError: attemptsError,
		AttemptPage:   attemptPage,
	}
	if status == "delivered" && entry.DeliveredAt != nil && !entry.DeliveredAt.IsZero() {
		v.DeliveredAt = at(*entry.DeliveredAt)
	} else if status == "pending" && entry.NextAttemptAt.After(now) {
		v.NextAttemptAt = at(entry.NextAttemptAt)
	}
	if attemptPage > 1 {
		v.FirstPageURL = webhookAttemptPageURL(entry.ID, returnParams, 1)
		v.PrevURL = webhookAttemptPageURL(entry.ID, returnParams, attemptPage-1)
	}
	if attemptsError {
		return v
	}
	if page.AttemptsPrunedAt != nil && !page.AttemptsPrunedAt.IsZero() {
		v.AttemptsPrunedAt = atSec(*page.AttemptsPrunedAt)
	}
	if page.HasMore {
		v.NextURL = webhookAttemptPageURL(entry.ID, returnParams, attemptPage+1)
	}

	v.AttemptRows = make([]webhookAttemptRow, 0, len(page.Attempts))
	for _, a := range page.Attempts {
		row := webhookAttemptRow{
			ID:            a.ID,
			AttemptKey:    cmp.Or(a.AttemptKey, "—"),
			StartedAt:     atSec(a.StartedAt),
			CompletedAt:   "Unrecorded",
			Duration:      "Unrecorded",
			Outcome:       a.Outcome,
			HTTPStatus:    "—",
			FailureLabel:  sanitizedWebhookFailureLabel(a.FailureReason, a.Outcome),
			RetryDecision: formatWebhookRetryDecision(a.RetryDecision),
		}
		if a.CompletedAt != nil && !a.CompletedAt.IsZero() {
			row.CompletedAt = atSec(*a.CompletedAt)
		}
		if a.DurationMs != nil {
			row.Duration = fmt.Sprintf("%d ms", *a.DurationMs)
		}
		if a.HTTPStatus != nil {
			row.HTTPStatus = strconv.Itoa(*a.HTTPStatus)
		}
		if a.RetryAfterMs != nil {
			row.RetryAfter = fmt.Sprintf("%d ms", *a.RetryAfterMs)
			if a.RetryAfterClamped {
				row.RetryAfter += " (clamped)"
			}
		}
		if a.NextAttemptAt != nil && !a.NextAttemptAt.IsZero() {
			row.NextAttemptAt = atSec(*a.NextAttemptAt)
		}
		v.AttemptRows = append(v.AttemptRows, row)
	}
	return v
}

// alertWebhookDetailPage renders the read-only delivery timeline for one
// webhook outbox entry and its retained HTTP attempt history.
func (ui *AdminUI) alertWebhookDetailPage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	if ui.alertWebhooks == nil {
		http.NotFound(w, r)
		return
	}

	entry, err := ui.alertWebhooks.GetAlertWebhookOutbox(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrWebhookOutboxNotFound) {
			http.NotFound(w, r)
			return
		}
		slog.Error("webhook detail: get outbox entry", "outbox_id", id, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	query := r.URL.Query()
	returnParams := readAlertsReturnParams(query)
	attemptPage := webhookAttemptPageNumber(query)
	offset := (attemptPage - 1) * alerting.DefaultWebhookAttemptLimit

	var attemptResult alerting.WebhookAttemptPage
	var attemptsError bool
	attemptResult, err = ui.alertWebhooks.ListAlertWebhookAttempts(r.Context(), id, alerting.DefaultWebhookAttemptLimit, offset)
	if err != nil {
		if errors.Is(err, store.ErrWebhookOutboxNotFound) {
			http.NotFound(w, r)
			return
		}
		slog.Error("webhook detail: list attempts", "outbox_id", id, "error", err)
		attemptsError = true
	}

	ix := ui.reports.Index()
	loc := pageLocation(ix)
	now := time.Now()
	detail := newWebhookDetailView(entry, attemptResult, attemptsError, returnParams, attemptPage, loc, now)

	ui.renderAdmin(w, r, http.StatusOK, "webhook_detail.html", map[string]interface{}{
		"Title":  "Webhook delivery",
		"Page":   "alerts",
		"Detail": detail,
	})
}
