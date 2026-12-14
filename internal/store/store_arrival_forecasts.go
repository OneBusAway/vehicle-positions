package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
)

var _ arrivals.ForecastSaver = (*Store)(nil)

// SaveArrivalForecasts retains the first forecast for each trip, stop and
// horizon bucket. The JSON recordset lets one location report write all of
// its samples in one database round trip.
func (s *Store) SaveArrivalForecasts(ctx context.Context, samples []arrivals.ForecastSample) error {
	if len(samples) == 0 {
		return nil
	}
	data, err := json.Marshal(samples)
	if err != nil {
		return fmt.Errorf("marshal arrival forecasts: %w", err)
	}
	if err := s.queries.SaveArrivalForecasts(ctx, data); err != nil {
		return fmt.Errorf("save arrival forecasts: %w", err)
	}
	return nil
}
