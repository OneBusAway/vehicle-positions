package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
)

func TestLearnEndedTripsWithOutcomesResolvesForecasts(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	start := fx.dayAgo.Add(-3 * time.Hour)
	end := fx.dayAgo.Add(-2 * time.Hour)
	tripID := fx.ended("T1", start, end)

	predictedAt := start.Add(20 * time.Minute)
	forecasts := []arrivals.ForecastSample{
		{TripID: tripID, StopID: "ST2", StopSequence: 2, HorizonBucket: 0,
			ForecastedAt: start.Add(15 * time.Minute), PredictedArrivalAt: predictedAt, HorizonSeconds: 300},
		{TripID: tripID, StopID: "ST3", StopSequence: 3, HorizonBucket: 0,
			ForecastedAt: start.Add(25 * time.Minute), PredictedArrivalAt: start.Add(30 * time.Minute), HorizonSeconds: 300},
	}
	require.NoError(t, fx.store.SaveArrivalForecasts(ctx, forecasts))
	require.NoError(t, fx.store.SaveArrivalForecasts(ctx, forecasts), "duplicate capture is idempotent")

	actual := start.Add(21 * time.Minute)
	taken, err := fx.store.LearnEndedTripsWithOutcomes(ctx, fx.now, 10,
		func(arrivals.EndedTrip, []model.LocationPoint) arrivals.TripLearning {
			return arrivals.TripLearning{StopArrivals: []arrivals.StopArrival{{StopSequence: 2, At: actual}}}
		})
	require.NoError(t, err)
	require.Equal(t, 1, taken)

	var observedStatus, unobservedStatus string
	var observedAt pgtype.Timestamptz
	var unobservedAt pgtype.Timestamptz
	require.NoError(t, fx.store.Pool().QueryRow(ctx,
		`SELECT outcome_status, actual_arrival_at FROM arrival_forecasts WHERE trip_id = $1 AND stop_sequence = 2`, tripID,
	).Scan(&observedStatus, &observedAt))
	require.NoError(t, fx.store.Pool().QueryRow(ctx,
		`SELECT outcome_status, actual_arrival_at FROM arrival_forecasts WHERE trip_id = $1 AND stop_sequence = 3`, tripID,
	).Scan(&unobservedStatus, &unobservedAt))

	require.Equal(t, "observed", observedStatus)
	require.True(t, observedAt.Valid)
	require.WithinDuration(t, actual, observedAt.Time, time.Microsecond)
	require.Equal(t, "unobserved", unobservedStatus)
	require.False(t, unobservedAt.Valid)
}

func TestSaveArrivalForecastsKeepsEarliestForecast(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	start := fx.dayAgo.Add(-3 * time.Hour)
	tripID := fx.ended("T1", start, start.Add(time.Hour))

	earliest := arrivals.ForecastSample{
		TripID:             tripID,
		StopID:             "ST2",
		StopSequence:       2,
		HorizonBucket:      0,
		ForecastedAt:       start.Add(15 * time.Minute),
		PredictedArrivalAt: start.Add(25 * time.Minute),
		HorizonSeconds:     600,
	}

	later := earliest
	later.ForecastedAt = start.Add(20 * time.Minute)
	later.PredictedArrivalAt = start.Add(30 * time.Minute)

	// Insert the later forecast first.
	require.NoError(t, fx.store.SaveArrivalForecasts(ctx, []arrivals.ForecastSample{later}))

	// An earlier forecast must replace it.
	require.NoError(t, fx.store.SaveArrivalForecasts(ctx, []arrivals.ForecastSample{earliest}))

	// A subsequent later forecast must not replace the earliest one.
	require.NoError(t, fx.store.SaveArrivalForecasts(ctx, []arrivals.ForecastSample{later}))

	var forecastedAt, predictedAt pgtype.Timestamptz
	var status string

	require.NoError(t, fx.store.Pool().QueryRow(ctx, `
		SELECT forecasted_at, predicted_arrival_at, outcome_status
		FROM arrival_forecasts
		WHERE trip_id = $1 AND stop_sequence = 2 AND horizon_bucket = 0
	`, tripID).Scan(&forecastedAt, &predictedAt, &status))

	require.True(t, forecastedAt.Valid)
	require.True(t, predictedAt.Valid)
	require.WithinDuration(t, earliest.ForecastedAt, forecastedAt.Time, time.Microsecond)
	require.WithinDuration(t, earliest.PredictedArrivalAt, predictedAt.Time, time.Microsecond)
	require.Equal(t, "pending", status)
}

