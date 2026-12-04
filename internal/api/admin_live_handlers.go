package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/feeds"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/golang-jwt/jwt/v5"
)

// ActiveTripLister returns the current active trip for each vehicle that
// has one, keyed by vehicle ID.
type ActiveTripLister interface {
	ListActiveTripsByVehicle(ctx context.Context) (map[string]store.ActiveTripInfo, error)
}

// liveVehicleEntry is the JSON representation of a single vehicle's live
// position, joined with its label and (if any) active trip.
type liveVehicleEntry struct {
	VehicleID  string   `json:"vehicle_id"`
	Label      string   `json:"label"`
	Latitude   float64  `json:"latitude"`
	Longitude  float64  `json:"longitude"`
	Bearing    *float64 `json:"bearing"`
	Speed      *float64 `json:"speed"`
	GtfsTripID string   `json:"gtfs_trip_id"`
	TripDBID   *int64   `json:"trip_db_id"`
	RouteID    *string  `json:"route_id"`
	DriverName *string  `json:"driver_name"`
	// StopID, StopSequence and CurrentStatus are the stop the feed names for
	// the vehicle (feeds.StopStatus), all null when its latest report named none.
	StopID        *string `json:"stop_id"`
	StopSequence  *int    `json:"stop_sequence"`
	CurrentStatus *string `json:"current_status"`
	// ScheduleDeviationS is how far from its timetable the vehicle's latest
	// report put it, in whole seconds, positive late; null when that report
	// did not say (VehicleState.ScheduleDeviation).
	ScheduleDeviationS *int64 `json:"schedule_deviation_s"`
	ReportedAt         int64  `json:"reported_at"`
	UpdatedAt          string `json:"updated_at"` // RFC3339 UTC
}

type liveVehiclesResponse struct {
	Count    int                `json:"count"`
	Vehicles []liveVehicleEntry `json:"vehicles"`
}

// HandleLiveVehicles returns the current positions of all actively-reporting
// vehicles, joined with their DB label (falling back to the vehicle id when
// the vehicle is unknown or has no label) and their current active trip, if
// any.
func HandleLiveVehicles(tracker *tracking.Tracker, vehicles store.VehicleManager, trips ActiveTripLister) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vehicleList, err := vehicles.ListVehicles(r.Context())
		if err != nil {
			slog.Error("failed to list vehicles for live view", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list vehicles"})
			return
		}
		labels := make(map[string]string, len(vehicleList))
		for _, v := range vehicleList {
			labels[v.ID] = v.Label
		}

		activeTrips, err := trips.ListActiveTripsByVehicle(r.Context())
		if err != nil {
			slog.Error("failed to list active trips for live view", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list active trips"})
			return
		}

		active := tracker.ActiveVehicles()
		entries := make([]liveVehicleEntry, 0, len(active))
		for _, state := range active {
			label := cmp.Or(labels[state.VehicleID], state.VehicleID)

			entry := liveVehicleEntry{
				VehicleID:  state.VehicleID,
				Label:      label,
				Latitude:   state.Latitude,
				Longitude:  state.Longitude,
				Bearing:    state.Bearing,
				Speed:      state.Speed,
				GtfsTripID: state.TripID,
				ReportedAt: state.Timestamp,
				UpdatedAt:  state.UpdatedAt.UTC().Format(time.RFC3339),
			}

			if status, ok := feeds.StopStatus(state); ok {
				stopID, sequence, name := state.StopID, state.StopSequence, status.String()
				entry.StopID, entry.StopSequence, entry.CurrentStatus = &stopID, &sequence, &name
			}
			if d := state.ScheduleDeviation; d != nil {
				seconds := int64(d.Round(time.Second) / time.Second)
				entry.ScheduleDeviationS = &seconds
			}

			if trip, ok := activeTrips[state.VehicleID]; ok {
				tripID := trip.TripID
				entry.TripDBID = &tripID
				routeID := trip.RouteID
				entry.RouteID = &routeID
				driverName := trip.DriverName
				entry.DriverName = &driverName
			}

			entries = append(entries, entry)
		}

		sort.Slice(entries, func(i, j int) bool { return entries[i].VehicleID < entries[j].VehicleID })

		httpx.WriteJSON(w, http.StatusOK, liveVehiclesResponse{
			Count:    len(entries),
			Vehicles: entries,
		})
	}
}

// TripTrailStore is the store interface required to serve a single trip's
// summary and location trail, for the admin trip detail/map view.
type TripTrailStore interface {
	GetTripSummary(ctx context.Context, id int64) (*model.TripSummary, error)
	ListTripLocations(ctx context.Context, tripID int64) ([]model.LocationPoint, error)
}

type tripListResponse struct {
	Count   int                 `json:"count"`
	HasMore bool                `json:"has_more"`
	Trips   []model.TripSummary `json:"trips"`
}

// tripTrailPoint is the JSON representation of a single point in a trip's
// location trail. Field names are consumed directly by the admin map JS.
type tripTrailPoint struct {
	Latitude   float64  `json:"latitude"`
	Longitude  float64  `json:"longitude"`
	Bearing    *float64 `json:"bearing"`
	Speed      *float64 `json:"speed"`
	Accuracy   *float64 `json:"accuracy"`
	ReportedAt int64    `json:"reported_at"`
	ReceivedAt string   `json:"received_at"` // RFC3339 UTC
}

type tripTrailResponse struct {
	Trip   model.TripSummary `json:"trip"`
	Points []tripTrailPoint  `json:"points"`
}

