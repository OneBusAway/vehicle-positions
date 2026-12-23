package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

const (
	// maxHistoryBatch bounds one upload. A phone with more sends several.
	maxHistoryBatch = 500
	// HistoryUploadInterval and HistoryUploadBurst bound a driver's uploads,
	// separately from realtime reports: a phone back in coverage drains its
	// backlog a batch at a time without starving its live position.
	HistoryUploadInterval = 5 * time.Second
	HistoryUploadBurst    = 3
)

// HistoryPoint is one fix in a history upload: a LocationReport without the
// vehicle, which the batch names once.
type HistoryPoint struct {
	TripID    string   `json:"trip_id"`
	RouteID   string   `json:"route_id"`
	StartDate string   `json:"start_date"`
	Latitude  float64  `json:"latitude"`
	Longitude float64  `json:"longitude"`
	Bearing   *float64 `json:"bearing,omitempty"`
	Speed     *float64 `json:"speed,omitempty"`
	Accuracy  *float64 `json:"accuracy,omitempty"`
	Timestamp int64    `json:"timestamp"`
}

// LocationHistoryRequest is the body of POST /api/v1/locations/history.
type LocationHistoryRequest struct {
	VehicleID string         `json:"vehicle_id"`
	Points    []HistoryPoint `json:"points"`
}

// LocationHistorySaver stores fixes for history only.
type LocationHistorySaver interface {
	SaveLocationHistory(ctx context.Context, userID int64, vehicleID string, points []*model.LocationReport) (int, error)
}

// historyUploadResponse counts the batch's points: saved are newly stored,
// invalid failed validation and were skipped, ignored were coarser than
// model.MaxAccuracy and were skipped too. A point already stored, from an
// upload retried after its reply was lost, is in none of them, and nor is one
// taken outside the driver's own trips on a vehicle they are no longer
// assigned to.
type historyUploadResponse struct {
	Saved   int `json:"saved"`
	Invalid int `json:"invalid"`
	Ignored int `json:"ignored"`
}

// writeHistoryDecodeError reports a JSON decode or size-cap failure with status
// 400 so driver apps discard unparseable or oversized batches instead of retrying
// them indefinitely.
func writeHistoryDecodeError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "request body too large"})
		return
	}
	httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + httpx.SanitizeJSONError(err)})
}

// HandlePostLocationHistory stores fixes a phone recorded while it could not
// reach the server. They go to location history, which trip playback and
// on-time analysis read, and never to the tracker: the GTFS-RT feed is for
// where vehicles are now, and the server already refuses a realtime report
// older than model.MaxTimestampSkew. The driver must be assigned to the vehicle, or
// have been running a trip on it when a point was taken: a phone can come back
// into coverage after dispatch has moved its driver to another. A point that
// fails validation, or that neither allows, is skipped rather than costing the
// rest of the batch, which the phone deletes once it gets 201. So is a fix
// coarser than model.MaxAccuracy, which the realtime endpoint ignores as well:
// playback would draw it and on-time analysis would place it on the shape.
func HandlePostLocationHistory(st LocationHistorySaver, rl *auth.VehicleRateLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !httpx.RequireJSON(w, r) {
			return
		}
		userID, claimsErr := auth.UserIDFromClaims(r)
		if claimsErr != nil {
			httpx.WriteJSON(w, claimsErr.Status, map[string]string{"error": claimsErr.Error()})
			return
		}

		// Not httpx.DecodeJSONBody: that answers 413 for a body over the cap,
		// and both apps keep a batch the server turns down with anything but
		// 400 and send it again, so one too large to take would come back for
		// good.
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req LocationHistoryRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			writeHistoryDecodeError(w, err)
			return
		}
		if err := decoder.Decode(new(json.RawMessage)); err == nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: request body must contain a single JSON object and no trailing data"})
			return
		} else if err != io.EOF {
			writeHistoryDecodeError(w, err)
			return
		}
		if len(req.Points) == 0 || len(req.Points) > maxHistoryBatch {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("points must hold 1 to %d fixes", maxHistoryBatch)})
			return
		}

		if err := ValidateVehicleID(req.VehicleID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		driverID := strconv.FormatInt(userID, 10)
		reports := make([]*model.LocationReport, 0, len(req.Points))
		var firstInvalid error
		ignored := 0
		for i, p := range req.Points {
			loc := &model.LocationReport{
				VehicleID: req.VehicleID, TripID: strings.TrimSpace(p.TripID), RouteID: strings.TrimSpace(p.RouteID),
				StartDate: p.StartDate, Latitude: p.Latitude, Longitude: p.Longitude,
				Bearing: p.Bearing, Speed: p.Speed, Accuracy: p.Accuracy, Timestamp: p.Timestamp,
				DriverID: driverID,
			}
			if err := loc.ValidateWithin(model.MaxHistoryAge); err != nil {
				if firstInvalid == nil {
					firstInvalid = fmt.Errorf("points[%d]: %w", i, err)
				}
				continue
			}
			if loc.TooCoarse() {
				ignored++
				continue
			}
			reports = append(reports, loc)
		}

		if !rl.Allow(driverID) {
			httpx.SetRetryAfter(w, rl.RetryAfter())
			httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded: too many history uploads"})
			return
		}
		invalid := len(req.Points) - len(reports) - ignored
		if invalid > 0 {
			slog.Warn("skipping invalid points in location history upload", "vehicle_id", req.VehicleID, "invalid", invalid, "first", firstInvalid)
		}
		if len(reports) == 0 {
			httpx.WriteJSON(w, http.StatusCreated, historyUploadResponse{Invalid: invalid, Ignored: ignored})
			return
		}
		saved, err := st.SaveLocationHistory(r.Context(), userID, req.VehicleID, reports)
		if err != nil {
			if errors.Is(err, store.ErrNotAssigned) {
				httpx.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "driver is not assigned to this vehicle"})
				return
			}
			slog.Error("failed to save location history", "vehicle_id", req.VehicleID, "points", len(reports), "error", err)
			httpx.WriteReportFailure(w, err, "failed to save location history")
			return
		}
		httpx.WriteJSON(w, http.StatusCreated, historyUploadResponse{Saved: saved, Invalid: invalid, Ignored: ignored})
	}
}
