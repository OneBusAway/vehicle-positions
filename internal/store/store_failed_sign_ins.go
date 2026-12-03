package store

import (
	"context"
	"strconv"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
)

// FailedSignIn is an account that could not be signed in to, the address that
// tried and the way in it tried. Repeats of one are counted together.
type FailedSignIn struct {
	UserID int64
	IP     string
	Via    string
}

// RecordFailedSignIns records attempts failed sign-ins against the address
// they came from. Who was at it is unknown, so the row has no actor.
func (s *Store) RecordFailedSignIns(ctx context.Context, f FailedSignIn, attempts int) error {
	ctx = context.WithValue(ctx, audit.AuditActorKey, audit.AuditActor{IP: f.IP})
	return recordAudit(ctx, s.queries, audit.AuditChange{
		ObjectType: audit.AuditSession, ObjectID: strconv.FormatInt(f.UserID, 10), Action: audit.AuditSignInFail,
		After: audit.FailedSignInAudit{Via: f.Via, Attempts: attempts},
	})
}
