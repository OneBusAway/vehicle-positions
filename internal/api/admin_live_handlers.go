package api

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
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
	// OccupancyStatus is the driver's latest occupancy choice, null when
	// the report omitted it.
	OccupancyStatus *string `json:"occupancy_status"`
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
	AgencyTag          string `json:"agency_tag"`
}

type liveVehiclesResponse struct {
	Count    int                `json:"count"`
	Vehicles []liveVehicleEntry `json:"vehicles"`
}

// HandleLiveVehicles returns the current positions of all actively-reporting
// vehicles, joined with their DB label (falling back to the vehicle id when
// the vehicle is unknown or has no label) and their current active trip, if
// any.
func HandleLiveVehicles(tracker *tracking.Tracker, vehicles store.VehicleIdentityLister, trips ActiveTripLister) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		active := tracker.ActiveVehicles()
		ids := make([]string, len(active))
		for i, state := range active {
			ids[i] = state.VehicleID
		}
		identities, err := vehicles.ListVehicleIdentities(r.Context(), ids)
		if err != nil {
			slog.Error("failed to list vehicles for live view", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list vehicles"})
			return
		}
		activeTrips, err := trips.ListActiveTripsByVehicle(r.Context())
		if err != nil {
			slog.Error("failed to list active trips for live view", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list active trips"})
			return
		}

		entries := make([]liveVehicleEntry, 0, len(active))
		for _, state := range active {
			identity := identities[state.VehicleID]
			label := cmp.Or(identity.Label, state.VehicleID)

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
				AgencyTag:  identity.AgencyTag,
			}

			if occupancy, ok := model.ParseOccupancyStatus(state.OccupancyStatus); ok {
				name := occupancy.String()
				entry.OccupancyStatus = &name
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

	// Used by the server-rendered admin trip detail page.
	ListTripLocations(ctx context.Context, tripID int64) ([]model.LocationPoint, error)

	ListTripLocationPage(
		ctx context.Context,
		tripID int64,
		after *store.TripLocationCursor,
		limit int,
	) (store.TripLocationPage, error)

	ListTripLocationExport(ctx context.Context, tripID, from, to int64, limit int) ([]model.LocationPoint, error)

	ListTripLocationTimestampCounts(
		ctx context.Context,
		tripID int64,
	) ([]store.TripTimestampCount, error)

	ListTripLocationUpdates(
		ctx context.Context,
		tripID, afterID int64,
		receivedAfter time.Time,
		limit int,
	) (store.TripLocationPage, error)
}

type tripListResponse struct {
	Count   int                 `json:"count"`
	HasMore bool                `json:"has_more"`
	Trips   []model.TripSummary `json:"trips"`
}

// tripTrailPoint is the JSON representation of a single point in a trip's
// location trail. Field names are consumed directly by the admin map JS.
type tripTrailPoint struct {
	ID         int64    `json:"id"`
	Latitude   float64  `json:"latitude"`
	Longitude  float64  `json:"longitude"`
	Bearing    *float64 `json:"bearing"`
	Speed      *float64 `json:"speed"`
	Accuracy   *float64 `json:"accuracy"`
	ReportedAt int64    `json:"reported_at"`
	ReceivedAt string   `json:"received_at"` // RFC3339 UTC
}

type tripTrailPagination struct {
	Limit       int    `json:"limit"`
	HasMore     bool   `json:"has_more"`
	NextCursor  string `json:"next_cursor,omitempty"`
	NextAfterID int64  `json:"next_after_id,omitempty"`
	ServerTime  int64  `json:"server_time"`
}

type tripTrailResponse struct {
	Trip       model.TripSummary   `json:"trip"`
	Points     []tripTrailPoint    `json:"points"`
	Pagination tripTrailPagination `json:"pagination"`
}

const (
	defaultTripTrailPageSize = 1000
	maxTripTrailPageSize     = 1000
)

type tripTrailCursorPayload struct {
	Timestamp  int64     `json:"timestamp"`
	ReceivedAt time.Time `json:"received_at"`
	ID         int64     `json:"id"`
}

func encodeTripTrailCursor(cursor *store.TripLocationCursor) (string, error) {
	body, err := json.Marshal(tripTrailCursorPayload{
		Timestamp: cursor.Timestamp, ReceivedAt: cursor.ReceivedAt.UTC(), ID: cursor.ID,
	})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(body), nil
}

func decodeTripTrailCursor(encoded string) (*store.TripLocationCursor, error) {
	if len(encoded) == 0 || len(encoded) > 512 {
		return nil, errors.New("cursor must be between 1 and 512 characters")
	}
	body, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errors.New("invalid cursor encoding")
	}
	var payload tripTrailCursorPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("invalid cursor payload")
	}
	if payload.Timestamp <= 0 || payload.ID <= 0 || payload.ReceivedAt.IsZero() {
		return nil, errors.New("invalid cursor values")
	}
	return &store.TripLocationCursor{
		Timestamp: payload.Timestamp, ReceivedAt: payload.ReceivedAt, ID: payload.ID,
	}, nil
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

		q := strings.TrimSpace(query.Get("q"))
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

		routeID := strings.TrimSpace(query.Get("route_id"))
		if err := model.ValidateTripField("route_id", routeID); err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		filter := model.TripFilter{
			Status:    status,
			VehicleID: query.Get("vehicle_id"),
			RouteID:   routeID,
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

// parseTripIDParam parses a positive trip ID from {id}, writing a 404 when the
// value is malformed or non-positive so invalid IDs never reach storage.
func parseTripIDParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "trip not found"})
		return 0, false
	}
	return id, true
}

