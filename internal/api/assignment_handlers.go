package api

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
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// AssignmentRequest is the JSON payload for creating a user-vehicle assignment.
type AssignmentRequest struct {
	UserID    int64  `json:"user_id"`
	VehicleID string `json:"vehicle_id"`
}

// HandleCreateAssignment serves POST /api/v1/admin/assignments.
func HandleCreateAssignment(st store.AssignmentCreator) http.HandlerFunc {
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
		if err := ValidateVehicleID(req.VehicleID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		assignment, err := st.CreateAssignment(r.Context(), req.UserID, req.VehicleID)
		if err != nil {
			if errors.Is(err, store.ErrAssignmentExists) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "assignment already exists"})
				return
			}
			if errors.Is(err, store.ErrUserNotFoundFK) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
				return
			}
			if errors.Is(err, store.ErrVehicleNotFoundFK) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "vehicle not found"})
				return
			}
			if errors.Is(err, store.ErrVehicleInactive) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "vehicle is inactive"})
				return
			}
			if errors.Is(err, store.ErrAssignToViewer) {
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": store.ErrAssignToViewer.Error()})
				return
			}
			slog.Error("failed to create assignment", "user_id", req.UserID, "vehicle_id", req.VehicleID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		httpx.WriteJSON(w, http.StatusCreated, assignment)
	}
}

// HandleDeleteAssignment serves
// DELETE /api/v1/admin/users/{userID}/vehicles/{vehicleID}.
func HandleDeleteAssignment(st store.AssignmentDeleter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userIDStr := r.PathValue("userID")
		userID, err := strconv.ParseInt(userIDStr, 10, 64)
		if err != nil || userID <= 0 {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
			return
		}

		vehicleID := r.PathValue("vehicleID")
		if err := ValidateVehicleID(vehicleID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		err = st.DeleteAssignment(r.Context(), userID, vehicleID)
		if err != nil {
			if errors.Is(err, store.ErrAssignmentNotFound) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "assignment not found"})
				return
			}
			if errors.Is(err, store.ErrAssignmentInUse) {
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

// HandleListUserVehicles serves GET /api/v1/admin/users/{id}/vehicles.
func HandleListUserVehicles(st store.AssignmentListerByUser) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		idStr := r.PathValue("id")
		userID, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || userID <= 0 {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
			return
		}

		assignments, err := st.ListAssignmentsByUser(r.Context(), userID)
		if err != nil {
			slog.Error("failed to list assignments by user", "user_id", userID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		if assignments == nil {
			assignments = []store.AssignmentResponse{}
		}

		httpx.WriteJSON(w, http.StatusOK, assignments)
	}
}

// HandleListVehicleUsers serves GET /api/v1/admin/vehicles/{id}/users.
func HandleListVehicleUsers(st store.AssignmentListerByVehicle) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vehicleID := r.PathValue("id")
		if err := ValidateVehicleID(vehicleID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		assignments, err := st.ListAssignmentsByVehicle(r.Context(), vehicleID)
		if err != nil {
			slog.Error("failed to list assignments by vehicle", "vehicle_id", vehicleID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		if assignments == nil {
			assignments = []store.AssignmentResponse{}
		}

		httpx.WriteJSON(w, http.StatusOK, assignments)
	}
}
