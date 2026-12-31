package admin

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// alertsPageRefresh is how often, in seconds, the Alerts page reloads itself
// (reloadData).
const alertsPageRefresh = "30"

// alertRow is one alert on the Alerts page.
type alertRow struct {
	// Kind is the alert's kind as the API names it, which the page's chips
	// show and hide rows by; Title is the kind in words, and Icon its symbol
	// in web/static/icons.svg.
	Kind   string
	Title  string
	Icon   string
	Detail string
	// Since is when the alert began, on the page's clock.
	Since        string
	VehicleID    string
	VehicleLabel string
	DriverName   string
	Route        tripRoute
	// RouteLine names where the trip goes, as on the trip page; empty when
	// the schedule does not have the trip.
	RouteLine  string
	GtfsTripID string
	// MapURL opens the trip's page, whose map starts on the vehicle's last
	// report. The live map would not do: it drops a vehicle
	// STALENESS_THRESHOLD after its last report.
	MapURL string
	// TripURL opens the Trips page on this vehicle's active trip, which is
	// where the trip can be ended.
	TripURL string
}

// alertKindCount is one of the Alerts page's chips: a kind, or "all", and how
// many alerts of it are open.
type alertKindCount struct {
	Kind  string
	Label string
	Count int
}

// clearedAlertRow is one cleared alert on the Alerts page.
type clearedAlertRow struct {
	// Title is the kind in words.
	Title        string
	VehicleID    string
	VehicleLabel string
	// Route is the trip not started for a not-started alert, the trip
	// running for the others, and GtfsTripID that trip.
	Route      tripRoute
	GtfsTripID string
	// TripID opens the trip running, or for a not-started alert the
	// vehicle's last.
	TripID int64
	// Raised and Cleared are on the page's clock, RaisedDay the day it was
	// raised on, and Lasted is from one to the other.
	Raised    string
	RaisedDay string
	Cleared   string
	Lasted    string
}

// alertKinds are the kinds in the order the chips show them, with each kind
// in words and its symbol.
var alertKinds = []struct{ kind, title, icon string }{
	{alerting.AlertQuiet, "Gone quiet", "signal_disconnected"},
	{alerting.AlertNotMoving, "Not moving", "stop_circle"},
	{alerting.AlertOffRoute, "Off route", "wrong_location"},
	{alerting.AlertNotStarted, "Not started", "pending_actions"},
	{alerting.AlertBunched, "Bunched", "layers"},
}

// newAlertRow is a's row, with the off-route distance from settings, the
// route's badge and the trip's headsign from the schedule ix (nil when none
// is loaded), and its time on the clock loc.
func newAlertRow(a alerting.AlertEntry, settings alerting.AlertSettings, ix *rider.Index, loc *time.Location) alertRow {
	duration := humanizeDuration(time.Duration(a.DurationSeconds) * time.Second)
	row := alertRow{
		Kind:         a.Kind,
		Since:        a.Since.In(loc).Format("15:04"),
		VehicleID:    a.Trip.VehicleID,
		VehicleLabel: cmp.Or(a.Trip.VehicleLabel, a.Trip.VehicleID),
		DriverName:   a.Trip.DriverName,
		GtfsTripID:   a.Trip.GtfsTripID,
		MapURL:       "/admin/trips/" + strconv.FormatInt(a.Trip.ID, 10),
		TripURL:      tripsPageURL("active", a.Trip.VehicleID, "", 1),
	}
	routeID := a.Trip.RouteID
	switch a.Kind {
	case alerting.AlertQuiet:
		row.Detail = "No report for " + duration
	case alerting.AlertOffRoute:
		row.Detail = fmt.Sprintf("Over %.0f m from its route for %s", settings.OffRouteDistance, duration)
	case alerting.AlertNotStarted:
		// The vehicle and driver are the last trip's, the route and trip the
		// one not started. The vehicle has no trip running for Trip to open,
		// so it opens all of the vehicle's trips.
		row.Detail = fmt.Sprintf("Next on block %s, due %s ago", a.NextTrip.BlockID, duration)
		routeID = a.NextTrip.RouteID
		row.GtfsTripID = a.NextTrip.GtfsTripID
		row.TripURL = tripsPageURL("", a.Trip.VehicleID, "", 1)
	case alerting.AlertBunched:
		row.Detail = alerting.AheadWords(a.Ahead)
	default:
		row.Detail = fmt.Sprintf("Under %.0f m in %s", alerting.StoppedRadius, duration)
	}
	for _, k := range alertKinds {
		if k.kind == a.Kind {
			row.Title, row.Icon = k.title, k.icon
		}
	}
	row.Route = routeBadge(ix, routeID)
	row.RouteLine = row.Route.LongName
	if ix != nil {
		if info, ok := ix.Trip(row.GtfsTripID); ok && info.Headsign != "" {
			row.RouteLine = "To " + info.Headsign
			if row.Route.LongName != "" {
				row.RouteLine = row.Route.LongName + " to " + info.Headsign
			}
		}
	}
	return row
}

