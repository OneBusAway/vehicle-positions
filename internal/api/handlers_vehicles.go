package api

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/jackc/pgx/v5"
)

// ValidateVehicleID checks that a vehicle ID meets format and length
// requirements.
func ValidateVehicleID(id string) error {
	if id == "" {
		return errors.New("vehicle id is required")
	}
	if len(id) > model.MaxVehicleIDLength {
		return fmt.Errorf("vehicle id must be at most %d characters", model.MaxVehicleIDLength)
	}
	if !model.VehicleIDPattern.MatchString(id) {
		return errors.New("vehicle id must contain only alphanumeric characters, dots, hyphens, and underscores")
	}
	return nil
}

// ValidateNewVehicleID is ValidateVehicleID for a vehicle being added. An id of
// "." or ".." is refused too: a browser takes either out of a path, and so does
// this server, so the vehicle's pages and API paths could not be reached.
func ValidateNewVehicleID(id string) error {
	if err := ValidateVehicleID(id); err != nil {
		return err
	}
	if id == "." || id == ".." {
		return errors.New("vehicle id must not be only dots")
	}
	return nil
}

// UpsertVehicleRequest is the body of POST /api/v1/admin/vehicles, which the
// admin's vehicle import reuses.
type UpsertVehicleRequest struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	AgencyTag string `json:"agency_tag"`
}

// Validate checks the vehicle's id, label and agency tag.
func (r *UpsertVehicleRequest) Validate() error {
	if err := ValidateNewVehicleID(r.ID); err != nil {
		return err
	}
	return ValidateVehicleText(r.Label, r.AgencyTag)
}

// ValidateVehicleText checks the text an admin gives a vehicle, for the API,
// the vehicle form and the CSV import alike.
func ValidateVehicleText(label, agencyTag string) error {
	if err := model.ValidateStorable("label", label); err != nil {
		return err
	}
	if err := model.ValidateStorable("agency_tag", agencyTag); err != nil {
		return err
	}
	if utf8.RuneCountInString(label) > httpx.MaxFieldLength {
		return fmt.Errorf("label must be at most %d characters", httpx.MaxFieldLength)
	}
	if utf8.RuneCountInString(agencyTag) > httpx.MaxFieldLength {
		return fmt.Errorf("agency_tag must be at most %d characters", httpx.MaxFieldLength)
	}
	return nil
}

type vehicleListResponse struct {
	Count    int                     `json:"count"`
	HasMore  bool                    `json:"has_more"`
	Vehicles []store.VehicleResponse `json:"vehicles"`
}

// HandleListVehicles returns one page of vehicles, newest first, bounded by
// the limit/offset query params and narrowed by the optional q and
// agency_tag filters. Deactivated vehicles are included, as they always have
// been. It fetches limit+1 rows from the store to detect has_more without a
// separate count query, as HandleListTrips does.
func HandleListVehicles(st store.VehiclePager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, offset, ok := httpx.ParseListPageParams(w, r)
		if !ok {
			return
		}

		query := r.URL.Query()
		q := strings.TrimSpace(query.Get("q"))
		if err := httpx.ValidateListQuery(q); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		vehicles, err := st.ListVehiclesPage(r.Context(), store.VehicleFilter{
			IncludeInactive: true,
			AgencyTag:       strings.TrimSpace(query.Get("agency_tag")),
			Q:               q,
			// Fetch one extra row to detect whether results were truncated at limit.
			Limit:  int32(limit) + 1,
			Offset: int32(offset),
		})
		if err != nil {
			slog.Error("failed to list vehicles", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list vehicles"})
			return
		}

		hasMore := len(vehicles) > limit
		if hasMore {
			vehicles = vehicles[:limit]
		}
		if vehicles == nil {
			vehicles = make([]store.VehicleResponse, 0)
		}

		httpx.WriteJSON(w, http.StatusOK, vehicleListResponse{
			Count:    len(vehicles),
			HasMore:  hasMore,
			Vehicles: vehicles,
		})
	}
}

// HandleGetVehicle serves GET /api/v1/admin/vehicles/{id}.
func HandleGetVehicle(store store.VehicleManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := ValidateVehicleID(id); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		vehicle, err := store.GetVehicle(r.Context(), id)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "vehicle not found"})
				return
			}
			slog.Error("failed to get vehicle", "vehicle_id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get vehicle"})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, vehicle)
	}
}

// HandleUpsertVehicle serves POST /api/v1/admin/vehicles.
func HandleUpsertVehicle(store store.VehicleManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !httpx.RequireJSON(w, r) {
			return
		}

		// 8 KB holds the longest label and agency tag with every character
		// escaped, up to 12 bytes each.
		var req UpsertVehicleRequest
		if !httpx.DecodeJSONBody(w, r, &req, 8<<10) {
			return
		}

		// A stray space makes an agency tag the filter can't match, and a
		// whitespace-only label would hide the id shown in its place.
		req.Label = strings.TrimSpace(req.Label)
		req.AgencyTag = strings.TrimSpace(req.AgencyTag)

		if err := req.Validate(); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		vehicle, err := store.UpsertVehicle(r.Context(), req.ID, req.Label, req.AgencyTag)
		if err != nil {
			slog.Error("failed to upsert vehicle", "vehicle_id", req.ID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save vehicle"})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, vehicle)
	}
}

// HandleDeactivateVehicle also drops the vehicle from the tracker, so the feed
// stops publishing it now rather than when its last report goes stale.
func HandleDeactivateVehicle(store store.VehicleManager, tracker *tracking.Tracker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := ValidateVehicleID(id); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		err := store.DeactivateVehicle(r.Context(), id)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "vehicle not found"})
				return
			}
			slog.Error("failed to deactivate vehicle", "vehicle_id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to deactivate vehicle"})
			return
		}
		tracker.Remove(id)
		w.WriteHeader(http.StatusNoContent)
	}
}
