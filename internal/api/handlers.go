package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/golang-jwt/jwt/v5"
)

// HandlePostLocation serves POST /api/v1/locations.
func HandlePostLocation(st model.LocationStore, tracker *tracking.Tracker, rl *auth.VehicleRateLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			httpx.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

		var loc model.LocationReport
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&loc); err != nil {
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

		// Drivers type these ids. A stray space publishes an id no GTFS
		// consumer can match, and a whitespace-only one would publish an
		// empty-looking TripDescriptor and satisfy start_date's "requires
		// trip_id or route_id" check without either.
		loc.TripID = strings.TrimSpace(loc.TripID)
		loc.RouteID = strings.TrimSpace(loc.RouteID)

		if err := loc.Validate(); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		claims, ok := r.Context().Value(auth.ClaimsKey).(jwt.MapClaims)
		if !ok {
			slog.Warn("handlePostLocation: JWT claims missing from context")
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		sub, ok := claims["sub"].(string)
		if !ok || sub == "" {
			slog.Warn("handlePostLocation: JWT sub claim missing or not a string")
			httpx.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token: missing subject"})
			return
		}
		loc.DriverID = sub
		if !rl.Allow(loc.DriverID) {
			httpx.SetRetryAfter(w, rl.RetryAfter())
			httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded: at most one location report per 5 seconds per driver, on average"})
			return
		}

		// Taken before the check, so a deactivation that lands while this
		// report is being authorized and saved still keeps it out of the feed.
		authorizedAt := time.Now()
		if err := st.AuthorizeLocation(r.Context(), &loc); err != nil {
			switch {
			case errors.Is(err, store.ErrNotAssigned):
				httpx.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "driver is not assigned to this vehicle"})
			case errors.Is(err, store.ErrVehicleInactive):
				httpx.WriteJSON(w, http.StatusForbidden, map[string]string{"error": "vehicle is inactive"})
			case errors.Is(err, store.ErrNoActiveTrip):
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "driver has no active trip on this vehicle"})
			case errors.Is(err, store.ErrTripMismatch):
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "trip_id or route_id does not match the driver's active trip"})
			default:
				slog.Error("failed to authorize location", "vehicle_id", loc.VehicleID, "error", err)
				httpx.WriteReportFailure(w, err, "failed to authorize location")
			}
			return
		}

		if err := st.SaveLocation(r.Context(), &loc); err != nil {
			slog.Error("failed to save location", "vehicle_id", loc.VehicleID, "error", err)
			httpx.WriteReportFailure(w, err, "failed to save location")
			return
		}

		if !tracker.UpdateAuthorized(&loc, authorizedAt) {
			slog.Info("vehicle removed while its report was processed; not publishing it", "vehicle_id", loc.VehicleID)
		}

		httpx.WriteJSON(w, http.StatusCreated, map[string]string{"status": "ok"})
	}
}

type adminStatusResponse struct {
	Status               string     `json:"status"`
	UptimeSeconds        int64      `json:"uptime_seconds"`
	ActiveVehicles       int        `json:"active_vehicles"`
	TotalVehiclesTracked int        `json:"total_vehicles_tracked"`
	LastUpdate           *time.Time `json:"last_update,omitempty"`
}

type HealthChecker interface {
	Ping(ctx context.Context) error
}

type readinessResponse struct {
	Status string `json:"status"`
}

// HandleReadiness serves GET /ready.
func HandleReadiness(checker HealthChecker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if err := checker.Ping(ctx); err != nil {
			slog.Warn("readiness check failed", "error", err)
			httpx.WriteJSON(w, http.StatusServiceUnavailable, readinessResponse{Status: "degraded"})
			return
		}

		httpx.WriteJSON(w, http.StatusOK, readinessResponse{Status: "ok"})
	}
}

// HandleAdminStatus serves GET /api/v1/admin/status.
func HandleAdminStatus(tracker *tracking.Tracker, startTime time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ts := tracker.Status()
		httpx.WriteJSON(w, http.StatusOK, adminStatusResponse{
			Status:               "ok",
			UptimeSeconds:        int64(time.Since(startTime).Seconds()),
			ActiveVehicles:       ts.ActiveVehicles,
			TotalVehiclesTracked: ts.TotalVehiclesTracked,
			LastUpdate:           ts.LastUpdate,
		})
	}
}
