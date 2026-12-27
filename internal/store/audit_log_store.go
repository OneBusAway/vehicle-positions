package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
)

// recordAudit writes c to the audit log through q, which must be the
// transaction that makes the change, so the two commit or roll back together.
// The actor is the one audit.WithAuditActor or audit.WithSessionActor put on ctx; a
// change made with none there was made by the server itself, at startup or by
// the reset-admin command. A change that left every field as it was is not
// recorded.
func recordAudit(ctx context.Context, q *db.Queries, c audit.AuditChange) error {
	before, err := auditJSON(c.Before)
	if err != nil {
		return err
	}
	after, err := auditJSON(c.After)
	if err != nil {
		return err
	}
	if before != nil && after != nil && bytes.Equal(before, after) {
		return nil
	}
	params := db.InsertAuditEntryParams{
		ObjectType: c.ObjectType,
		ObjectID:   c.ObjectID,
		Action:     c.Action,
		Before:     before,
		After:      after,
	}
	if actor, ok := ctx.Value(audit.AuditActorKey).(audit.AuditActor); ok {
		params.ActorID = pgtype.Int8{Int64: actor.UserID, Valid: actor.UserID != 0}
		params.ActorEmail = actor.Email
		params.ActorIp = actor.IP
	}
	if err := q.InsertAuditEntry(ctx, params); err != nil {
		return fmt.Errorf("record %s %s %s: %w", c.ObjectType, c.ObjectID, c.Action, err)
	}
	return nil
}

// inSessionTx runs fn, which signs an account out, in a transaction when there
// is a row to write with it, and as it is when there is none.
func (s *Store) inSessionTx(ctx context.Context, fn func(q *db.Queries) error) error {
	if _, ok := audit.SessionActor(ctx); !ok {
		return fn(s.queries)
	}
	return s.inTx(ctx, fn)
}

// recordSession records action, a sign-in or a sign-out, through q, which
// must be the transaction that makes or ends the session when it writes
// anything else. A context that names no account to record it against
// records nothing.
func recordSession(ctx context.Context, q *db.Queries, action string) error {
	actor, ok := audit.SessionActor(ctx)
	if !ok {
		return nil
	}
	return recordAudit(ctx, q, audit.AuditChange{
		ObjectType: audit.AuditSession, ObjectID: strconv.FormatInt(actor.UserID, 10), Action: action,
		After: audit.SessionAudit{Via: actor.Via},
	})
}

var _ audit.SignInRecorder = (*Store)(nil)

// RecordSignIn records user's sign-in, as the account audit.WithSessionActor put on
// ctx, and returns when it counts as done: see signIn.
func (s *Store) RecordSignIn(ctx context.Context, user *model.User) (signedInAt time.Time, err error) {
	return s.signIn(ctx, user, nil)
}

// auditJSON is fields as the audit log stores them, nil for none.
func auditJSON(fields any) ([]byte, error) {
	if fields == nil {
		return nil, nil
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("encode audit fields: %w", err)
	}
	return b, nil
}

var _ audit.AuditLogLister = (*Store)(nil)

// ListAuditEntries returns up to f.Limit rows of the audit log that f
// selects, newest first, skipping the first f.Offset.
func (s *Store) ListAuditEntries(ctx context.Context, f audit.AuditFilter) ([]audit.AuditEntry, error) {
	params := db.ListAuditEntriesParams{RowLimit: int32(f.Limit), RowOffset: int32(f.Offset)}
	params.Timezone = f.Timezone
	if params.Timezone == "" {
		params.Timezone = "UTC"
	}
	if f.FromDate != nil {
		params.FromDate = pgtype.Date{Time: *f.FromDate, Valid: true}
	}
	if f.ThroughDate != nil {
		params.ThroughDate = pgtype.Date{Time: *f.ThroughDate, Valid: true}
	}
	if f.ObjectType != "" {
		params.ObjectType = pgtype.Text{String: f.ObjectType, Valid: true}
	}
	if f.ObjectID != "" {
		params.ObjectID = pgtype.Text{String: f.ObjectID, Valid: true}
	}
	if f.ActorID != nil {
		params.ActorID = pgtype.Int8{Int64: *f.ActorID, Valid: true}
	}
	rows, err := s.queries.ListAuditEntries(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("list audit entries: %w", err)
	}
	entries := make([]audit.AuditEntry, 0, len(rows))
	for _, row := range rows {
		e := audit.AuditEntry{
			ID:          row.ID,
			At:          row.At.Time,
			ActorEmail:  row.ActorEmail,
			ActorIP:     row.ActorIp,
			ObjectType:  row.ObjectType,
			ObjectID:    row.ObjectID,
			Action:      row.Action,
			Before:      row.Before,
			After:       row.After,
			AccountName: row.AccountName,
		}
		if row.ActorID.Valid {
			id := row.ActorID.Int64
			e.ActorID = &id
		}
		entries = append(entries, e)
	}
	return entries, nil
}

var _ audit.AuditLogPruneStore = (*Store)(nil)

// PruneAuditLog deletes the rows of the audit log written before cutoff and
// returns the number removed.
func (s *Store) PruneAuditLog(ctx context.Context, cutoff time.Time) (int64, error) {
	rows, err := s.queries.DeleteAuditEntriesBefore(ctx, pgtype.Timestamptz{Time: cutoff, Valid: true})
	if err != nil {
		return 0, fmt.Errorf("prune audit log: %w", err)
	}
	return rows, nil
}
