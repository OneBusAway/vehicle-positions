package arrivals

import (
	"context"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// ForecastSample is one prediction retained for later comparison with the
// actual time a vehicle reached the stop. TripID is the internal trips.id.
type ForecastSample struct {
	TripID             int64     `json:"trip_id"`
	StopID             string    `json:"stop_id"`
	StopSequence       int32     `json:"stop_sequence"`
	HorizonBucket      int16     `json:"horizon_bucket"`
	ForecastedAt       time.Time `json:"forecasted_at"`
	PredictedArrivalAt time.Time `json:"predicted_arrival_at"`
	HorizonSeconds     int32     `json:"horizon_seconds"`
}

// ForecastSaver persists forecast samples. It is separate from Store so
// consumers that only learn segment times need not implement capture.
type ForecastSaver interface {
	SaveArrivalForecasts(ctx context.Context, samples []ForecastSample) error
}

// BuildForecastSamples converts the predictions made at at into one sample
// per stop and horizon bucket. The database's unique key makes retries and
// later reports in the same bucket idempotent.
func BuildForecastSamples(tripID int64, at time.Time, predictions []tracking.PredictedArrival) []ForecastSample {
	if tripID <= 0 || at.IsZero() || len(predictions) == 0 {
		return nil
	}

	type sampleKey struct {
		stopSequence int
		bucket       int16
	}
	seen := make(map[sampleKey]struct{}, len(predictions))
	samples := make([]ForecastSample, 0, len(predictions))
	for _, prediction := range predictions {
		if prediction.StopID == "" || prediction.Time.IsZero() {
			continue
		}
		horizon := prediction.Time.Sub(at)
		if horizon < time.Second {
			continue
		}
		bucket, ok := forecastHorizonBucket(horizon)
		if !ok {
			continue
		}
		key := sampleKey{stopSequence: prediction.StopSequence, bucket: bucket}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		samples = append(samples, ForecastSample{
			TripID:             tripID,
			StopID:             prediction.StopID,
			StopSequence:       int32(prediction.StopSequence),
			HorizonBucket:      bucket,
			ForecastedAt:       at,
			PredictedArrivalAt: prediction.Time,
			HorizonSeconds:     int32(horizon / time.Second),
		})
	}
	return samples
}

// forecastHorizonBucket follows the same boundaries as Replay's horizon bands:
// under 5m, 5-10m, 10-20m, 20-40m, and 40m or more.
func forecastHorizonBucket(horizon time.Duration) (int16, bool) {
	if horizon <= 0 {
		return 0, false
	}
	for bucket, upper := range horizonEnds {
		if horizon < upper {
			return int16(bucket), true
		}
	}
	return int16(len(horizonEnds)), true
}
