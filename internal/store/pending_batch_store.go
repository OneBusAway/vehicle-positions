package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store/db"
)

// PendingRideBatch is a batch the API layer accepted but could not store,
// kept durable so a restart before the flush does not lose the rider's
// points. Records and Progress are the JSON the API layer marshalled: the
// store never reads inside them, it only hands them back to RecordRidePoints.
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
// ends the rides those batches belong to: RecordRidePoints only writes to a
// ride that is still active. A batch whose ride is gone has its row dropped —
// its points have nothing left to join; a batch that still fails to store
// keeps its row for the next start. Failures are returned for the caller to
// log; they do not stop the remaining batches from being attempted.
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
		err := s.RecordRidePoints(ctx, b.RideID, b.RiderID, records, progress)
		switch {
		case err == nil:
			recovered++
		case errors.Is(err, ErrRideNotFound):
			// The ride is gone or already ended; its points have nothing
			// left to join. Say so — otherwise the loss is silent (#1125).
			slog.Warn("rider: dropping retained position batch for a ride that is no longer active", "ride_id", b.RideID)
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
