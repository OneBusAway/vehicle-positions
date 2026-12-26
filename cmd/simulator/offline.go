package main

import (
	"context"
	"fmt"
	"log"
)

// Keep the simulated outage within one batch accepted by the history API.
const maxOfflineReports = 500

type historyUpload struct {
	VehicleID string        `json:"vehicle_id"`
	Points    []positionFix `json:"points"`
}

// offlineUploadError makes a failed backfill end the scenario. Starting a
// different trip cannot recover the recorded fixes of this one.
type offlineUploadError struct{ err error }

func (e *offlineUploadError) Error() string { return "uploading offline fixes: " + e.err.Error() }
func (e *offlineUploadError) Unwrap() error { return e.err }

func (v *vehicle) flushOffline(ctx context.Context, points []positionFix) error {
	if len(points) == 0 {
		return nil
	}
	// Give a pending batch time to drain before ending the trip, including
	// when the simulation's duration has just expired.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endTripTimeout)
	defer cancel()
	var result struct {
		Saved   int `json:"saved"`
		Invalid int `json:"invalid"`
		Ignored int `json:"ignored"`
	}
	body := historyUpload{VehicleID: v.id, Points: points}
	if err := postJSON(ctx, v.client, v.baseURL+"/api/v1/locations/history", v.token, body, &result); err != nil {
		return &offlineUploadError{err}
	}
	if result.Saved != len(points) || result.Invalid != 0 || result.Ignored != 0 {
		return &offlineUploadError{fmt.Errorf("stored %d of %d fixes (%d invalid, %d ignored)",
			result.Saved, len(points), result.Invalid, result.Ignored)}
	}
	v.stats.history.Add(int64(result.Saved))
	log.Printf("%s: uploaded %d fixes from the simulated outage", v.id, result.Saved)
	return nil
}
