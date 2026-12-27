package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/notices"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// ErrNoticeNotFound is returned when no rider_notices row has the id.
var ErrNoticeNotFound = errors.New("notice not found")

// ErrNoticeEnded is returned for a change to a notice that has ended, by
// hand or because its end has passed. An ended notice is kept as it was.
var ErrNoticeEnded = errors.New("notice has ended")

// NoticeReader reads stored notices. The ones that have not ended are also on
// the board (notices.Board), which the feed and the open list read instead.
type NoticeReader interface {
	GetNotice(ctx context.Context, id int64) (*notices.Notice, error)
	ListEndedNotices(ctx context.Context, now time.Time, limit, offset int) ([]notices.Notice, error)
}

// EndedNoticeSearcher searches the archive from the admin notice page.
type EndedNoticeSearcher interface {
	SearchEndedNotices(ctx context.Context, now time.Time, search string, limit, offset int) ([]notices.Notice, error)
}

var (
	_ NoticeReader        = (*Store)(nil)
	_ EndedNoticeSearcher = (*Store)(nil)
	_ notices.Writer      = (*Store)(nil)
)

// CreateNotice stores a new notice. d is a draft notices.Validate returned.
func (s *Store) CreateNotice(ctx context.Context, d notices.Draft) (*notices.Notice, error) {
	translations, err := encodeNoticeTranslations(d.Translations)
	if err != nil {
		return nil, err
	}
	var notice notices.Notice
	err = s.inTx(ctx, func(q *db.Queries) error {
		row, err := q.CreateRiderNotice(ctx, db.CreateRiderNoticeParams{
			Effect: d.Effect, Cause: d.Cause, Header: d.Header, Description: d.Description, Url: d.URL,
			StartsAt: timestamptz(&d.StartsAt), EndsAt: timestamptz(d.EndsAt),
			Language: d.Language, Translations: translations,
		})
		if err != nil {
			return fmt.Errorf("create notice: %w", err)
		}
		if err := addNoticeTargets(ctx, q, row.ID, d.Targets); err != nil {
			return err
		}
		notice, err = toNotice(row, d.Targets)
		if err != nil {
			return err
		}
		return recordAudit(ctx, q, audit.AuditChange{
			ObjectType: audit.AuditNotice, ObjectID: strconv.FormatInt(row.ID, 10), Action: audit.AuditCreate,
			After: noticeAudit(notice),
		})
	})
	if err != nil {
		return nil, err
	}
	return &notice, nil
}

// UpdateNotice replaces the fields and targets of a notice that has not
// ended at now. d is a draft notices.Validate returned.
func (s *Store) UpdateNotice(ctx context.Context, id int64, d notices.Draft, now time.Time) (*notices.Notice, error) {
	translations, err := encodeNoticeTranslations(d.Translations)
	if err != nil {
		return nil, err
	}
	var notice notices.Notice
	err = s.inTx(ctx, func(q *db.Queries) error {
		old, err := lockOpenNotice(ctx, q, id, now)
		if err != nil {
			return err
		}
		row, err := q.UpdateRiderNotice(ctx, db.UpdateRiderNoticeParams{
			ID: id, Effect: d.Effect, Cause: d.Cause, Header: d.Header, Description: d.Description, Url: d.URL,
			StartsAt: timestamptz(&d.StartsAt), EndsAt: timestamptz(d.EndsAt),
			Language: d.Language, Translations: translations,
		})
		if err != nil {
			return fmt.Errorf("update notice: %w", err)
		}
		if err := q.DeleteRiderNoticeTargets(ctx, id); err != nil {
			return fmt.Errorf("update notice: clear targets: %w", err)
		}
		if err := addNoticeTargets(ctx, q, id, d.Targets); err != nil {
			return err
		}
		notice, err = toNotice(row, d.Targets)
		if err != nil {
			return err
		}
		return recordAudit(ctx, q, audit.AuditChange{
			ObjectType: audit.AuditNotice, ObjectID: strconv.FormatInt(id, 10), Action: audit.AuditUpdate,
			Before: noticeAudit(old), After: noticeAudit(notice),
		})
	})
	if err != nil {
		return nil, err
	}
	return &notice, nil
}

