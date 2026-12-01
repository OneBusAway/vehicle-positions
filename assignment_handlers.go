package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
)

// AssignmentRequest is the JSON payload for creating a user-vehicle assignment.
type AssignmentRequest struct {
	UserID    int64  `json:"user_id"`
	VehicleID string `json:"vehicle_id"`
}

func handleCreateAssignment(store AssignmentCreator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			httpx.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1<<10) // 1KB

		var req AssignmentRequest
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

		if req.UserID <= 0 {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "user_id is required and must be positive"})
			return
		}
		if err := validateVehicleID(req.VehicleID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		assignment, err := store.CreateAssignment(r.Context(), req.UserID, req.VehicleID)
		if err != nil {
			if errors.Is(err, ErrAssignmentExists) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "assignment already exists"})
				return
			}
			if errors.Is(err, ErrUserNotFoundFK) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
				return
			}
			if errors.Is(err, ErrVehicleNotFoundFK) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "vehicle not found"})
				return
			}
			if errors.Is(err, ErrVehicleInactive) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "vehicle is inactive"})
				return
			}
			if errors.Is(err, ErrAssignToViewer) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": ErrAssignToViewer.Error()})
				return
			}
			slog.Error("failed to create assignment", "user_id", req.UserID, "vehicle_id", req.VehicleID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		httpx.WriteJSON(w, http.StatusCreated, assignment)
	}
}

func handleDeleteAssignment(store AssignmentDeleter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userIDStr := r.PathValue("userID")
		userID, err := strconv.ParseInt(userIDStr, 10, 64)
		if err != nil || userID <= 0 {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
			return
		}

		vehicleID := r.PathValue("vehicleID")
		if err := validateVehicleID(vehicleID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		err = store.DeleteAssignment(r.Context(), userID, vehicleID)
		if err != nil {
			if errors.Is(err, ErrAssignmentNotFound) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "assignment not found"})
				return
			}
			if errors.Is(err, ErrAssignmentInUse) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "driver has an active trip on this vehicle"})
				return
			}
			slog.Error("failed to delete assignment", "user_id", userID, "vehicle_id", vehicleID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "assignment removed"})
	}
}

func handleListUserVehicles(store AssignmentListerByUser) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		idStr := r.PathValue("id")
		userID, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || userID <= 0 {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
			return
		}

		assignments, err := store.ListAssignmentsByUser(r.Context(), userID)
		if err != nil {
			slog.Error("failed to list assignments by user", "user_id", userID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		if assignments == nil {
			assignments = []AssignmentResponse{}
		}

		httpx.WriteJSON(w, http.StatusOK, assignments)
	}
}

func handleListVehicleUsers(store AssignmentListerByVehicle) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vehicleID := r.PathValue("id")
		if err := validateVehicleID(vehicleID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		assignments, err := store.ListAssignmentsByVehicle(r.Context(), vehicleID)
		if err != nil {
			slog.Error("failed to list assignments by vehicle", "vehicle_id", vehicleID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		if assignments == nil {
			assignments = []AssignmentResponse{}
		}

		httpx.WriteJSON(w, http.StatusOK, assignments)
	}
}
