package api

import (
	"log/slog"
	"net/http"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// HandleListMyVehicles returns the calling driver's assigned, active vehicles.
// Unlike the admin listing (HandleListUserVehicles), the user ID comes from the
// JWT claims, so any authenticated driver can call it — no admin role required.
func HandleListMyVehicles(st store.DriverVehicleLister) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, claimsErr := auth.UserIDFromClaims(r)
		if claimsErr != nil {
			slog.Warn("handleListMyVehicles: invalid claims", "error", claimsErr)
			httpx.WriteJSON(w, claimsErr.Status, map[string]string{"error": claimsErr.Error()})
			return
		}

		vehicles, err := st.ListActiveVehiclesByUser(r.Context(), userID)
		if err != nil {
			slog.Error("failed to list driver vehicles", "user_id", userID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		if vehicles == nil {
			vehicles = []store.VehicleResponse{}
		}

		httpx.WriteJSON(w, http.StatusOK, vehicles)
	}
}