// newClearedAlertRow is a's row, with the route's badge from the schedule ix
// (nil when none is loaded) and its times on the clock loc, as of now.
func newClearedAlertRow(a alerting.ClearedAlert, ix *rider.Index, loc *time.Location, now time.Time) clearedAlertRow {
	row := clearedAlertRow{
		VehicleID:    a.VehicleID,
		VehicleLabel: cmp.Or(a.VehicleLabel, a.VehicleID),
		Route:        routeBadge(ix, a.RouteID),
		GtfsTripID:   a.GtfsTripID,
		TripID:       a.TripID,
		Raised:       a.RaisedAt.In(loc).Format("15:04"),
		RaisedDay:    formatDay(a.RaisedAt, loc, now),
		Cleared:      a.ClearedAt.In(loc).Format("15:04"),
		Lasted:       formatMinutes(a.ClearedAt.Sub(a.RaisedAt)),
	}
	row.Title, _ = alertKindTitle(a.Kind)
	return row
}

// webhookDeliveryRow is one outbox post in the Alerts page's Recent Deliveries list.
type webhookDeliveryRow struct {
	ID          int64
	DetailsURL  string
	When        string
	DeliveredAt string
	NextRetryAt string
	What        string
	VehicleID   string
	Status      string
	Attempts    int
	Error       string
	AlertOver   bool
	Superseded  bool
}

// webhookView is the Alerts page's webhook card: where alerts are posted and
// how the posts have gone since the server started.
type webhookView struct {
	// Host is the host of ALERT_WEBHOOK_URL; "" when the setting is unset.
	Host string
	// Started is when the webhook started, on the page's clock.
	Started string
	// Waiting is how many posts are queued, in words.
	Waiting string
	// NextRetryAt is the earliest receiver-requested retry, if one is scheduled.
	NextRetryAt string
	// Last is the most recent post, nil when none has been made.
	Last *webhookPostView

	// FailedCount is the total number of failed alert webhooks in the outbox.
	FailedCount int
	// Deliveries is the current page of recent outbox deliveries.
	Deliveries []webhookDeliveryRow
	// AnyRetryable is whether Retry all has a post to send again, counting those
	// that Deliveries leaves out.
	AnyRetryable bool

	// ShowDeliveries controls whether the Recent Deliveries section renders.
	ShowDeliveries  bool
	DeliveriesError bool
	// Filter and pagination state for Recent Deliveries.
	Status         string
	Kind           string
	Query          string
	HasFilter      bool
	Page           int
	Total          int
	TotalLabel     string
	TotalCapped    bool
	TotalPages     int
	StatusLinks    []statusLink
	KindLinks      []statusLink
	ClearSearchURL string
	PrevURL        string
	NextURL        string
}

// webhookPostView is one post as the card shows it.
type webhookPostView struct {
	Sent     bool
	Retrying bool
	// When and RetryAt are on the page's clock; What says which alert it was about.
	When    string
	RetryAt string
	What    string
	// Problem says why it failed, in plain words.
	Problem string
}