// EndNotice ends, at now, a notice that has not ended. Its planned times are
// kept, for the record and for writing the next one from it.
func (s *Store) EndNotice(ctx context.Context, id int64, now time.Time) (*notices.Notice, error) {
	var notice notices.Notice
	err := s.inTx(ctx, func(q *db.Queries) error {
		old, err := lockOpenNotice(ctx, q, id, now)
		if err != nil {
			return err
		}
		row, err := q.EndRiderNotice(ctx, db.EndRiderNoticeParams{ID: id, EndedAt: timestamptz(&now)})
		if err != nil {
			return fmt.Errorf("end notice: %w", err)
		}
		notice, err = toNotice(row, old.Targets)
		if err != nil {
			return err
		}
		return recordAudit(ctx, q, audit.AuditChange{
			ObjectType: audit.AuditNotice, ObjectID: strconv.FormatInt(id, 10), Action: audit.AuditEnd,
			Before: noticeAudit(old), After: noticeAudit(notice),
		})
	})
	if err != nil {
		return nil, err
	}
	return &notice, nil
}

// ListOpenNotices returns the notices that have not ended at now, by start.
// They are what the board of notices in force is seeded with.
func (s *Store) ListOpenNotices(ctx context.Context, now time.Time) ([]notices.Notice, error) {
	rows, err := s.queries.ListOpenRiderNotices(ctx, timestamptz(&now))
	if err != nil {
		return nil, fmt.Errorf("list open notices: %w", err)
	}
	return withNoticeTargets(ctx, s.queries, rows)
}

// GetNotice returns the notice with the id, ended or not.
func (s *Store) GetNotice(ctx context.Context, id int64) (*notices.Notice, error) {
	row, err := s.queries.GetRiderNotice(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoticeNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get notice: %w", err)
	}
	found, err := withNoticeTargets(ctx, s.queries, []db.RiderNotice{row})
	if err != nil {
		return nil, err
	}
	return &found[0], nil
}

// ListEndedNotices returns up to limit of the notices that have ended at
// now, the latest to end first, skipping the first offset.
func (s *Store) ListEndedNotices(ctx context.Context, now time.Time, limit, offset int) ([]notices.Notice, error) {
	return s.SearchEndedNotices(ctx, now, "", limit, offset)
}

// SearchEndedNotices matches a literal, case-insensitive phrase in the header
// or description before applying the archive's pagination.
func (s *Store) SearchEndedNotices(ctx context.Context, now time.Time, search string, limit, offset int) ([]notices.Notice, error) {
	rows, err := s.queries.ListEndedRiderNotices(ctx, db.ListEndedRiderNoticesParams{
		Now: timestamptz(&now), Search: search, RowLimit: int32(limit), RowOffset: int32(offset),
	})
	if err != nil {
		return nil, fmt.Errorf("list ended notices: %w", err)
	}
	return withNoticeTargets(ctx, s.queries, rows)
}

// lockOpenNotice locks the notice for the transaction and returns it, or
// ErrNoticeNotFound, or ErrNoticeEnded when it has ended at now.
func lockOpenNotice(ctx context.Context, q *db.Queries, id int64, now time.Time) (notices.Notice, error) {
	row, err := q.GetRiderNoticeForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return notices.Notice{}, ErrNoticeNotFound
	}
	if err != nil {
		return notices.Notice{}, fmt.Errorf("lock notice: %w", err)
	}
	found, err := withNoticeTargets(ctx, q, []db.RiderNotice{row})
	if err != nil {
		return notices.Notice{}, err
	}
	if found[0].Over(now) {
		return notices.Notice{}, ErrNoticeEnded
	}
	return found[0], nil
}

