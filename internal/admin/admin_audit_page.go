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

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
)

// auditActions are what each row is called on the page, by kind of object
// and action. A row whose pair is missing shows the action as stored.
var auditActions = map[string]map[string]string{
	audit.AuditVehicle: {
		audit.AuditCreate:     "Added vehicle",
		audit.AuditUpdate:     "Edited vehicle",
		audit.AuditActivate:   "Activated vehicle",
		audit.AuditDeactivate: "Deactivated vehicle",
	},
	audit.AuditUser: {
		audit.AuditCreate:     "Created account",
		audit.AuditUpdate:     "Edited account",
		audit.AuditPassword:   "Set a new password for",
		audit.AuditActivate:   "Activated account",
		audit.AuditDeactivate: "Deactivated account",
		audit.AuditDelete:     "Deleted account",
		audit.AuditAssign:     "Assigned a vehicle to",
		audit.AuditUnassign:   "Removed a vehicle from",
	},
	audit.AuditTrip: {
		audit.AuditEnd: "Ended trip",
	},
	audit.AuditAlertWebhook: {
		audit.AuditRetry:    "Retried alert webhook",
		audit.AuditRetryAll: "Retried",
		audit.AuditTest:     "Sent",
	},
	audit.AuditAPIKey: {
		audit.AuditCreate:     "Created API key",
		audit.AuditDeactivate: "Deactivated API key",
	},
	audit.AuditSession: {
		audit.AuditSignIn:     "Sign-in by",
		audit.AuditSignOut:    "Sign-out by",
		audit.AuditSignInFail: "Failed sign-in as",
	},
	audit.AuditNotice: {
		audit.AuditCreate: "Published rider notice",
		audit.AuditUpdate: "Edited rider notice",
		audit.AuditEnd:    "Ended rider notice",
	},
}

// auditFieldLabels are the stored fields the page shows, in the order it
// shows them, with each one's name in words.
var auditFieldLabels = []struct{ field, label string }{
	{"name", "Name"},
	{"label", "Label"},
	{"email", "Email"},
	{"role", "Role"},
	{"agency_tag", "Agency tag"},
	{"vehicle_id", "Vehicle"},
	{"status", "Status"},
	{"active", "Status"},
	{"via", "Through"},
	{"header", "Header"},
	{"effect", "Effect"},
	{"covers", "Covers"},
	{"starts_at", "From"},
	{"ends_at", "Until"},
	{"description", "Description"},
	{"language", "Main language"},
	{"translations", "Translations"},
	{"cause", "Cause"},
	{"url", "Link"},
	{"ended_at", "Ended"},
	{"error", "Error"},
}

// auditDetail is one field of a row: what it was and what it became. From
// is empty for a field set by a create or an assignment, To for one removed
// by a delete or an unassignment.
type auditDetail struct {
	Label string
	From  string
	To    string
}

// auditRow is one row on the Audit log page.
type auditRow struct {
	// When and Day are on the page's clock.
	When string
	Day  string
	// Who is the email of the admin, or of the account signing in or out,
	// "Server" for a change the server made itself, or "Unknown" for a failed
	// sign-in; WhoURL lists everything they did, "" for the last two.
	Who    string
	WhoURL string
	// IP is the address the request came from: "" for the server's own, and
	// on a viewer's page.
	IP string
	// What is the row in words, and Object the object it is about, with
	// ObjectURL listing that object's history, or that account's sign-ins.
	What      string
	Object    string
	ObjectURL string
	Details   []auditDetail
	// name is the object's name from the row's fields, "" when they have
	// none.
	name string
}

// auditPageURL is an /admin/audit link with the requested filters and page.
func auditPageURL(f audit.AuditFilter, page int) string {
	v := url.Values{}
	if f.ObjectType != "" {
		v.Set("type", f.ObjectType)
	}
	if f.ObjectID != "" {
		v.Set("id", f.ObjectID)
	}
	if f.ActorID != nil {
		v.Set("actor", strconv.FormatInt(*f.ActorID, 10))
	}
	if f.FromDate != nil {
		v.Set("from", f.FromDate.Format(time.DateOnly))
	}
	if f.ThroughDate != nil {
		v.Set("through", f.ThroughDate.Format(time.DateOnly))
	}
	if page > 1 {
		v.Set("page", strconv.Itoa(page))
	}
	if len(v) == 0 {
		return "/admin/audit"
	}
	return "/admin/audit?" + v.Encode()
}

