package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
)

var _ arrivals.ForecastSaver = (*Store)(nil)

// SaveArrivalForecasts retains the earliest forecast for each trip,
// stop and horizon bucket.
//
// Trip rows are locked in stable order so forecast capture serializes
// with trip learning. Once learning has completed, new forecasts are
// ignored.
func (s *Store) SaveArrivalForecasts(
	ctx context.Context,
	samples []arrivals.ForecastSample,
) error {
	if len(samples) == 0 {
		return nil
	}

	data, err := json.Marshal(samples)
	if err != nil {
		return fmt.Errorf("marshal arrival forecasts: %w", err)
	}

	tripIDs := make([]int64, 0, len(samples))
	for _, sample := range samples {
		tripIDs = append(tripIDs, sample.TripID)
	}

	slices.Sort(tripIDs)
	tripIDs = slices.Compact(tripIDs)

	if err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockTripsForArrivalForecasts(ctx, tripIDs); err != nil {
			return fmt.Errorf("lock trips for arrival forecasts: %w", err)
		}

		if err := q.SaveArrivalForecasts(ctx, data); err != nil {
			return fmt.Errorf("insert arrival forecasts: %w", err)
		}

		return nil
	}); err != nil {
		return fmt.Errorf("save arrival forecasts transaction: %w", err)
	}
	return nil
}
