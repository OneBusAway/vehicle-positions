package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/jackc/pgx/v5"
)

// validateVehicleID checks that a vehicle ID meets format and length requirements.
func validateVehicleID(id string) error {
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

// validateNewVehicleID is validateVehicleID for a vehicle being added. An id of
// "." or ".." is refused too: a browser takes either out of a path, and so does
// this server, so the vehicle's pages and API paths could not be reached.
func validateNewVehicleID(id string) error {
	if err := validateVehicleID(id); err != nil {
		return err
	}
	if id == "." || id == ".." {
		return errors.New("vehicle id must not be only dots")
	}
	return nil
}

type upsertVehicleRequest struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	AgencyTag string `json:"agency_tag"`
}

func (r *upsertVehicleRequest) validate() error {
	if err := validateNewVehicleID(r.ID); err != nil {
		return err
	}
	return validateVehicleText(r.Label, r.AgencyTag)
}

// validateVehicleText checks the text an admin gives a vehicle, for the API,
// the vehicle form and the CSV import alike.
func validateVehicleText(label, agencyTag string) error {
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

// handleListVehicles returns one page of vehicles, newest first, bounded by
// the limit/offset query params and narrowed by the optional q and
// agency_tag filters. Deactivated vehicles are included, as they always have
// been. It fetches limit+1 rows from the store to detect has_more without a
// separate count query, as handleListTrips does.
func handleListVehicles(st store.VehiclePager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, offset, ok := httpx.ParseListPageParams(w, r)
		if !ok {
			return
		}

		query := r.URL.Query()
		q := query.Get("q")
		if err := httpx.ValidateListQuery(q); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		vehicles, err := st.ListVehiclesPage(r.Context(), store.VehicleFilter{
			IncludeInactive: true,
			AgencyTag:       query.Get("agency_tag"),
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

func handleGetVehicle(store store.VehicleManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := validateVehicleID(id); err != nil {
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

func handleUpsertVehicle(store store.VehicleManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			httpx.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		// 8 KB holds the longest label and agency tag with every character
		// escaped, up to 12 bytes each.
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)

		var req upsertVehicleRequest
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

		if err := req.validate(); err != nil {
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

// handleDeactivateVehicle also drops the vehicle from the tracker, so the feed
// stops publishing it now rather than when its last report goes stale.
func handleDeactivateVehicle(store store.VehicleManager, tracker *tracking.Tracker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := validateVehicleID(id); err != nil {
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