// newAuditRow is e as the page shows it, on the clock loc, as of now.
func newAuditRow(e audit.AuditEntry, loc *time.Location, now time.Time) auditRow {
	before, after := auditFields(e.Before), auditFields(e.After)
	// A delete has only the fields from before it to name its object by.
	named := after
	if named == nil {
		named = before
	}
	row := auditRow{
		When:      e.At.In(loc).Format("15:04"),
		Day:       formatDay(e.At, loc, now),
		Who:       "Server",
		IP:        e.ActorIP,
		What:      cmp.Or(auditActions[e.ObjectType][e.Action], e.Action),
		Object:    e.ObjectID,
		ObjectURL: auditPageURL(audit.AuditFilter{ObjectType: e.ObjectType, ObjectID: e.ObjectID}, 1),
		Details:   auditDetails(before, after, loc),
		// A row with no name of its own, such as a new password's, names an
		// account by what it is called now.
		name: cmp.Or(auditObjectName(e.ObjectType, named), e.AccountName),
	}
	switch e.Action {
	case audit.AuditRetryAll:
		row.name = "all failed alert webhooks"
	case audit.AuditTest:
		row.name = "test alert webhook"
	}
	switch {
	case row.name != "":
		row.Object = row.name
	case e.ObjectType == audit.AuditUser || e.ObjectType == audit.AuditSession:
		// The words before it name the kind, but for an account they can
		// end in "for", "to", "from", "by" or "as".
		row.Object = "account " + e.ObjectID
	}
	switch {
	case e.ActorID != nil:
		row.Who = cmp.Or(e.ActorEmail, "account "+strconv.FormatInt(*e.ActorID, 10))
		row.WhoURL = auditPageURL(audit.AuditFilter{ActorID: e.ActorID}, 1)
	case e.Action == audit.AuditSignInFail:
		// The server's own rows have no actor either, but the server never
		// fails to sign in.
		row.Who = "Unknown"
		if n, _ := after["attempts"].(float64); n > 1 {
			row.What = fmt.Sprintf("%.0f failed sign-ins as", n)
		}
	}
	return row
}

// auditFields decodes a row's stored fields, nil for none.
func auditFields(raw json.RawMessage) map[string]any {
	if raw == nil {
		return nil
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		slog.Warn("audit log: unreadable fields", "error", err)
		return nil
	}
	return fields
}

// auditObjectName is the name fields give an object of kind: a vehicle's
// label, an account's or a key's name, or a rider notice's header. It is ""
// when they give none.
func auditObjectName(kind string, fields map[string]any) string {
	var name string
	switch kind {
	case audit.AuditVehicle:
		name, _ = fields["label"].(string)
	case audit.AuditUser, audit.AuditAPIKey:
		name, _ = fields["name"].(string)
	case audit.AuditNotice:
		name, _ = fields["header"].(string)
	}
	return name
}

// auditDetails lists a row's fields: every field a create or an assignment
// set, every field a delete or an unassignment removed, and the fields an
// edit changed. A time among them is shown on the clock loc.
func auditDetails(before, after map[string]any, loc *time.Location) []auditDetail {
	details := make([]auditDetail, 0)
	for _, f := range auditFieldLabels {
		from, hadBefore := auditValue(f.field, before, loc)
		to, hasAfter := auditValue(f.field, after, loc)
		switch {
		case !hadBefore && !hasAfter:
			continue
		case before != nil && after != nil && from == to:
			continue
		}
		details = append(details, auditDetail{Label: f.label, From: from, To: to})
	}
	return details
}

// auditValue is field's value in fields in words, and false when fields
// does not have it.
func auditValue(field string, fields map[string]any, loc *time.Location) (string, bool) {
	v, ok := fields[field]
	if !ok {
		return "", false
	}
	switch v := v.(type) {
	case bool:
		if v {
			return "Active", true
		}
		return "Deactivated", true
	case string:
		switch {
		case v == "":
			return "none", true
		case field == "role":
			return strings.ToUpper(v[:1]) + v[1:], true
		case field == "status" && v == "active":
			return "Running", true
		case field == "status" && v == "completed":
			return "Ended", true
		case field == "via" && v == audit.AuditViaAdmin:
			return "Admin site", true
		case field == "via" && v == audit.AuditViaAPI:
			return "API", true
		case field == "effect":
			return notices.Label(notices.Effects, v), true
		case field == "cause":
			return notices.Label(notices.Causes, v), true
		case field == "starts_at" || field == "ends_at" || field == "ended_at":
			if at, err := time.Parse(time.RFC3339, v); err == nil {
				return at.In(loc).Format("2 Jan 2006 15:04"), true
			}
		}
		return v, true
	}
	// The log stores only text and true or false.
	return "", false
}

