package app

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/golang-jwt/jwt/v5"
)

// claimsError is why a request's JWT claims gave no user ID, with the status
// to answer it with.
type claimsError struct {
	status int
	msg    string
}

func (e *claimsError) Error() string { return e.msg }

// userIDFromClaims extracts the user ID from JWT claims on the request
// context. The error is nil when it has one.
func userIDFromClaims(r *http.Request) (int64, *claimsError) {
	claims, ok := r.Context().Value(claimsKey).(jwt.MapClaims)
	if !ok {
		return 0, &claimsError{http.StatusInternalServerError, "internal server error"}
	}
	sub, ok := claims["sub"].(string)
	if !ok || sub == "" {
		return 0, &claimsError{http.StatusUnauthorized, "invalid token: missing subject"}
	}
	userID, err := strconv.ParseInt(sub, 10, 64)
	if err != nil {
		return 0, &claimsError{http.StatusUnauthorized, "invalid token: invalid subject"}
	}
	return userID, nil
}

// StartTripRequest is the JSON payload for POST /api/v1/trips/start.
type StartTripRequest struct {
	VehicleID  string `json:"vehicle_id"`
	RouteID    string `json:"route_id"`
	GtfsTripID string `json:"gtfs_trip_id"`
}

// EndTripRequest is the JSON payload for POST /api/v1/trips/end.
type EndTripRequest struct {
	TripID int64 `json:"trip_id"`
	// EndTime is when the driver ended the trip, as an RFC 3339 time by the
	// phone's clock. A phone that ended the trip offline sends the end later,
	// and without it the trip would end when the server heard. Absent means now.
	EndTime *string `json:"end_time,omitempty"`
}

// handleStartTrip also marks the trip's vehicle as starting a trip, so the
// feed places its first report at the start of the trip.
func handleStartTrip(st store.TripStarter, catalog *gtfsCatalog, tracker *tracking.Tracker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			httpx.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		userID, claimsErr := userIDFromClaims(r)
		if claimsErr != nil {
			slog.Warn("handleStartTrip: invalid claims", "error", claimsErr)
			httpx.WriteJSON(w, claimsErr.status, map[string]string{"error": claimsErr.Error()})
			return
		}

		// 4 KB holds the longest ids with every character escaped, up to 12
		// bytes each.
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)

		var req StartTripRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				httpx.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
				return
			}
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + httpx.SanitizeJSONError(err)})
			return
		}
		if err := decoder.Decode(new(json.RawMessage)); err == nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: request body must contain a single JSON object and no trailing data"})
			return
		} else if err != io.EOF {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + httpx.SanitizeJSONError(err)})
			return
		}

		if req.VehicleID == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "vehicle_id is required"})
			return
		}
		if len(req.VehicleID) > model.MaxVehicleIDLength {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "vehicle_id must be at most 50 characters"})
			return
		}
		if !model.VehicleIDPattern.MatchString(req.VehicleID) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "vehicle_id must contain only alphanumeric characters, dots, hyphens, and underscores"})
			return
		}
		if err := model.ValidateTripField("route_id", req.RouteID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := model.ValidateTripField("gtfs_trip_id", req.GtfsTripID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := catalog.checkScheduleIDs("gtfs_trip_id", req.GtfsTripID, req.RouteID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		trip, err := st.StartTrip(r.Context(), userID, req.VehicleID, req.RouteID, req.GtfsTripID)
		if err != nil {
			if errors.Is(err, store.ErrNotAssigned) {
				httpx.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "driver is not assigned to this vehicle"})
				return
			}
			if errors.Is(err, store.ErrActiveTripExists) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "driver already has an active trip"})
				return
			}
			if errors.Is(err, store.ErrVehicleBusy) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "vehicle already has an active trip"})
				return
			}
			if errors.Is(err, store.ErrVehicleInactive) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "vehicle is inactive"})
				return
			}
			slog.Error("failed to start trip", "user_id", userID, "vehicle_id", req.VehicleID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to start trip"})
			return
		}

		tracker.MarkTripStarted(trip.VehicleID)
		httpx.WriteJSON(w, http.StatusCreated, trip)
	}
}

// handleEndTrip also drops the trip's vehicle from the tracker, so the feed
// stops publishing a bus that is out of service now rather than when its last
// report goes stale.
func handleEndTrip(st store.TripEnder, tracker *tracking.Tracker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			httpx.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		userID, claimsErr := userIDFromClaims(r)
		if claimsErr != nil {
			slog.Warn("handleEndTrip: invalid claims", "error", claimsErr)
			httpx.WriteJSON(w, claimsErr.status, map[string]string{"error": claimsErr.Error()})
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1<<10)

		var req EndTripRequest
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(err, &maxBytesErr) {
				httpx.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
				return
			}
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + httpx.SanitizeJSONError(err)})
			return
		}
		if err := decoder.Decode(new(json.RawMessage)); err == nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: request body must contain a single JSON object and no trailing data"})
			return
		} else if err != io.EOF {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + httpx.SanitizeJSONError(err)})
			return
		}

		if req.TripID <= 0 {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "trip_id is required and must be positive"})
			return
		}
		var endTime *time.Time
		if req.EndTime != nil {
			at, err := time.Parse(time.RFC3339, *req.EndTime)
			if err != nil {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "end_time must be an RFC 3339 time, such as 2026-11-28T18:30:00Z"})
				return
			}
			endTime = &at
		}

		vehicleID, err := st.EndTrip(r.Context(), req.TripID, userID, endTime)
		if err != nil {
			if errors.Is(err, store.ErrTripNotFound) {
				slog.Warn("end trip: no matching active trip", "trip_id", req.TripID, "user_id", userID)
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "active trip not found"})
				return
			}
			slog.Error("failed to end trip", "user_id", userID, "trip_id", req.TripID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to end trip"})
			return
		}

		tracker.Remove(vehicleID)
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "trip ended"})
	}
}
