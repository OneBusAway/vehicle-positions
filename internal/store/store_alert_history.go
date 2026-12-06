package store

import (
	"context"
	"fmt"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5/pgtype"
)

// RaiseAlert opens a's row: the route and GTFS trip are the trip not started
// for a not-started alert, the trip running for the others.
func (s *Store) RaiseAlert(ctx context.Context, a alerting.AlertEntry) (int64, error) {
	gtfsTripID, routeID := a.Trip.GtfsTripID, a.Trip.RouteID
	if a.NextTrip != nil {
		gtfsTripID, routeID = a.NextTrip.GtfsTripID, a.NextTrip.RouteID
	}
	id, err := s.queries.RaiseAlert(ctx, db.RaiseAlertParams{
		Kind:       a.Kind,
		VehicleID:  a.Trip.VehicleID,
		TripID:     a.Trip.ID,
		GtfsTripID: gtfsTripID,
		RouteID:    routeID,
		RaisedAt:   pgtype.Timestamptz{Time: a.Since, Valid: true},
	})
	if err != nil {
		return 0, fmt.Errorf("raise alert: %w", err)
	}
	return id, nil
}

func (s *Store) ClearAlert(ctx context.Context, id int64, at time.Time) error {
	if err := s.queries.ClearAlert(ctx, db.ClearAlertParams{ID: id, ClearedAt: pgtype.Timestamptz{Time: at, Valid: true}}); err != nil {
		return fmt.Errorf("clear alert: %w", err)
	}
	return nil
}

func (s *Store) ClearAlertsLeftOpen(ctx context.Context, keep []int64, at time.Time) (int64, error) {
	n, err := s.queries.ClearAlertsLeftOpen(ctx, db.ClearAlertsLeftOpenParams{Keep: keep, ClearedAt: pgtype.Timestamptz{Time: at, Valid: true}})
	if err != nil {
		return 0, fmt.Errorf("clear alerts left open: %w", err)
	}
	return n, nil
}

func (s *Store) ListClearedAlerts(ctx context.Context, kind string, limit, offset int) ([]alerting.ClearedAlert, error) {
	var rows []db.ListClearedAlertsRow
	var err error
	if kind == "" {
		rows, err = s.queries.ListClearedAlerts(ctx, db.ListClearedAlertsParams{Limit: int32(limit), Offset: int32(offset)})
	} else {
		var ofKind []db.ListClearedAlertsOfKindRow
		ofKind, err = s.queries.ListClearedAlertsOfKind(ctx, db.ListClearedAlertsOfKindParams{Kind: kind, Limit: int32(limit), Offset: int32(offset)})
		for _, row := range ofKind {
			rows = append(rows, db.ListClearedAlertsRow(row))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("list cleared alerts: %w", err)
	}

	alerts := make([]alerting.ClearedAlert, 0, len(rows))
	for _, row := range rows {
		alerts = append(alerts, alerting.ClearedAlert{
			ID:           row.ID,
			Kind:         row.Kind,
			VehicleID:    row.VehicleID,
			VehicleLabel: row.VehicleLabel,
			TripID:       row.TripID,
			GtfsTripID:   row.GtfsTripID,
			RouteID:      row.RouteID,
			RaisedAt:     row.RaisedAt.Time,
			ClearedAt:    row.ClearedAt.Time,
		})
	}
	return alerts, nil
}

// PruneClearedAlerts deletes the alerts that cleared before cutoff and
// returns how many it deleted.
func (s *Store) PruneClearedAlerts(ctx context.Context, cutoff time.Time) (int64, error) {
	n, err := s.queries.DeleteClearedAlertsBefore(ctx, pgtype.Timestamptz{Time: cutoff, Valid: true})
	if err != nil {
		return 0, fmt.Errorf("prune cleared alerts: %w", err)
	}
	return n, nil
}