// HandleListTrips returns trip summaries for the admin trips list, filtered
// by status/vehicle_id/q and paginated by limit/offset. It fetches limit+1
// rows from the store to detect has_more without a separate count query.
func HandleListTrips(store model.TripLister) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()

		status := query.Get("status")
		if !model.ValidTripStatus(status) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": `status must be "", "active", or "completed"`})
			return
		}

		limit, offset, err := parsePage(query, httpx.DefaultListLimit, httpx.MaxListLimit)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		q := query.Get("q")
		if err := httpx.ValidateListQuery(q); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		// Absent user_id means "all drivers". A present one must be a real
		// users.id, so 0 and negatives are rejected rather than silently
		// collapsing into the no-filter sentinel.
		var userID int64
		if raw := query.Get("user_id"); raw != "" {
			userID, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || userID < 1 {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "user_id must be a positive integer"})
				return
			}
		}

		filter := model.TripFilter{
			Status:    status,
			VehicleID: query.Get("vehicle_id"),
			UserID:    userID,
			Q:         q,
			// Fetch one extra row to detect whether results were truncated at limit.
			Limit:  limit + 1,
			Offset: offset,
		}

		trips, err := store.ListTrips(r.Context(), filter)
		if err != nil {
			slog.Error("failed to list trips", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		hasMore := len(trips) > limit
		if hasMore {
			trips = trips[:limit]
		}
		if trips == nil {
			trips = []model.TripSummary{}
		}

		httpx.WriteJSON(w, http.StatusOK, tripListResponse{
			Count:   len(trips),
			HasMore: hasMore,
			Trips:   trips,
		})
	}
}

// HandleGetTrip returns a single trip's summary for the admin trip detail
// view. It is the trail-free counterpart to HandleTripLocations, so callers
// that only need trip metadata do not pay for up to 10k location points. A
// non-numeric or unknown {id} both produce 404, since neither identifies a
// real trip.
func HandleGetTrip(st store.TripSummaryGetter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "trip not found"})
			return
		}

		trip, err := st.GetTripSummary(r.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrTripNotFound) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "trip not found"})
				return
			}
			slog.Error("failed to get trip summary", "trip_id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		if trip == nil {
			// Defensive: a well-behaved store returns ErrTripNotFound rather
			// than (nil, nil), but guard against it to avoid a nil dereference.
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "trip not found"})
			return
		}

		httpx.WriteJSON(w, http.StatusOK, trip)
	}
}

// HandleAdminEndTrip ends any driver's active trip and returns it. It is for
// a driver locked out by a trip their phone no longer knows about: every new
// start answers 409 until that trip ends. A trip that has already ended is a
// 409 rather than a 404, so a client can tell "already done" from "wrong id".
// An ended trip's vehicle leaves the feed now rather than when its last
// report goes stale.
func HandleAdminEndTrip(st store.TripByIDEnder, tracker *tracking.Tracker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "trip not found"})
			return
		}

		sub := AdminSub(r)
		trip, err := st.EndTripByID(r.Context(), id)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrTripNotFound):
				slog.Warn("admin end trip: no trip with this id", "trip_id", id, "admin_sub", sub)
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "trip not found"})
			case errors.Is(err, store.ErrTripNotActive):
				slog.Warn("admin end trip: trip already ended", "trip_id", id, "admin_sub", sub)
				httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "trip is not active"})
			default:
				slog.Error("failed to end trip by id", "trip_id", id, "admin_sub", sub, "error", err)
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			}
			return
		}

		tracker.Remove(trip.VehicleID)
		slog.Info("admin ended trip", "trip_id", trip.ID, "driver_id", trip.UserID, "vehicle_id", trip.VehicleID, "admin_sub", sub)
		httpx.WriteJSON(w, http.StatusOK, trip)
	}
}

// AdminSub returns the sub claim of the admin making the request, so a log
// line can say who changed something. auth.RequireAuth and requireAdminPage both
// put the claims on the context before an admin handler runs.
func AdminSub(r *http.Request) string {
	claims, _ := r.Context().Value(auth.ClaimsKey).(jwt.MapClaims)
	sub, _ := claims.GetSubject()
	return sub
}

// HandleTripLocations returns a single trip's summary joined with its
// location trail, for the admin trip detail/map view. A non-numeric or
// unknown {id} both produce 404, since neither identifies a real trip.
func HandleTripLocations(st TripTrailStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "trip not found"})
			return
		}

		trip, err := st.GetTripSummary(r.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrTripNotFound) {
				httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "trip not found"})
				return
			}
			slog.Error("failed to get trip summary", "trip_id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		if trip == nil {
			// Defensive: a well-behaved store returns ErrTripNotFound rather
			// than (nil, nil), but guard against it to avoid a nil dereference.
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "trip not found"})
			return
		}

		points, err := st.ListTripLocations(r.Context(), id)
		if err != nil {
			slog.Error("failed to list trip locations", "trip_id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		entries := make([]tripTrailPoint, 0, len(points))
		for _, p := range points {
			entries = append(entries, tripTrailPoint{
				Latitude:   p.Latitude,
				Longitude:  p.Longitude,
				Bearing:    p.Bearing,
				Speed:      p.Speed,
				Accuracy:   p.Accuracy,
				ReportedAt: p.Timestamp,
				ReceivedAt: p.ReceivedAt.UTC().Format(time.RFC3339),
			})
		}

		httpx.WriteJSON(w, http.StatusOK, tripTrailResponse{
			Trip:   *trip,
			Points: entries,
		})
	}
}