// webhookDeliverySummary extracts the human-readable alert summary and vehicle
// name from an outbox entry's JSON payload.
func webhookDeliverySummary(entry alerting.WebhookOutboxEntry) (what, vehicle string) {
	var p struct {
		Event        string `json:"event"`
		Kind         string `json:"kind"`
		VehicleID    string `json:"vehicle_id"`
		VehicleLabel string `json:"vehicle_label"`
	}
	_ = json.Unmarshal(entry.Payload, &p)
	title, ok := alertKindTitle(p.Kind)
	if !ok {
		title = p.Kind
	}
	vehicle = cmp.Or(p.VehicleLabel, p.VehicleID)
	what = entry.EventType
	if title != "" && vehicle != "" {
		what = fmt.Sprintf("%s for %s, %s", title, vehicle, p.Event)
	} else if title != "" {
		what = title
	}
	return what, vehicle
}

// newWebhookView is the card for s, the webhook's state; nil s is the
// webhook unset. Times are on the clock loc, as of now.
func newWebhookView(s *alerting.AlertWebhookStatus, deliveries []alerting.WebhookOutboxEntry, failedCount int, loc *time.Location, now time.Time) webhookView {
	if s == nil && failedCount == 0 && len(deliveries) == 0 {
		return webhookView{}
	}
	at := func(t time.Time) string { return t.In(loc).Format("15:04") + ", " + formatDay(t, loc, now) }
	var v webhookView
	if s != nil {
		v.Host = s.Host
		v.Started = at(s.Started)
		if !s.RetryAt.IsZero() {
			v.NextRetryAt = at(s.RetryAt)
		}
		v.Waiting = "None"
		switch {
		case s.Sending && s.Waiting > 0:
			v.Waiting = fmt.Sprintf("1 being sent, %d waiting", s.Waiting)
		case s.Sending:
			v.Waiting = "1 being sent"
		case s.Waiting > 0:
			v.Waiting = countOf(s.Waiting, "post", "posts") + " waiting"
		}
		if last := s.Last; last != nil {
			title, ok := alertKindTitle(last.Kind)
			if !ok {
				title = last.Kind
			}
			v.Last = &webhookPostView{
				Sent:     last.Sent,
				Retrying: !last.RetryAt.IsZero(),
				When:     at(last.At),
				RetryAt:  at(last.RetryAt),
				What:     fmt.Sprintf("%s for %s, %s", title, last.VehicleID, last.Event),
				Problem:  last.Problem,
			}
		}
	}
	v.FailedCount = failedCount
	for _, entry := range deliveries {
		what, vehicle := webhookDeliverySummary(entry)
		status := cmp.Or(entry.Status, "pending")
		var deliveredAt, nextRetryAt string
		if status == "delivered" && entry.DeliveredAt != nil && !entry.DeliveredAt.IsZero() {
			deliveredAt = at(*entry.DeliveredAt)
		} else if status == "pending" && entry.NextAttemptAt.After(now) {
			nextRetryAt = at(entry.NextAttemptAt)
		}
		v.Deliveries = append(v.Deliveries, webhookDeliveryRow{
			ID:          entry.ID,
			What:        what,
			VehicleID:   vehicle,
			Status:      status,
			Attempts:    entry.Attempts,
			Error:       entry.LastError,
			When:        at(entry.CreatedAt),
			DeliveredAt: deliveredAt,
			NextRetryAt: nextRetryAt,
			AlertOver:   entry.AlertOver,
			Superseded:  entry.Superseded,
		})
	}
	return v
}

// alertKindTitle is kind in words, and false when there is no such kind.
func alertKindTitle(kind string) (string, bool) {
	for _, k := range alertKinds {
		if k.kind == kind {
			return k.title, true
		}
	}
	return "", false
}

// alertRowMatches reports whether an open alert row matches the lowercased
// search term q by vehicle ID or label, trip ID, GTFS trip ID, route ID, or
// route name (short or long).
func alertRowMatches(row alertRow, tripID int64, lowerQ string) bool {
	if lowerQ == "" {
		return true
	}
	tripIDStr := strconv.FormatInt(tripID, 10)
	for _, field := range []string{
		row.VehicleID,
		row.VehicleLabel,
		tripIDStr,
		row.GtfsTripID,
		row.Route.ID,
		row.Route.Name,
		row.Route.LongName,
	} {
		if strings.Contains(strings.ToLower(field), lowerQ) {
			return true
		}
	}
	return false
}

