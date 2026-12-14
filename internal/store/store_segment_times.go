package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5/pgtype"
)

var _ arrivals.Store = (*Store)(nil)

// SegmentTimes implements arrivals.Store.
func (s *Store) SegmentTimes(ctx context.Context, since time.Time) ([]arrivals.SegmentTime, error) {
	rows, err := s.queries.ListSegmentTimesSince(ctx, pgtype.Timestamptz{Time: since, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("list segment times: %w", err)
	}
	times := make([]arrivals.SegmentTime, 0, len(rows))
	for _, r := range rows {
		varianceRuns := 0
		if r.VarianceRuns.Valid {
			varianceRuns = int(r.VarianceRuns.Int32)
		}

		var residualMean time.Duration
		if r.ResidualMeanS.Valid {
			residualMean = time.Duration(
				r.ResidualMeanS.Float64 * float64(time.Second),
			)
		}

		var residualVariance float64
		if r.ResidualVarianceS2.Valid {
			residualVariance = r.ResidualVarianceS2.Float64
		}

		times = append(times, arrivals.SegmentTime{
			FromStopID:       r.FromStopID,
			ToStopID:         r.ToStopID,
			DayType:          arrivals.DayType(r.DayType),
			Hour:             int(r.Hour),
			Runs:             int(r.Runs),
			Took:             time.Duration(r.MeanS * float64(time.Second)),
			Scheduled:        time.Duration(r.ScheduledS * float64(time.Second)),
			VarianceRuns:     varianceRuns,
			ResidualMean:     residualMean,
			ResidualVariance: residualVariance,
			UpdatedAt:        r.UpdatedAt.Time,
		})
	}
	return times, nil
}

// LearnEndedTrips implements arrivals.Store. The trips it takes stay locked
// until it returns, and a trip another server holds is passed over, so two
// servers on one database never learn from the same trip.
func (s *Store) LearnEndedTrips(ctx context.Context, endedBefore time.Time, limit int,
	stretches func(trip arrivals.EndedTrip, trail []model.LocationPoint) []arrivals.Stretch) (int, error) {
	taken := 0
	err := s.inTx(ctx, func(q *db.Queries) error {
		trips, err := q.ClaimTripsToLearn(ctx, db.ClaimTripsToLearnParams{
			EndedBefore:         pgtype.Timestamptz{Time: endedBefore, Valid: true},
			UploadsClosedBefore: pgtype.Timestamptz{Time: endedBefore.Add(-model.MaxHistoryAge), Valid: true},
			EarlySeconds:        int64(arrivals.TrailEndEarly / time.Second),
			BatchSize:           int32(limit),
		})
		if err != nil {
			return fmt.Errorf("claim trips to learn: %w", err)
		}
		if len(trips) == 0 {
			return nil
		}
		ids := make([]int64, 0, len(trips))
		for _, trip := range trips {
			ids = append(ids, trip.ID)
		}
		trails, err := listTrails(ctx, q, ids)
		if err != nil {
			return err
		}
		var learned []arrivals.Stretch
		for _, trip := range trips {
			learned = append(learned, stretches(arrivals.EndedTrip{ID: trip.ID, GTFSTripID: trip.GtfsTripID}, trails[trip.ID])...)
		}
		// Rows are written in key order, so two servers adding to the same
		// rows lock them in the same order and neither waits on the other
		// for ever. The sort is stable: one row's drives stay oldest first.
		slices.SortStableFunc(learned, func(a, b arrivals.Stretch) int {
			return cmp.Or(cmp.Compare(a.FromStopID, b.FromStopID), cmp.Compare(a.ToStopID, b.ToStopID),
				cmp.Compare(a.DayType, b.DayType), cmp.Compare(a.Hour, b.Hour))
		})
		for _, st := range learned {
			if err := q.FoldSegmentTime(ctx, db.FoldSegmentTimeParams{
				FromStopID: st.FromStopID,
				ToStopID:   st.ToStopID,
				DayType:    int16(st.DayType),
				Hour:       int16(st.Hour),
				TookS:      st.Took.Seconds(),
				ScheduledS: st.Scheduled.Seconds(),
				MaxRuns:    arrivals.MaxRuns,
			}); err != nil {
				return fmt.Errorf("add a drive from %s to %s: %w", st.FromStopID, st.ToStopID, err)
			}
		}
		if err := q.MarkTripsLearned(ctx, ids); err != nil {
			return fmt.Errorf("mark trips learned: %w", err)
		}
		taken = len(trips)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return taken, nil
}
