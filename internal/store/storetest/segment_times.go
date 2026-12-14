package storetest

import (
	"context"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// ClearSegmentTimes empties segment_times now and again when the test ends,
// since the test database is shared.
func ClearSegmentTimes(t *testing.T, store *store.Store) {
	t.Helper()
	clear := func() {
		_, err := store.Pool().Exec(context.Background(), "DELETE FROM segment_times")
		require.NoError(t, err)
	}
	clear()
	t.Cleanup(clear)
}

// SegmentTime is a row of segment_times.
type SegmentTime struct {
	From, To           string
	DayType, Hour      int
	Runs               int
	MeanS, ScheduledS  float64
	VarianceRuns       int
	ResidualMeanS      float64
	ResidualVarianceS2 float64
}

// SegmentTimes is every row of segment_times, in key order.
func SegmentTimes(t *testing.T, store *store.Store) []SegmentTime {
	t.Helper()
	rows, err := store.Pool().Query(context.Background(),
		`SELECT from_stop_id, to_stop_id, day_type, hour, runs,
            mean_s, scheduled_s,
            COALESCE(variance_runs, 0),
            COALESCE(residual_mean_s, 0),
            COALESCE(residual_variance_s2, 0)
		FROM segment_times
		ORDER BY from_stop_id, to_stop_id, day_type, hour`)
	require.NoError(t, err)
	times, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SegmentTime])
	require.NoError(t, err)
	return times
}

// LearnedTrips is the ids of the trips marked as learned from, lowest first.
func LearnedTrips(t *testing.T, store *store.Store) []int64 {
	t.Helper()
	rows, err := store.Pool().Query(context.Background(),
		"SELECT id FROM trips WHERE arrivals_learned_at IS NOT NULL ORDER BY id")
	require.NoError(t, err)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	require.NoError(t, err)
	return ids
}