// clearedAlertsURL is an /admin/alerts link that shows the cleared alerts of
// kind, "" for every kind, on the route routeID, "" for every route, filtered
// by q (when non-empty), from page, at the list.
func clearedAlertsURL(kind, routeID, q string, page int) string {
	return clearedAlertsURLWithBase(nil, kind, routeID, q, page)
}

func clearedAlertsURLWithBase(base url.Values, kind, routeID, q string, page int) string {
	v := make(url.Values, len(base))
	for k, vals := range base {
		cp := make([]string, len(vals))
		copy(cp, vals)
		v[k] = cp
	}
	for _, k := range []string{"kind", "route_id", "q", "page"} {
		v.Del(k)
	}
	for k, vals := range clearedAlertsParams(kind, routeID, q) {
		v[k] = vals
	}
	if page > 1 {
		v.Set("page", strconv.Itoa(page))
	}
	if len(v) == 0 {
		return "/admin/alerts#cleared"
	}
	return "/admin/alerts?" + v.Encode() + "#cleared"
}

func clearedAlertsParams(kind, routeID, q string) url.Values {
	v := url.Values{}
	if kind != "" {
		v.Set("kind", kind)
	}
	if routeID != "" {
		v.Set("route_id", routeID)
	}
	if q != "" {
		v.Set("q", q)
	}
	return v
}

func readWebhookDeliveryFilter(query url.Values) (status, kind, q string, page int) {
	switch query.Get("wh_status") {
	case "delivered", "failed", "pending":
		status = query.Get("wh_status")
	}
	if k := query.Get("wh_kind"); k != "" {
		if _, ok := alertKindTitle(k); ok {
			kind = k
		}
	}
	q = strings.TrimSpace(withoutLineBreaks.Replace(query.Get("wh_q")))
	page = 1
	if raw := query.Get("wh_page"); raw != "" {
		if p, err := strconv.Atoi(raw); err == nil && p >= 1 && p <= maxAdminPage {
			page = p
		}
	}
	return status, kind, q, page
}

func webhookDeliveriesURL(base url.Values, status, kind, q string, page int) string {
	v := make(url.Values, len(base))
	for k, vals := range base {
		cp := make([]string, len(vals))
		copy(cp, vals)
		v[k] = cp
	}
	if status != "" {
		v.Set("wh_status", status)
	} else {
		v.Del("wh_status")
	}
	if kind != "" {
		v.Set("wh_kind", kind)
	} else {
		v.Del("wh_kind")
	}
	if q != "" {
		v.Set("wh_q", q)
	} else {
		v.Del("wh_q")
	}
	if page > 1 {
		v.Set("wh_page", strconv.Itoa(page))
	} else {
		v.Del("wh_page")
	}
	if len(v) == 0 {
		return "/admin/alerts#webhook-deliveries"
	}
	return "/admin/alerts?" + v.Encode() + "#webhook-deliveries"
}

// alertsHeadline is the Alerts page's headline, from the count of open alerts.
func alertsHeadline(open int) string {
	switch open {
	case 0:
		return "No alerts are open"
	case 1:
		return "1 alert is open"
	default:
		return strconv.Itoa(open) + " alerts are open"
	}
}