func TestSaveArrivalForecastsPreservesResolvedOutcome(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	start := fx.dayAgo.Add(-3 * time.Hour)
	tripID := fx.ended("T1", start, start.Add(time.Hour))

	original := arrivals.ForecastSample{
		TripID:             tripID,
		StopID:             "ST2",
		StopSequence:       2,
		HorizonBucket:      0,
		ForecastedAt:       start.Add(15 * time.Minute),
		PredictedArrivalAt: start.Add(25 * time.Minute),
		HorizonSeconds:     600,
	}

	require.NoError(t, fx.store.SaveArrivalForecasts(ctx, []arrivals.ForecastSample{original}))

	actual := start.Add(27 * time.Minute)

	_, err := fx.store.Pool().Exec(ctx, `
		UPDATE arrival_forecasts
		SET outcome_status = 'observed',
		    actual_arrival_at = $3,
		    outcome_checked_at = now()
		WHERE trip_id = $1 AND stop_sequence = $2
	`, tripID, original.StopSequence, actual)
	require.NoError(t, err)

	earlier := original
	earlier.ForecastedAt = start.Add(10 * time.Minute)
	earlier.PredictedArrivalAt = start.Add(20 * time.Minute)

	// Even an earlier forecast must not overwrite a resolved outcome.
	require.NoError(t, fx.store.SaveArrivalForecasts(ctx, []arrivals.ForecastSample{earlier}))

	var forecastedAt, actualAt pgtype.Timestamptz
	var status string

	require.NoError(t, fx.store.Pool().QueryRow(ctx, `
		SELECT forecasted_at, actual_arrival_at, outcome_status
		FROM arrival_forecasts
		WHERE trip_id = $1 AND stop_sequence = 2
	`, tripID).Scan(&forecastedAt, &actualAt, &status))

	require.Equal(t, "observed", status)
	require.True(t, actualAt.Valid)
	require.WithinDuration(t, actual, actualAt.Time, time.Microsecond)
	require.WithinDuration(t, original.ForecastedAt, forecastedAt.Time, time.Microsecond)
}

func TestSaveArrivalForecastsSkipsLearnedTrips(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()
	start := fx.dayAgo.Add(-3 * time.Hour)
	tripID := fx.ended("T1", start, start.Add(time.Hour))

	taken, err := fx.store.LearnEndedTripsWithOutcomes(
		ctx,
		fx.now,
		10,
		func(arrivals.EndedTrip, []model.LocationPoint) arrivals.TripLearning {
			return arrivals.TripLearning{}
		},
	)
	require.NoError(t, err)
	require.Equal(t, 1, taken)

	lateForecast := arrivals.ForecastSample{
		TripID:             tripID,
		StopID:             "ST2",
		StopSequence:       2,
		HorizonBucket:      0,
		ForecastedAt:       start.Add(15 * time.Minute),
		PredictedArrivalAt: start.Add(25 * time.Minute),
		HorizonSeconds:     600,
	}

	require.NoError(t, fx.store.SaveArrivalForecasts(ctx, []arrivals.ForecastSample{lateForecast}))

	var count int
	require.NoError(t, fx.store.Pool().QueryRow(ctx, `
		SELECT count(*)
		FROM arrival_forecasts
		WHERE trip_id = $1
	`, tripID).Scan(&count))

	require.Zero(t, count)
}

func TestSaveArrivalForecastsWaitsForTripLearning(t *testing.T) {
	fx := newLearnFixture(t)
	ctx := context.Background()

	start := fx.dayAgo.Add(-3 * time.Hour)
	tripID := fx.ended("T1", start, start.Add(time.Hour))

	// Simulate the trip-learning transaction holding the trip row.
	tx, err := fx.store.Pool().Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(context.Background())

	var lockedID int64
	require.NoError(t, tx.QueryRow(ctx, `
		SELECT id FROM trips WHERE id = $1 FOR UPDATE
	`, tripID).Scan(&lockedID))
	require.Equal(t, tripID, lockedID)

	sample := arrivals.ForecastSample{
		TripID:             tripID,
		StopID:             "ST2",
		StopSequence:       2,
		HorizonBucket:      0,
		ForecastedAt:       start.Add(15 * time.Minute),
		PredictedArrivalAt: start.Add(25 * time.Minute),
		HorizonSeconds:     600,
	}

	// The saver must wait for the row lock, rather than inserting immediately.
	saveCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()

	err = fx.store.SaveArrivalForecasts(saveCtx, []arrivals.ForecastSample{sample})
	require.ErrorIs(t, err, context.DeadlineExceeded)

	// Simulate learning completing while holding that same lock.
	_, err = tx.Exec(ctx, `
		UPDATE trips
		SET arrivals_learned_at = now()
		WHERE id = $1
	`, tripID)
	require.NoError(t, err)

	require.NoError(t, tx.Commit(ctx))

	// Once learning has committed, the forecast must be ignored.
	require.NoError(t, fx.store.SaveArrivalForecasts(ctx, []arrivals.ForecastSample{sample}))

	var count int
	require.NoError(t, fx.store.Pool().QueryRow(ctx, `
		SELECT count(*) FROM arrival_forecasts WHERE trip_id = $1
	`, tripID).Scan(&count))

	require.Zero(t, count)
}
