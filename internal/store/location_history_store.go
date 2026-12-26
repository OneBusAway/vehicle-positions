package store

import (
	"context"
	"fmt"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
)

// LocationHistoryLister retrieves historical location points for a vehicle.
type LocationHistoryLister interface {
	GetLocationHistory(ctx context.Context, vehicleID string, from, to, beforeID int64, limit int) ([]model.LocationPoint, error)
}

// VehicleChecker checks whether a vehicle exists.
type VehicleChecker interface {
	VehicleExists(ctx context.Context, vehicleID string) (bool, error)
}

// GetLocationHistory returns location points for a vehicle within the given
// timestamp range, ordered by most recent first.
func (s *Store) GetLocationHistory(ctx context.Context, vehicleID string, from, to, beforeID int64, limit int) ([]model.LocationPoint, error) {
	rows, err := s.queries.GetLocationHistory(ctx, db.GetLocationHistoryParams{
		VehicleID:   vehicleID,
		WindowStart: from,
		WindowEnd:   to,
		BeforeID:    beforeID,
		PageSize:    int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("query location history: %w", err)
	}

	points := make([]model.LocationPoint, 0, len(rows))
	for _, row := range rows {
		p := model.LocationPoint{
			ID:         row.ID,
			Latitude:   row.Latitude,
			Longitude:  row.Longitude,
			Timestamp:  row.Timestamp,
			TripID:     row.TripID,
			ReceivedAt: row.ReceivedAt.Time,
		}
		p.Bearing = nullableFloat(row.Bearing)
		p.Speed = nullableFloat(row.Speed)
		p.Accuracy = nullableFloat(row.Accuracy)
		points = append(points, p)
	}

	return points, nil
}

// VehicleExists returns true if a vehicle with the given ID exists.
func (s *Store) VehicleExists(ctx context.Context, vehicleID string) (bool, error) {
	exists, err := s.queries.VehicleExists(ctx, vehicleID)
	if err != nil {
		return false, fmt.Errorf("check vehicle exists: %w", err)
	}
	return exists, nil
}
