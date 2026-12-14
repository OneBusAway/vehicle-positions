package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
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
		if !httpx.RequireJSON(w, r) {
			return
		}

		var loc model.LocationReport
		if !httpx.DecodeJSONBody(w, r, &loc, 1<<20) {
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

		// After the report is authorized, so a phone whose trip has ended
		// still hears so from a coarse fix. Answered with a 2xx: the phone
		// sent what it had, and has nothing to send again.
		if loc.TooCoarse() {
			slog.Debug("ignoring a coarse location report", "vehicle_id", loc.VehicleID, "accuracy", *loc.Accuracy)
			httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
			return
		}

		if err := st.SaveLocation(r.Context(), &loc); err != nil {
			slog.Error("failed to save location", "vehicle_id", loc.VehicleID, "error", err)
			httpx.WriteReportFailure(w, err, "failed to save location")
			return
		}

		snapshot, applied, removed := tracker.UpdateAuthorizedWithSnapshot(&loc, authorizedAt)
		if removed {
			slog.Info("vehicle removed while its report was processed; not publishing it", "vehicle_id", loc.VehicleID)
		}
		if applied {
			if saver, ok := st.(arrivals.ForecastSaver); ok {
				samples := arrivals.BuildForecastSamples(loc.ActiveTripID, time.Unix(loc.Timestamp, 0), snapshot.PredictedArrivals)
				if len(samples) > 0 {
					if err := saver.SaveArrivalForecasts(r.Context(), samples); err != nil {
						// The position was already accepted. Do not reject it because
						// the optional calibration sample could not be retained.
						slog.Warn("failed to persist arrival forecast samples", "vehicle_id", loc.VehicleID, "error", err)
					}
				}
			}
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