func addNoticeTargets(ctx context.Context, q *db.Queries, id int64, targets []notices.Target) error {
	for i, t := range targets {
		err := q.AddRiderNoticeTarget(ctx, db.AddRiderNoticeTargetParams{
			NoticeID: id, Position: int32(i), RouteID: t.RouteID, StopID: t.StopID,
		})
		if err != nil {
			return fmt.Errorf("add notice target: %w", err)
		}
	}
	return nil
}

// withNoticeTargets maps rows to notices, each with its targets in the order
// they were chosen.
func withNoticeTargets(ctx context.Context, q *db.Queries, rows []db.RiderNotice) ([]notices.Notice, error) {
	out := make([]notices.Notice, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	targetRows, err := q.ListRiderNoticeTargets(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list notice targets: %w", err)
	}
	targets := make(map[int64][]notices.Target, len(rows))
	for _, t := range targetRows {
		targets[t.NoticeID] = append(targets[t.NoticeID], notices.Target{RouteID: t.RouteID, StopID: t.StopID})
	}
	for _, row := range rows {
		notice, err := toNotice(row, targets[row.ID])
		if err != nil {
			return nil, err
		}
		out = append(out, notice)
	}
	return out, nil
}

// toNotice maps a row and its targets to a notice, its times in UTC.
// starts_at, created_at and updated_at are NOT NULL; ends_at and ended_at stay
// nil when the row has none.
func toNotice(row db.RiderNotice, targets []notices.Target) (notices.Notice, error) {
	var translations []notices.Translation
	if err := json.Unmarshal(row.Translations, &translations); err != nil {
		return notices.Notice{}, fmt.Errorf("decode translations of notice %d: %w", row.ID, err)
	}
	if len(translations) == 0 {
		translations = nil
	}
	return notices.Notice{
		ID: row.ID,
		Draft: notices.Draft{
			Effect: row.Effect, Cause: row.Cause, Header: row.Header, Description: row.Description, URL: row.Url,
			Language: row.Language, Translations: translations,
			StartsAt: row.StartsAt.Time.UTC(), EndsAt: timePtr(row.EndsAt),
			Targets: append(make([]notices.Target, 0, len(targets)), targets...),
		},
		CreatedAt: row.CreatedAt.Time.UTC(),
		UpdatedAt: row.UpdatedAt.Time.UTC(),
		EndedAt:   timePtr(row.EndedAt),
	}, nil
}

func encodeNoticeTranslations(translations []notices.Translation) ([]byte, error) {
	if len(translations) == 0 {
		return []byte("[]"), nil
	}
	raw, err := json.Marshal(translations)
	if err != nil {
		return nil, fmt.Errorf("encode notice translations: %w", err)
	}
	return raw, nil
}

func timestamptz(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	at := t.Time.UTC()
	return &at
}

// noticeAudit is the fields of n the audit log keeps, its times in UTC.
func noticeAudit(n notices.Notice) audit.NoticeAudit {
	stamp := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	covers := make([]string, len(n.Targets))
	for i, t := range n.Targets {
		switch {
		case t.Network():
			covers[i] = "network"
		case t.StopID == "":
			covers[i] = "route " + t.RouteID
		case t.RouteID == "":
			covers[i] = "stop " + t.StopID
		default:
			covers[i] = "route " + t.RouteID + " at stop " + t.StopID
		}
	}
	translated := make([]string, 0, len(n.Translations))
	for _, translation := range n.Translations {
		translated = append(translated, translation.Language+"\n"+translation.Header+"\n"+translation.Description)
	}
	return audit.NoticeAudit{
		Header: n.Header, Effect: n.Effect, Cause: n.Cause, Description: n.Description, URL: n.URL,
		Language: n.Language, Translations: strings.Join(translated, "\n\n"),
		Covers: strings.Join(covers, ", "), StartsAt: stamp(&n.StartsAt), EndsAt: stamp(n.EndsAt), EndedAt: stamp(n.EndedAt),
	}
}
