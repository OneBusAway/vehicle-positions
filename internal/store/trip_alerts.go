package store

import (
	"context"
	"fmt"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5/pgtype"
)

// TripAlertLister reads recorded alerts for an individual driver trip.
type TripAlertLister interface {
	ListTripAlerts(ctx context.Context, tripID int64, startedAt, endedAt time.Time) ([]RaisedAlert, error)
}

func (s *Store) ListTripAlerts(ctx context.Context, tripID int64, startedAt, endedAt time.Time) ([]RaisedAlert, error) {
	rows, err := s.queries.ListTripAlerts(ctx, db.ListTripAlertsParams{
		TripID:    tripID,
		StartedAt: pgtype.Timestamptz{Time: startedAt, Valid: true},
		EndedAt:   pgtype.Timestamptz{Time: endedAt, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("list trip alerts: %w", err)
	}
	alerts := make([]RaisedAlert, 0, len(rows))
	for _, row := range rows {
		alert := RaisedAlert{Kind: row.Kind, RouteID: row.RouteID, RaisedAt: row.RaisedAt.Time}
		if row.ClearedAt.Valid {
			cleared := row.ClearedAt.Time
			alert.ClearedAt = &cleared
		}
		alerts = append(alerts, alert)
	}
	return alerts, nil
}
