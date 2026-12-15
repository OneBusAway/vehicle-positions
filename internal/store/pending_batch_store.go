package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5/pgtype"
)

// PendingRideBatch is a batch the API layer accepted but could not store,
// kept durable so a restart before the flush does not lose the rider's
// points. Records and Progress are the JSON the API layer marshalled: the
// store only decodes them during recovery, for RecordRecoveredRidePoints.
type PendingRideBatch struct {
	RideID     string
	RiderID    string
	Records    []byte
	Progress   []byte
	RetainedAt time.Time
}

// PendingRideBatcher retains and releases the durable copy of a pending
// batch, and recovers the ones a previous process left behind.
type PendingRideBatcher interface {
	SavePendingRideBatch(ctx context.Context, batch PendingRideBatch) error
	ClearPendingRideBatch(ctx context.Context, rideID string) error
	RecoverPendingRideBatches(ctx context.Context) (int, error)
}

// SavePendingRideBatch upserts the durable copy of a retained batch: a
// retention retried for the same ride replaces the payload and restarts its
// place in the recovery order.
func (s *Store) SavePendingRideBatch(ctx context.Context, batch PendingRideBatch) error {
	err := s.queries.SavePendingRideBatch(ctx, db.SavePendingRideBatchParams{
		RideID:   batch.RideID,
		RiderID:  batch.RiderID,
		Records:  batch.Records,
		Progress: batch.Progress,
	})
	if err != nil {
		return fmt.Errorf("save pending ride batch: %w", err)
	}
	return nil
}

// ClearPendingRideBatch removes the durable copy. Clearing a batch that was
// never stored is not an error: the row is simply gone.
func (s *Store) ClearPendingRideBatch(ctx context.Context, rideID string) error {
	if err := s.queries.ClearPendingRideBatch(ctx, rideID); err != nil {
		return fmt.Errorf("clear pending ride batch: %w", err)
	}
	return nil
}

// ListPendingRideBatches returns every retained batch, oldest first.
func (s *Store) ListPendingRideBatches(ctx context.Context) ([]PendingRideBatch, error) {
	rows, err := s.queries.ListPendingRideBatches(ctx)
	if err != nil {
		return nil, fmt.Errorf("list pending ride batches: %w", err)
	}
	out := make([]PendingRideBatch, 0, len(rows))
	for _, row := range rows {
		out = append(out, PendingRideBatch{
			RideID:     row.RideID,
			RiderID:    row.RiderID,
			Records:    row.Records,
			Progress:   row.Progress,
			RetainedAt: row.RetainedAt.Time,
		})
	}
	return out, nil
}

// RecoverPendingRideBatches stores every batch a previous process retained
// and returns how many it stored. It runs at startup, before the sweep that
// ends active rides, so that they get their points before they are ended. It
// also writes to rides that have already ended, such as one whose recovery
// failed on an earlier start. A batch whose ride no longer exists has its row
// dropped, since its points have nothing left to join; a batch that still
// fails to store keeps its row for the next start. Failures are returned for
// the caller to log; they do not stop the remaining batches from being
// attempted.
func (s *Store) RecoverPendingRideBatches(ctx context.Context) (int, error) {
	batches, err := s.ListPendingRideBatches(ctx)
	if err != nil {
		return 0, err
	}
	recovered := 0
	var errs []error
	for _, b := range batches {
		var records []RidePointRecord
		if err := json.Unmarshal(b.Records, &records); err != nil {
			errs = append(errs, fmt.Errorf("decode records of retained batch %s: %w", b.RideID, err))
			// Unreadable rows would log the same error on every boot; the
			// caller logs this one, so drop the row (#1125).
			if cerr := s.ClearPendingRideBatch(ctx, b.RideID); cerr != nil {
				errs = append(errs, cerr)
			}
			continue
		}
		var progress RideProgress
		if err := json.Unmarshal(b.Progress, &progress); err != nil {
			errs = append(errs, fmt.Errorf("decode progress of retained batch %s: %w", b.RideID, err))
			if cerr := s.ClearPendingRideBatch(ctx, b.RideID); cerr != nil {
				errs = append(errs, cerr)
			}
			continue
		}
		err := s.RecordRecoveredRidePoints(ctx, b.RideID, b.RiderID, records, progress)
		switch {
		case err == nil:
			recovered++
		case errors.Is(err, ErrRideNotFound):
			// The ride is gone; its points have nothing left to join.
			// Say so — otherwise the loss is silent (#1125).
			slog.Warn("rider: dropping retained position batch for a ride that no longer exists", "ride_id", b.RideID)
		default:
			errs = append(errs, fmt.Errorf("flush retained batch %s: %w", b.RideID, err))
			continue
		}
		if err := s.ClearPendingRideBatch(ctx, b.RideID); err != nil {
			errs = append(errs, err)
		}
	}
	return recovered, errors.Join(errs...)
}

// RecordRecoveredRidePoints stores retained points for a ride during startup
// recovery. Unlike RecordRidePoints, it writes points even if the ride was
// already closed by EndAllActiveRides on a previous start, so points are not
// lost if recovery fails on one boot and retries on the next (#1125).
func (s *Store) RecordRecoveredRidePoints(ctx context.Context, rideID, riderID string, points []RidePointRecord, progress RideProgress) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer rollbackTx(tx)

	qtx := s.queries.WithTx(tx)

	if len(points) > 0 {
		params := make([]db.InsertRecoveredRidePointParams, 0, len(points))
		for _, p := range points {
			params = append(params, db.InsertRecoveredRidePointParams{
				RideID:                   rideID,
				Latitude:                 p.Latitude,
				Longitude:                p.Longitude,
				Accuracy:                 optionalFloat(p.Accuracy),
				Speed:                    optionalFloat(p.Speed),
				Bearing:                  optionalFloat(p.Bearing),
				Timestamp:                p.Timestamp,
				Outcome:                  p.Outcome,
				Corroboration:            p.Corroboration,
				AlongShape:               pgtype.Float8{Float64: p.AlongShape, Valid: true},
				DistanceToShape:          pgtype.Float8{Float64: p.DistanceToShape, Valid: true},
				ScheduleDeviationSeconds: optionalInt4(p.ScheduleDeviationSeconds),
			})
		}
		results := qtx.InsertRecoveredRidePoint(ctx, params)
		var insertErr error
		results.Exec(func(_ int, err error) {
			if err != nil && insertErr == nil {
				insertErr = err
			}
		})
		if err := results.Close(); err != nil && insertErr == nil {
			insertErr = err
		}
		if insertErr != nil {
			return fmt.Errorf("insert recovered ride points: %w", insertErr)
		}
	}

	updated, err := qtx.UpdateRecoveredRideProgress(ctx, db.UpdateRecoveredRideProgressParams{
		ID:                 rideID,
		State:              progress.State,
		Corroborated:       progress.Corroborated,
		PointsTotal:        int32(progress.PointsTotal),
		PointsMatched:      int32(progress.PointsMatched),
		PointsCorroborated: int32(progress.PointsCorroborated),
		PointsContradicted: int32(progress.PointsContradicted),
	})
	if err != nil {
		return fmt.Errorf("update recovered ride progress: %w", err)
	}
	if updated == 0 {
		return ErrRideNotFound
	}

	if err := qtx.TouchRider(ctx, riderID); err != nil {
		return fmt.Errorf("touch rider: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}
