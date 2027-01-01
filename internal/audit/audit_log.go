package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
)

// The kinds of object the audit log records, as its object_type column names
// them. A session is named by its account: its object_id is the users.id.
const (
	AuditVehicle      = "vehicle"
	AuditUser         = "user"
	AuditTrip         = "trip"
	AuditAPIKey       = "api_key"
	AuditSession      = "session"
	AuditNotice       = "notice"
	AuditAlertWebhook = "alert_webhook"
)

// What the audit log records, as its action column names it: the changes to
// an object, and the sign-ins, failed sign-ins and sign-outs of an account
// that may use the admin UI.
const (
	AuditCreate     = "create"
	AuditUpdate     = "update"
	AuditActivate   = "activate"
	AuditDeactivate = "deactivate"
	AuditDelete     = "delete"
	AuditPassword   = "set_password"
	AuditAssign     = "assign_vehicle"
	AuditUnassign   = "unassign_vehicle"
	AuditEnd        = "end"
	AuditSignIn     = "sign_in"
	AuditSignOut    = "sign_out"
	AuditSignInFail = "sign_in_failed"
	AuditRetry      = "retry"
	AuditRetryAll   = "retry_all"
	AuditTest       = "test"
)

// The ways an account signs in and out, as a session row's via names them:
// the admin UI's form, or POST /api/v1/auth/login and /logout, which the
// driver apps use too.
const (
	AuditViaAdmin = "admin"
	AuditViaAPI   = "api"
)

// The fields of each kind of object the audit log keeps before and after a
// change. They are the small ones an admin edits, never a password or a key.

type VehicleAudit struct {
	Label     string `json:"label"`
	AgencyTag string `json:"agency_tag"`
	Active    bool   `json:"active"`
}

type UserAudit struct {
	Name   string `json:"name"`
	Email  string `json:"email"`
	Role   string `json:"role"`
	Active bool   `json:"active"`
}

type ApiKeyAudit struct {
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

type TripAudit struct {
	Status string `json:"status"`
}

// AssignmentAudit is a vehicle assigned to the user the row is about.
type AssignmentAudit struct {
	VehicleID string `json:"vehicle_id"`
}

// SessionAudit is which way an account signed in or out, the one field the
// log keeps of it: never a password, a token or its id.
type SessionAudit struct {
	Via string `json:"via"`
}

// WebhookTestAudit records only the outcome of a manual test webhook post:
// never the URL, secret, or body.
type WebhookTestAudit struct {
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

// NoticeAudit is a rider notice: every field an admin sets, so no edit goes
// unrecorded, with what it covers as one line and its times as RFC 3339
// text. A notice with no link, no end, or not ended by hand leaves that
// field out.
type NoticeAudit struct {
	Header      string `json:"header"`
	Effect      string `json:"effect"`
	Cause       string `json:"cause"`
	Description string `json:"description"`
	URL         string `json:"url,omitempty"`
	Covers      string `json:"covers"`
	StartsAt    string `json:"starts_at"`
	EndsAt      string `json:"ends_at,omitempty"`
	EndedAt     string `json:"ended_at,omitempty"`

	Language     string `json:"language,omitempty"`
	Translations string `json:"translations,omitempty"`
}

// AuditActor is who a row is recorded against: the signed-in admin, or the
// account signing in or out, and the address their request came from. UserID
// is 0, and Email "", for a failed sign-in: no one knows who was at it.
type AuditActor struct {
	UserID int64
	Email  string
	IP     string
	// Via is the way an account is signing in or out, and "" for an admin
	// making a change.
	Via string
}

type contextKey string

// AuditActorKey is the context key the actor of a change is kept under.
const AuditActorKey contextKey = "audit_actor"

// WithAuditActor returns r with the admin its claims name as the actor of
// every change it makes. The admin middleware (auth.RequireAdmin, and
// requireAdminPage in internal/app) calls it, so every admin route has one,
// and the store reads it inside the transaction that makes the change. The
// address is read as the login rate limiter reads it.
func WithAuditActor(r *http.Request, claims jwt.MapClaims, trustProxy bool) (*http.Request, error) {
	sub, _ := claims["sub"].(string)
	id, err := strconv.ParseInt(sub, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("token subject %q is not a user id", sub)
	}
	email, _ := claims["email"].(string)
	actor := AuditActor{UserID: id, Email: email, IP: httpx.ClientIP(r, trustProxy)}
	return r.WithContext(context.WithValue(r.Context(), AuditActorKey, actor)), nil
}

// WithSessionActor returns r's context for signing user in or out through
// via, with user as the actor the store records it against. A role that may
// not use the admin UI gets the context as it was, so a driver's sign-ins and
// sign-outs are not recorded: their trips say when they drove.
func WithSessionActor(r *http.Request, user *model.User, via string, trustProxy bool) context.Context {
	if !model.AdminUIRole(user.Role) {
		return r.Context()
	}
	actor := AuditActor{UserID: user.ID, Email: user.Email, IP: httpx.ClientIP(r, trustProxy), Via: via}
	return context.WithValue(r.Context(), AuditActorKey, actor)
}

// SessionUser is the account signing out, as the claims of the session it
// ends name it.
func SessionUser(id int64, claims jwt.MapClaims) *model.User {
	email, _ := claims["email"].(string)
	role, _ := claims["role"].(string)
	return &model.User{ID: id, Email: email, Role: role}
}

// SessionActor is the account signing in or out that WithSessionActor put on
// ctx, and false for a context with none.
func SessionActor(ctx context.Context) (AuditActor, bool) {
	actor, ok := ctx.Value(AuditActorKey).(AuditActor)
	return actor, ok && actor.Via != ""
}

// AuditChange is one change to one object, as the audit log records it.
type AuditChange struct {
	ObjectType string
	ObjectID   string
	Action     string
	// Before and After are the object's fields as they were and as they
	// became: nil before a create, after a delete, and for a change that has
	// no field to show, such as a new password.
	Before, After any
}

// SignInRecorder signs an account in to the admin UI, which stores nothing but
// the row that records it: its session is only a cookie.
type SignInRecorder interface {
	RecordSignIn(ctx context.Context, user *model.User) (signedInAt time.Time, err error)
}

// AuditEntry is one row of the audit log.
type AuditEntry struct {
	ID int64
	At time.Time
	// ActorID is nil for a change the server made itself, and for a failed
	// sign-in, whose sender is unknown.
	ActorID    *int64
	ActorEmail string
	ActorIP    string
	ObjectType string
	ObjectID   string
	Action     string
	// Before and After are nil where the row has none.
	Before json.RawMessage
	After  json.RawMessage
	// AccountName is the name the account the row is about, or the session
	// it records, has now: "" for a row about something else, or about an
	// account since deleted.
	AccountName string
}

// AuditFilter narrows the audit log by object, actor, or an inclusive range
// of calendar dates. Timezone specifies the clock used for dates and defaults
// to UTC. Empty fields leave their filters unset.
type AuditFilter struct {
	ObjectType  string
	ObjectID    string
	ActorID     *int64
	FromDate    *time.Time
	ThroughDate *time.Time
	Timezone    string
	Limit       int
	Offset      int
}

// AuditLogLister reads the audit log, newest first.
type AuditLogLister interface {
	ListAuditEntries(ctx context.Context, f AuditFilter) ([]AuditEntry, error)
}

// AuditLogPruneStore is the store behavior needed by the audit log's
// retention pruner.
type AuditLogPruneStore interface {
	PruneAuditLog(ctx context.Context, cutoff time.Time) (int64, error)
}
