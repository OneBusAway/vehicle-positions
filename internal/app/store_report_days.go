package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5/pgtype"
)

// serviceDayStore keeps the totals of the service days the Analytics page has
// added up, once they no longer change.
type serviceDayStore interface {
	ListServiceDays(ctx context.Context, first, last time.Time) ([]reporting.StoredServiceDay, error)
	SaveServiceDay(ctx context.Context, day reporting.StoredServiceDay) error
}

var _ serviceDayStore = (*Store)(nil)

// ListServiceDays returns the days kept from first to last, both included,
// oldest first.
func (s *Store) ListServiceDays(ctx context.Context, first, last time.Time) ([]reporting.StoredServiceDay, error) {
	rows, err := s.queries.ListServiceDayTotals(ctx, db.ListServiceDayTotalsParams{
		FirstDate: pgtype.Date{Time: first, Valid: true},
		LastDate:  pgtype.Date{Time: last, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("list service day totals: %w", err)
	}
	days := make([]reporting.StoredServiceDay, 0, len(rows))
	for _, row := range rows {
		day := reporting.StoredServiceDay{
			Date:        row.ServiceDate.Time,
			OnTimeEarly: time.Duration(row.OnTimeEarlyS) * time.Second,
			OnTimeLate:  time.Duration(row.OnTimeLateS) * time.Second,
		}
		// A row that does not decode, say one written before the totals
		// changed shape, is left out rather than failing every period that
		// covers it: the day is worked out again and its row replaced.
		if err := json.Unmarshal(row.Totals, &day.Totals); err != nil {
			slog.Warn("analytics: a kept service day does not decode, working it out again",
				"date", day.Date.Format(reporting.ReportDateLayout), "error", err)
			continue
		}
		day.Totals.Date = day.Date.Format(reporting.ReportDateLayout)
		days = append(days, day)
	}
	return days, nil
}

// SaveServiceDay keeps day, replacing a row already kept for its date.
func (s *Store) SaveServiceDay(ctx context.Context, day reporting.StoredServiceDay) error {
	totals, err := json.Marshal(day.Totals)
	if err != nil {
		return fmt.Errorf("encode service day totals: %w", err)
	}
	if err := s.queries.SaveServiceDayTotals(ctx, db.SaveServiceDayTotalsParams{
		ServiceDate:  pgtype.Date{Time: day.Date, Valid: true},
		OnTimeEarlyS: int32(day.OnTimeEarly / time.Second),
		OnTimeLateS:  int32(day.OnTimeLate / time.Second),
		Totals:       totals,
	}); err != nil {
		return fmt.Errorf("save service day totals: %w", err)
	}
	return nil
}

// PruneServiceDays deletes the days whose service date is before cutoff's.
func (s *Store) PruneServiceDays(ctx context.Context, cutoff time.Time) (int64, error) {
	y, m, d := cutoff.UTC().Date()
	n, err := s.queries.DeleteServiceDayTotalsBefore(ctx, pgtype.Date{Time: time.Date(y, m, d, 0, 0, 0, 0, time.UTC), Valid: true})
	if err != nil {
		return 0, fmt.Errorf("prune service day totals: %w", err)
	}
	return n, nil
}
