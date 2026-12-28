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

// failedWebhookRow is one failed outbox post on the Alerts page.
type failedWebhookRow struct {
	ID         int64
	When       string
	What       string
	VehicleID  string
	Attempts   int
	Error      string
	AlertOver  bool
	Superseded bool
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
	// Failed is the recent failed outbox deliveries to display for inspection and retry.
	Failed []failedWebhookRow
	// AnyRetryable is whether Retry all has a post to send again, counting those
	// that Failed leaves out.
	AnyRetryable bool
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

// newWebhookView is the card for s, the webhook's state; nil s is the
// webhook unset. Times are on the clock loc, as of now.
func newWebhookView(s *alerting.AlertWebhookStatus, failed []alerting.WebhookOutboxEntry, failedCount int, loc *time.Location, now time.Time) webhookView {
	if s == nil && failedCount == 0 {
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
	for _, f := range failed {
		var p struct {
			Event        string `json:"event"`
			Kind         string `json:"kind"`
			VehicleID    string `json:"vehicle_id"`
			VehicleLabel string `json:"vehicle_label"`
		}
		_ = json.Unmarshal(f.Payload, &p)
		title, ok := alertKindTitle(p.Kind)
		if !ok {
			title = p.Kind
		}
		vehicle := cmp.Or(p.VehicleLabel, p.VehicleID)
		what := f.EventType
		if title != "" && vehicle != "" {
			what = fmt.Sprintf("%s for %s, %s", title, vehicle, p.Event)
		} else if title != "" {
			what = title
		}
		v.Failed = append(v.Failed, failedWebhookRow{
			ID:         f.ID,
			What:       what,
			VehicleID:  vehicle,
			Attempts:   f.Attempts,
			Error:      f.LastError,
			When:       at(f.CreatedAt),
			AlertOver:  f.AlertOver,
			Superseded: f.Superseded,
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
	v := clearedAlertsParams(kind, routeID, q)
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
	if err := httpx.ValidateListQuery(q); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return "", "", "", false
	}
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
	cleared, err := ui.clearedAlerts.ListClearedAlerts(r.Context(), kind, routeID, q, adminPageSize+1, adminPageOffset(page))
	if err != nil {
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
	clearedKinds = append(clearedKinds, statusLink{Label: "All", URL: clearedAlertsURL("", routeID, q, 1), Current: kind == ""})
	for _, k := range alertKinds {
		clearedKinds = append(clearedKinds, statusLink{Label: k.title, URL: clearedAlertsURL(k.kind, routeID, q, 1), Current: kind == k.kind})
	}
	clearSearchURL := strings.TrimSuffix(clearedAlertsURL(kind, routeID, "", 1), "#cleared")

	var failedEntries []alerting.WebhookOutboxEntry
	var failedCount, retryableCount int
	if ui.alertWebhooks != nil {
		count, err := ui.alertWebhooks.CountFailedAlertWebhooks(r.Context())
		if err != nil {
			slog.Error("alerts: count failed alert webhooks", "error", err)
		} else if count > 0 {
			entries, err := ui.alertWebhooks.ListFailedAlertWebhooks(r.Context(), 10, 0)
			if err != nil {
				slog.Error("alerts: list failed alert webhooks", "error", err)
			} else {
				failedCount = count
				failedEntries = entries
				retryable, err := ui.alertWebhooks.CountRetryableAlertWebhooks(r.Context())
				if err != nil {
					slog.Error("alerts: count retryable alert webhooks", "error", err)
				} else {
					retryableCount = retryable
				}
			}
		}
	}

	webhook := newWebhookView(ui.alerts.WebhookStatus(), failedEntries, failedCount, loc, now)
	webhook.AnyRetryable = retryableCount > 0

	ui.renderAdminWithAlerts(w, r, http.StatusOK, "alerts.html", reloadData(r, alertsPageRefresh, map[string]interface{}{
		"Title":            "Alerts",
		"Page":             "alerts",
		"Headline":         alertsHeadline(len(alerts)),
		"Q":                q,
		"ClearSearchURL":   clearSearchURL,
		"Alerts":           rows,
		"Kinds":            kinds,
		"Cleared":          clearedRows,
		"ClearedKind":      kind,
		"ClearedKinds":     clearedKinds,
		"ClearedRouteID":   routeID,
		"ClearedExportURL": (&url.URL{Path: "/admin/alerts/cleared.csv", RawQuery: clearedAlertsParams(kind, routeID, q).Encode()}).String(),
		"ClearedRoute":     routeBadge(ix, routeID),
		"AllRoutesURL":     clearedAlertsURL(kind, "", q, 1),
		"Timezone":         loc.String(),
		"Shown":            newPagerCount(len(clearedRows), "cleared alert", "cleared alerts"),
		"PageNum":          page,
		"HasMore":          hasMore,
		"PrevURL":          clearedAlertsURL(kind, routeID, q, page-1),
		"NextURL":          clearedAlertsURL(kind, routeID, q, page+1),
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