// HandleGetTrip returns a single trip's summary for the admin trip detail
// view. It is the trail-free counterpart to HandleTripLocations, so callers
// that only need trip metadata do not pay for up to 10k location points. A
// non-numeric, non-positive, or unknown {id} produces 404, since none
// identifies a real trip.
func HandleGetTrip(st store.TripSummaryGetter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseTripIDParam(w, r)
		if !ok {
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
		id, ok := parseTripIDParam(w, r)
		if !ok {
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
// location trail, for the admin trip detail/map view. The CSV format exports
// the same eligible points inside an optional timestamp window. A non-numeric,
// non-positive, or unknown {id} produces 404, since none identifies a real
// trip.
func HandleTripLocations(st TripTrailStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseTripIDParam(w, r)
		if !ok {
			return
		}

		limit := defaultTripTrailPageSize
		if raw := r.URL.Query().Get("limit"); raw != "" {
			parsed, parseErr := strconv.Atoi(raw)
			if parseErr != nil || parsed < 1 || parsed > maxTripTrailPageSize {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be between 1 and 1000"})
				return
			}
			limit = parsed
		}

		query := r.URL.Query()
		format := query.Get("format")
		if format != "" && format != "json" && format != "csv" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "format must be json or csv"})
			return
		}
		csvDownload := format == "csv"
		var cursor *store.TripLocationCursor
		var from, to int64
		if csvDownload {
			var fromErr, toErr error
			from, fromErr = parseOptionalInt64(query.Get("from"), 0)
			to, toErr = parseOptionalInt64(query.Get("to"), math.MaxInt64)
			if fromErr != nil || toErr != nil || from < 0 || to < from {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "from and to must be ordered non-negative Unix timestamps"})
				return
			}
			if query.Has("after_id") || query.Get("cursor") != "" {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "CSV downloads use from and to instead of cursor or after_id"})
				return
			}
		}
		var err error
		updateMode := query.Has("after_id")
		afterID := int64(0)
		receivedAfter := time.Now().UTC()
		if updateMode {
			if query.Get("cursor") != "" {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "cursor and after_id cannot be used together"})
				return
			}
			afterID, err = strconv.ParseInt(query.Get("after_id"), 10, 64)
			if err != nil || afterID < 0 {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "after_id must be a non-negative integer"})
				return
			}
			if raw := query.Get("received_after"); raw != "" {
				seconds, parseErr := strconv.ParseInt(raw, 10, 64)
				if parseErr != nil || seconds < 0 {
					httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "received_after must be a non-negative Unix timestamp"})
					return
				}
				receivedAfter = time.Unix(seconds, 0).UTC()
			}
		} else if raw := query.Get("cursor"); raw != "" {
			cursor, err = decodeTripTrailCursor(raw)
			if err != nil {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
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
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "trip not found"})
			return
		}

		if csvDownload {
			points, err := st.ListTripLocationExport(r.Context(), id, from, to, limit+1)
			if err != nil {
				slog.Error("failed to get trip location export", "trip_id", id, "error", err)
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				return
			}
			writeCSV(w, trip.VehicleID, points[:min(limit, len(points))], len(points) > limit)
			return
		}

		var page store.TripLocationPage
		if updateMode {
			page, err = st.ListTripLocationUpdates(r.Context(), id, afterID, receivedAfter, limit)
		} else {
			page, err = st.ListTripLocationPage(r.Context(), id, cursor, limit)
		}
		if err != nil {
			slog.Error("failed to list trip location page", "trip_id", id, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		entries := make([]tripTrailPoint, 0, len(page.Points))
		for _, p := range page.Points {
			entries = append(entries, tripTrailPoint{
				ID:         p.ID,
				Latitude:   p.Latitude,
				Longitude:  p.Longitude,
				Bearing:    p.Bearing,
				Speed:      p.Speed,
				Accuracy:   p.Accuracy,
				ReportedAt: p.Timestamp,
				ReceivedAt: p.ReceivedAt.UTC().Format(time.RFC3339Nano),
			})
		}

		// Return the server's clock with every page. The browser uses this as
		// its received-at watermark rather than trusting its own local clock.
		pagination := tripTrailPagination{
			Limit: limit, HasMore: page.HasMore, ServerTime: time.Now().UTC().Unix(),
		}
		if updateMode {
			pagination.NextAfterID = afterID
			if len(page.Points) > 0 {
				pagination.NextAfterID = page.Points[len(page.Points)-1].ID
			}
		} else if page.HasMore {
			if page.NextCursor == nil {
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "incomplete pagination state"})
				return
			}
			pagination.NextCursor, err = encodeTripTrailCursor(page.NextCursor)
			if err != nil {
				slog.Error("failed to encode trip location cursor", "trip_id", id, "error", err)
				httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
				return
			}
		}
		httpx.WriteJSON(w, http.StatusOK, tripTrailResponse{
			Trip: *trip, Points: entries, Pagination: pagination,
		})
	}
}
