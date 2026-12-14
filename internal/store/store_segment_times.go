package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5/pgtype"
)

var _ arrivals.Store = (*Store)(nil)
var _ arrivals.OutcomeStore = (*Store)(nil)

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
	return s.learnEndedTrips(ctx, endedBefore, limit, func(trip arrivals.EndedTrip, trail []model.LocationPoint) arrivals.TripLearning {
		return arrivals.TripLearning{Stretches: stretches(trip, trail)}
	}, false)
}

// LearnEndedTripsWithOutcomes resolves forecast samples in the same transaction
// as segment learning and the trips' arrivals_learned_at marker.
func (s *Store) LearnEndedTripsWithOutcomes(ctx context.Context, endedBefore time.Time, limit int,
	learning func(trip arrivals.EndedTrip, trail []model.LocationPoint) arrivals.TripLearning) (int, error) {
	return s.learnEndedTrips(ctx, endedBefore, limit, learning, true)
}

func (s *Store) learnEndedTrips(ctx context.Context, endedBefore time.Time, limit int,
	learning func(trip arrivals.EndedTrip, trail []model.LocationPoint) arrivals.TripLearning, resolveOutcomes bool) (int, error) {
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
			result := learning(arrivals.EndedTrip{ID: trip.ID, GTFSTripID: trip.GtfsTripID}, trails[trip.ID])
			learned = append(learned, result.Stretches...)
			if resolveOutcomes {
				stopArrivals := result.StopArrivals
				if stopArrivals == nil {
					stopArrivals = []arrivals.StopArrival{}
				}

				actuals, err := json.Marshal(stopArrivals)
				if err != nil {
					return fmt.Errorf("marshal actual stop arrivals for trip %d: %w", trip.ID, err)
				}

				if err := q.MarkArrivalForecastsObserved(ctx, db.MarkArrivalForecastsObservedParams{
					TripID:  trip.ID,
					Actuals: actuals,
				}); err != nil {
					return fmt.Errorf("mark observed arrival forecasts for trip %d: %w", trip.ID, err)
				}

				if err := q.MarkPendingArrivalForecastsUnobserved(ctx, trip.ID); err != nil {
					return fmt.Errorf("mark unobserved arrival forecasts for trip %d: %w", trip.ID, err)
				}
			}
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
