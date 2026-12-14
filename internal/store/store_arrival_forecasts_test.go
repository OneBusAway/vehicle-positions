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
