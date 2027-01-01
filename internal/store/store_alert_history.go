package store

import (
	"context"
	"fmt"
	"strings"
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

// ListClearedAlerts lists cleared alerts newest cleared first, optionally
// filtered by kind, by the exact routeID, and by a trimmed case-insensitive
// substring q across vehicle ID, vehicle label, trip ID, GTFS trip ID, and
// route ID. Route names are not stored on alert_history rows and are
// intentionally not searched.
func (s *Store) ListClearedAlerts(ctx context.Context, kind, routeID, q string, limit, offset int) ([]alerting.ClearedAlert, error) {
	q = strings.TrimSpace(q)

	query := `
		SELECT a.id, a.kind, a.vehicle_id, COALESCE(v.label, '')::TEXT AS vehicle_label, a.trip_id,
		       a.gtfs_trip_id, a.route_id, a.raised_at, a.cleared_at
		FROM alert_history a
		LEFT JOIN vehicles v ON v.id = a.vehicle_id`
	conds := []string{"a.cleared_at IS NOT NULL"}
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if kind != "" {
		conds = append(conds, "a.kind = "+arg(kind))
	}
	if routeID != "" {
		conds = append(conds, "a.route_id = "+arg(routeID))
	}
	if q != "" {
		p := arg(likeSubstringPattern(q))
		conds = append(conds, fmt.Sprintf("(a.vehicle_id ILIKE %s OR COALESCE(v.label, '') ILIKE %s OR a.trip_id::TEXT ILIKE %s OR a.gtfs_trip_id ILIKE %s OR a.route_id ILIKE %s)", p, p, p, p, p))
	}
	query += " WHERE " + strings.Join(conds, " AND ")
	query += " ORDER BY a.cleared_at DESC, a.id DESC LIMIT " + arg(int32(limit)) + " OFFSET " + arg(int32(offset))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list cleared alerts: %w", err)
	}
	defer rows.Close()

	alerts := make([]alerting.ClearedAlert, 0)
	for rows.Next() {
		var a alerting.ClearedAlert
		var raisedAt, clearedAt pgtype.Timestamptz
		if err := rows.Scan(&a.ID, &a.Kind, &a.VehicleID, &a.VehicleLabel, &a.TripID, &a.GtfsTripID, &a.RouteID, &raisedAt, &clearedAt); err != nil {
			return nil, fmt.Errorf("scan cleared alert: %w", err)
		}
		a.RaisedAt = raisedAt.Time
		a.ClearedAt = clearedAt.Time
		alerts = append(alerts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list cleared alerts: %w", err)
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
