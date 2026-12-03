package app

import (
	"context"
	"strconv"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
)

// failedSignIn is an account that could not be signed in to, the address that
// tried and the way in it tried. Repeats of one are counted together.
type failedSignIn struct {
	userID int64
	ip     string
	via    string
}

// RecordFailedSignIns records attempts failed sign-ins against the address
// they came from. Who was at it is unknown, so the row has no actor.
func (s *Store) RecordFailedSignIns(ctx context.Context, f failedSignIn, attempts int) error {
	ctx = context.WithValue(ctx, audit.AuditActorKey, audit.AuditActor{IP: f.ip})
	return recordAudit(ctx, s.queries, audit.AuditChange{
		ObjectType: audit.AuditSession, ObjectID: strconv.FormatInt(f.userID, 10), Action: audit.AuditSignInFail,
		After: audit.FailedSignInAudit{Via: f.via, Attempts: attempts},
	})
}