// alertsUnavailable answers an Alerts page the database could not list. Its
// Refresh header has the page asked for again, so one left open recovers when
// the outage ends: a plain error has no script to reload it (reloadData).
func alertsUnavailable(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Refresh", alertsPageRefresh+"; url="+reloadURL(r))
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

// withoutLineBreaks takes line breaks out of a search, as the browser does for
// the search box. One left in q would make the box look edited for good, and
// the page would never reload itself (app.js).
var withoutLineBreaks = strings.NewReplacer("\r", "", "\n", "")

// readClearedAlertsFilter applies the same filters to the history list and CSV.
// Whether q is too long is left to them: the page shows it beside the search.
func readClearedAlertsFilter(w http.ResponseWriter, query url.Values) (kind, routeID, q string, valid bool) {
	kind = query.Get("kind")
	if _, ok := alertKindTitle(kind); kind != "" && !ok {
		http.Error(w, "kind must be quiet, not_moving, off_route, not_started or bunched", http.StatusBadRequest)
		return "", "", "", false
	}
	routeID = query.Get("route_id")
	if err := httpx.ValidateListQuery(routeID); err != nil {
		http.Error(w, "route_id is too long", http.StatusBadRequest)
		return "", "", "", false
	}
	q = strings.TrimSpace(withoutLineBreaks.Replace(query.Get("q")))
	return kind, routeID, q, true
}

// alertsPage renders the current alerts, longest-running first, and below
// them a page of the cleared ones, newest first, of every kind or of the one
// ?kind= names, and on every route or on the one ?route_id= names.
func (ui *AdminUI) alertsPage(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	kind, routeID, q, valid := readClearedAlertsFilter(w, query)
	if !valid {
		return
	}
	page := adminPageNumber(query)

	now := time.Now()
	alerts, err := ui.alerts.List(r.Context(), now)
	if err != nil {
		slog.Error("alerts: list alerts", "error", err)
		alertsUnavailable(w, r)
		return
	}
	// A page of rows at a time, newest first. Without q or a route, this
	// reads through an index on when each alert cleared so the page cost stays
	// bounded; either one filters retained history (bounded by pruning) before
	// pagination.
	// A search that is refused is shown with its error, over empty lists.
	status := http.StatusOK
	var cleared []alerting.ClearedAlert
	problem := searchProblem(q)
	if problem != "" {
		status = http.StatusBadRequest
	} else if cleared, err = ui.clearedAlerts.ListClearedAlerts(r.Context(), kind, routeID, q, adminPageSize+1, adminPageOffset(page)); err != nil {
		slog.Error("alerts: list cleared alerts", "kind", kind, "error", err)
		alertsUnavailable(w, r)
		return
	}
	hasMore := len(cleared) > adminPageSize
	if hasMore {
		cleared = cleared[:adminPageSize]
	}

	ix := ui.reports.Index()
	loc := pageLocation(ix)
	lowerQ := strings.ToLower(q)
	rows := make([]alertRow, 0, len(alerts))
	byKind := make(map[string]int, len(alertKinds))
	for _, a := range alerts {
		row := newAlertRow(a, ui.alerts.Settings(), ix, loc)
		if !alertRowMatches(row, a.Trip.ID, lowerQ) {
			continue
		}
		rows = append(rows, row)
		byKind[a.Kind]++
	}
	kinds := make([]alertKindCount, 0, len(alertKinds)+1)
	kinds = append(kinds, alertKindCount{Kind: "all", Label: "All", Count: len(rows)})
	for _, k := range alertKinds {
		kinds = append(kinds, alertKindCount{Kind: k.kind, Label: k.title, Count: byKind[k.kind]})
	}

	clearedRows := make([]clearedAlertRow, 0, len(cleared))
	for _, a := range cleared {
		clearedRows = append(clearedRows, newClearedAlertRow(a, ix, loc, now))
	}
	clearedKinds := make([]statusLink, 0, len(alertKinds)+1)
	clearedKinds = append(clearedKinds, statusLink{Label: "All", URL: clearedAlertsURLWithBase(query, "", routeID, q, 1), Current: kind == ""})
	for _, k := range alertKinds {
		clearedKinds = append(clearedKinds, statusLink{Label: k.title, URL: clearedAlertsURLWithBase(query, k.kind, routeID, q, 1), Current: kind == k.kind})
	}
	clearSearchURL := strings.TrimSuffix(clearedAlertsURLWithBase(query, kind, routeID, "", 1), "#cleared")

	whStatus, whKind, whQ, whPage := readWebhookDeliveryFilter(query)
	whHasFilter := whStatus != "" || whKind != "" || whQ != ""
	whFilter := alerting.WebhookDeliveryFilter{
		Status:    whStatus,
		Kind:      whKind,
		TripQuery: whQ,
		Limit:     adminPageSize,
		Offset:    adminPageOffset(whPage),
	}

	var recentEntries []alerting.WebhookOutboxEntry
	var recentTotal, totalPages, failedCount, retryableCount int
	var deliveriesError, hasNext bool
	var cappedRedirect string
	if ui.alertWebhooks != nil {
		if count, err := ui.alertWebhooks.CountFailedAlertWebhooks(r.Context()); err != nil {
			slog.Error("alerts: count failed alert webhooks", "error", err)
		} else {
			failedCount = count
		}
		if failedCount > 0 {
			if retryable, err := ui.alertWebhooks.CountRetryableAlertWebhooks(r.Context()); err != nil {
				slog.Error("alerts: count retryable alert webhooks", "error", err)
			} else {
				retryableCount = retryable
			}
		}
		total, err := ui.alertWebhooks.CountRecentAlertWebhooks(r.Context(), whFilter)
		if err != nil {
			slog.Error("alerts: count recent alert webhooks", "error", err)
			deliveriesError = true
		} else {
			recentTotal = total
			if recentTotal < alerting.WebhookDeliveryCountCap {
				if recentTotal > 0 {
					totalPages = (recentTotal + adminPageSize - 1) / adminPageSize
				}
				if recentTotal == 0 {
					whPage = 1
				} else if whPage > totalPages {
					whPage = totalPages
				}
				whFilter.Offset = adminPageOffset(whPage)
				if recentTotal > 0 {
					entries, err := ui.alertWebhooks.ListRecentAlertWebhooks(r.Context(), whFilter)
					if err != nil {
						slog.Error("alerts: list recent alert webhooks", "error", err)
						deliveriesError = true
					} else {
						recentEntries = entries
						hasNext = whPage < totalPages
					}
				}
			} else {
				fetchPage := func(p int) ([]alerting.WebhookOutboxEntry, bool, error) {
					f := whFilter
					f.Limit = adminPageSize + 1
					f.Offset = adminPageOffset(p)
					entries, err := ui.alertWebhooks.ListRecentAlertWebhooks(r.Context(), f)
					if err != nil {
						return nil, false, err
					}
					more := len(entries) > adminPageSize
					if more {
						entries = entries[:adminPageSize]
					}
					return entries, more, nil
				}
				pageHasRows := func(p int) (bool, error) {
					f := whFilter
					f.Limit = 1
					f.Offset = adminPageOffset(p)
					rows, err := ui.alertWebhooks.ListRecentAlertWebhooks(r.Context(), f)
					if err != nil {
						return false, err
					}
					return len(rows) > 0, nil
				}
				entries, more, err := fetchPage(whPage)
				if err != nil {
					slog.Error("alerts: list recent alert webhooks", "error", err)
					deliveriesError = true
				} else if len(entries) == 0 && whPage > 1 {
					lo, hi := 1, whPage-1
					lastNonempty := 1
					var probeErr error
					for lo <= hi {
						mid := lo + (hi-lo)/2
						ok, err := pageHasRows(mid)
						if err != nil {
							probeErr = err
							break
						}
						if ok {
							lastNonempty = mid
							lo = mid + 1
						} else {
							hi = mid - 1
						}
					}
					if probeErr != nil {
						slog.Error("alerts: probe recent alert webhook page", "error", probeErr)
						deliveriesError = true
					} else {
						whPage = lastNonempty
						cappedRedirect = webhookDeliveriesURL(query, whStatus, whKind, whQ, whPage)
					}
				} else {
					recentEntries = entries
					hasNext = more
				}
			}
		}
	}

	if cappedRedirect != "" {
		http.Redirect(w, r, cappedRedirect, http.StatusFound)
		return
	}

	webhookStatus := ui.alerts.WebhookStatus()
	webhook := newWebhookView(webhookStatus, recentEntries, failedCount, loc, now)
	returnParams := readAlertsReturnParams(query)
	if whPage > 1 {
		returnParams.Set("wh_page", strconv.Itoa(whPage))
	} else {
		returnParams.Del("wh_page")
	}
	for i := range webhook.Deliveries {
		webhook.Deliveries[i].DetailsURL = webhookDeliveryDetailURL(webhook.Deliveries[i].ID, returnParams)
	}
	webhook.AnyRetryable = retryableCount > 0
	webhook.DeliveriesError = deliveriesError
	webhook.Status = whStatus
	webhook.Kind = whKind
	webhook.Query = whQ
	webhook.HasFilter = whHasFilter
	webhook.Page = whPage
	webhook.Total = recentTotal
	webhook.TotalCapped = recentTotal >= alerting.WebhookDeliveryCountCap
	if webhook.TotalCapped {
		webhook.TotalLabel = strconv.Itoa(alerting.WebhookDeliveryCountCap - 1)
	} else {
		webhook.TotalLabel = strconv.Itoa(recentTotal)
	}
	webhook.TotalPages = totalPages
	webhook.ShowDeliveries = recentTotal > 0 || len(recentEntries) > 0 || whHasFilter || retryableCount > 0 || deliveriesError
	webhook.StatusLinks = []statusLink{
		{Label: "All", URL: webhookDeliveriesURL(query, "", whKind, whQ, 1), Current: whStatus == ""},
		{Label: "Delivered", URL: webhookDeliveriesURL(query, "delivered", whKind, whQ, 1), Current: whStatus == "delivered"},
		{Label: "Failed", URL: webhookDeliveriesURL(query, "failed", whKind, whQ, 1), Current: whStatus == "failed"},
		{Label: "Pending", URL: webhookDeliveriesURL(query, "pending", whKind, whQ, 1), Current: whStatus == "pending"},
	}
	webhook.KindLinks = make([]statusLink, 0, len(alertKinds)+1)
	webhook.KindLinks = append(webhook.KindLinks, statusLink{Label: "All", URL: webhookDeliveriesURL(query, whStatus, "", whQ, 1), Current: whKind == ""})
	for _, k := range alertKinds {
		webhook.KindLinks = append(webhook.KindLinks, statusLink{Label: k.title, URL: webhookDeliveriesURL(query, whStatus, k.kind, whQ, 1), Current: whKind == k.kind})
	}
	webhook.ClearSearchURL = webhookDeliveriesURL(query, whStatus, whKind, "", 1)
	if !deliveriesError {
		if whPage > 1 {
			webhook.PrevURL = webhookDeliveriesURL(query, whStatus, whKind, whQ, whPage-1)
		}
		if hasNext {
			webhook.NextURL = webhookDeliveriesURL(query, whStatus, whKind, whQ, whPage+1)
		}
	}

	ui.renderAdminWithAlerts(w, r, status, "alerts.html", reloadData(r, alertsPageRefresh, map[string]interface{}{
		"Title":            "Alerts",
		"Page":             "alerts",
		"Headline":         alertsHeadline(len(alerts)),
		"Q":                q,
		"Error":            problem,
		"ClearSearchURL":   clearSearchURL,
		"Alerts":           rows,
		"Kinds":            kinds,
		"Cleared":          clearedRows,
		"ClearedKind":      kind,
		"ClearedKinds":     clearedKinds,
		"ClearedRouteID":   routeID,
		"ClearedExportURL": (&url.URL{Path: "/admin/alerts/cleared.csv", RawQuery: clearedAlertsParams(kind, routeID, q).Encode()}).String(),
		"ClearedRoute":     routeBadge(ix, routeID),
		"AllRoutesURL":     clearedAlertsURLWithBase(query, kind, "", q, 1),
		"Timezone":         loc.String(),
		"Shown":            newPagerCount(len(clearedRows), "cleared alert", "cleared alerts"),
		"PageNum":          page,
		"HasMore":          hasMore,
		"PrevURL":          clearedAlertsURLWithBase(query, kind, routeID, q, page-1),
		"NextURL":          clearedAlertsURLWithBase(query, kind, routeID, q, page+1),
		"QuietAfter":       humanizeDuration(ui.alerts.Settings().QuietAfter),
		"StoppedAfter":     humanizeDuration(ui.alerts.Settings().StoppedAfter),
		"StoppedRadius":    fmt.Sprintf("%.0f m", alerting.StoppedRadius),
		"OffRouteDistance": fmt.Sprintf("%.0f m", ui.alerts.Settings().OffRouteDistance),
		"OffRouteAfter":    humanizeDuration(ui.alerts.Settings().OffRouteAfter),
		"NotStartedAfter":  humanizeDuration(ui.alerts.Settings().NotStartedAfter),
		"BunchedAfter":     humanizeDuration(ui.alerts.Settings().BunchedAfter),
		"Webhook":          webhook,
	}), alerts)
}