// auditHeadline is the Audit log page's headline for the filter f, naming
// the object or account as the newest row shown does, when there is one.
func auditHeadline(f audit.AuditFilter, rows []auditRow) string {
	switch {
	case f.ObjectID != "":
		history := "History of "
		if f.ObjectType == audit.AuditSession {
			history = "Sign-ins for "
		}
		if len(rows) > 0 && rows[0].name != "" {
			return history + rows[0].name
		}
		noun, _ := audit.AuditTypeNoun(f.ObjectType)
		return history + noun + " " + f.ObjectID
	case f.ActorID != nil:
		who := "account " + strconv.FormatInt(*f.ActorID, 10)
		if len(rows) > 0 {
			who = rows[0].Who
		}
		return "What " + who + " did"
	case f.ObjectType == audit.AuditSession:
		return "Who signed in"
	}
	return "Who changed what"
}

// auditPage renders one page of the audit log, newest first, of every kind of
// object or of the one ?type= names, narrowed to one object by ?id= or to what
// one account did by ?actor=. The from and through dates use the page's clock.
// A filter that is refused is shown as it was typed, with its error, over an
// empty list.
func (ui *AdminUI) auditPage(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	from, through := query.Get("from"), query.Get("through")
	filter, problem := audit.ParseAuditFilter(query)
	page := adminPageNumber(query)
	loc := pageLocation(ui.reports.Index())
	hasDateFilter := filter.FromDate != nil || filter.ThroughDate != nil
	if hasDateFilter {
		filter.Timezone = loc.String()
	}

	filter.Limit, filter.Offset = adminPageSize+1, adminPageOffset(page)
	status := http.StatusOK
	var entries []audit.AuditEntry
	var err error
	if problem != "" {
		status = http.StatusBadRequest
	} else if entries, err = ui.auditLog.ListAuditEntries(r.Context(), filter); err != nil {
		slog.Error("audit: list audit entries", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	hasMore := len(entries) > adminPageSize
	if hasMore {
		entries = entries[:adminPageSize]
	}

	now := time.Now()
	// A viewer sees who each row is by but not the address they were at,
	// which says where an admin was. It is left out of the page, not just
	// hidden.
	viewer := auth.IsViewer(r)
	rows := make([]auditRow, 0, len(entries))
	for _, e := range entries {
		row := newAuditRow(e, loc, now)
		if viewer {
			row.IP = ""
		}
		rows = append(rows, row)
	}

	// A chip changes which object types are shown and keeps the date window.
	chipFilter := audit.AuditFilter{FromDate: filter.FromDate, ThroughDate: filter.ThroughDate}
	chips := make([]statusLink, 0, len(audit.AuditObjectTypes)+1)
	chips = append(chips, statusLink{Label: "All", URL: auditPageURL(chipFilter, 1), Current: filter.ObjectType == "" && filter.ActorID == nil})
	for _, t := range audit.AuditObjectTypes {
		chipFilter.ObjectType = t.Kind
		chips = append(chips, statusLink{
			Label:   t.Label,
			URL:     auditPageURL(chipFilter, 1),
			Current: filter.ObjectType == t.Kind && filter.ObjectID == "" && filter.ActorID == nil,
		})
	}
	clearDatesURL := ""
	if hasDateFilter {
		clearDates := filter
		clearDates.FromDate, clearDates.ThroughDate = nil, nil
		clearDatesURL = auditPageURL(clearDates, 1)
	}

	ui.renderAdmin(w, r, status, "audit.html", map[string]interface{}{
		"Title":         "Audit log",
		"Page":          "audit",
		"Headline":      auditHeadline(filter, rows),
		"Error":         problem,
		"DatesWrong":    problem != "" && (from != "" || through != ""),
		"Rows":          rows,
		"Chips":         chips,
		"Filter":        filter,
		"From":          from,
		"Through":       through,
		"Filtered":      filter.ObjectType != "" || filter.ActorID != nil || hasDateFilter,
		"ClearDatesURL": clearDatesURL,
		"Timezone":      loc.String(),
		"Shown":         newPagerCount(len(rows), "entry", "entries"),
		"PageNum":       page,
		"HasMore":       hasMore,
		"PrevURL":       auditPageURL(filter, page-1),
		"NextURL":       auditPageURL(filter, page+1),
	})
}
