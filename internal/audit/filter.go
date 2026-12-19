package audit

import (
	"net/url"
	"strconv"
)

// AuditObjectTypes are the kinds of object the Audit log page filters by, in
// the order its chips show them, with each chip's label and the noun the
// headline names one of them by, which for a session is its account.
var AuditObjectTypes = []struct{ Kind, Label, noun string }{
	{AuditVehicle, "Vehicles", "vehicle"},
	{AuditUser, "Accounts", "account"},
	{AuditTrip, "Trips", "trip"},
	{AuditAPIKey, "API keys", "API key"},
	{AuditSession, "Sign-ins", "account"},
	{AuditNotice, "Rider notices", "rider notice"},
	{AuditAlertWebhook, "Webhooks", "alert webhook"},
}

// AuditTypeNoun is kind in words, and false when there is no such kind.
func AuditTypeNoun(kind string) (string, bool) {
	for _, t := range AuditObjectTypes {
		if t.Kind == kind {
			return t.noun, true
		}
	}
	return "", false
}

// ParseAuditFilter reads the audit log's filter from a query, the Audit log
// page's and GET /api/v1/admin/audit's alike: ?type= one kind of object, with
// ?id= one object of it, and ?actor= one account's user id. It returns a
// message for the 400 when the query names no such filter.
func ParseAuditFilter(q url.Values) (AuditFilter, string) {
	f := AuditFilter{ObjectType: q.Get("type"), ObjectID: q.Get("id")}
	if _, ok := AuditTypeNoun(f.ObjectType); f.ObjectType != "" && !ok {
		return AuditFilter{}, "type must be vehicle, user, trip, api_key, session, notice or alert_webhook"
	}
	if f.ObjectID != "" && f.ObjectType == "" {
		return AuditFilter{}, "id needs a type"
	}
	if raw := q.Get("actor"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			return AuditFilter{}, "actor must be a user id"
		}
		f.ActorID = &id
	}
	return f, ""
}
