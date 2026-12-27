package api

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

const (
	defaultHistoryLimit = 100
	MaxHistoryLimit     = 1000
)

type locationHistoryResponse struct {
	VehicleID string          `json:"vehicle_id"`
	Count     int             `json:"count"`
	HasMore   bool            `json:"has_more"`
	Locations []locationEntry `json:"locations"`
}

type locationEntry struct {
	Latitude   float64  `json:"latitude"`
	Longitude  float64  `json:"longitude"`
	Bearing    *float64 `json:"bearing"`
	Speed      *float64 `json:"speed"`
	Accuracy   *float64 `json:"accuracy"`
	Timestamp  int64    `json:"timestamp"`
	TripID     string   `json:"trip_id"`
	ReceivedAt string   `json:"received_at"`
}

// HandleGetLocationHistory serves
// GET /api/v1/admin/vehicles/{vehicleID}/locations.
func HandleGetLocationHistory(lister store.LocationHistoryLister, checker store.VehicleChecker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vehicleID := r.PathValue("vehicleID")
		if vehicleID == "" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "vehicle_id is required"})
			return
		}
		if len(vehicleID) > model.MaxVehicleIDLength {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("vehicle_id must be at most %d characters", model.MaxVehicleIDLength)})
			return
		}
		if !model.VehicleIDPattern.MatchString(vehicleID) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "vehicle_id must contain only alphanumeric characters, dots, hyphens, and underscores"})
			return
		}

		q := r.URL.Query()

		to, err := parseOptionalInt64(q.Get("to"), time.Now().Unix())
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "to must be a valid unix timestamp"})
			return
		}
		// Default from relative to to (not now) so a ?to= in the past selects
		// the 24h window ending at to instead of tripping the from > to check.
		from, err := parseOptionalInt64(q.Get("from"), to-86400)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "from must be a valid unix timestamp"})
			return
		}
		if from > to {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "from must be less than or equal to to"})
			return
		}

		limit, err := parseLimit(q, defaultHistoryLimit, MaxHistoryLimit)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		var beforeID int64
		if q.Has("before_id") {
			beforeID, err = strconv.ParseInt(q.Get("before_id"), 10, 64)
			if err != nil || beforeID <= 0 || q.Get("to") == "" {
				httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "before_id requires to and a positive row ID"})
				return
			}
		}

		format := q.Get("format")
		if format == "" {
			format = "json"
		}
		if format != "json" && format != "csv" && format != "geojson" {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "format must be json, csv, or geojson"})
			return
		}

		exists, err := checker.VehicleExists(r.Context(), vehicleID)
		if err != nil {
			slog.Error("failed to check vehicle existence", "vehicle_id", vehicleID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		if !exists {
			httpx.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "vehicle not found"})
			return
		}

		// Fetch one extra row to detect whether results were truncated at limit.
		points, err := lister.GetLocationHistory(r.Context(), vehicleID, from, to, beforeID, limit+1)
		if err != nil {
			slog.Error("failed to get location history", "vehicle_id", vehicleID, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		hasMore := len(points) > limit
		if hasMore {
			points = points[:limit]
			last := points[len(points)-1]
			q.Set("from", strconv.FormatInt(from, 10))
			q.Set("to", strconv.FormatInt(last.Timestamp, 10))
			q.Set("before_id", strconv.FormatInt(last.ID, 10))
			next := url.URL{Path: r.URL.Path, RawQuery: q.Encode()}
			w.Header().Set("Link", "<"+next.RequestURI()+">; rel=\"next\"")
		}

		switch format {
		case "csv":
			writeCSV(w, vehicleID, points, hasMore)
			return
		case "geojson":
			writeLocationGeoJSON(w, vehicleID, points, hasMore)
			return
		}

		entries := make([]locationEntry, 0, len(points))
		for _, p := range points {
			entries = append(entries, locationEntry{
				Latitude:   p.Latitude,
				Longitude:  p.Longitude,
				Bearing:    p.Bearing,
				Speed:      p.Speed,
				Accuracy:   p.Accuracy,
				Timestamp:  p.Timestamp,
				TripID:     p.TripID,
				ReceivedAt: p.ReceivedAt.UTC().Format(time.RFC3339),
			})
		}

		httpx.WriteJSON(w, http.StatusOK, locationHistoryResponse{
			VehicleID: vehicleID,
			Count:     len(entries),
			HasMore:   hasMore,
			Locations: entries,
		})
	}
}

func writeLocationGeoJSON(w http.ResponseWriter, vehicleID string, points []model.LocationPoint, hasMore bool) {
	type geometry struct {
		Type        string     `json:"type"`
		Coordinates [2]float64 `json:"coordinates"`
	}
	type properties struct {
		VehicleID  string   `json:"vehicle_id"`
		Bearing    *float64 `json:"bearing"`
		Speed      *float64 `json:"speed"`
		Accuracy   *float64 `json:"accuracy"`
		Timestamp  int64    `json:"timestamp"`
		TripID     string   `json:"trip_id"`
		ReceivedAt string   `json:"received_at"`
	}
	type feature struct {
		Type       string     `json:"type"`
		Geometry   geometry   `json:"geometry"`
		Properties properties `json:"properties"`
	}
	collection := struct {
		Type     string    `json:"type"`
		Features []feature `json:"features"`
	}{"FeatureCollection", make([]feature, 0, len(points))}
	for _, p := range points {
		collection.Features = append(collection.Features, feature{
			Type:     "Feature",
			Geometry: geometry{Type: "Point", Coordinates: [2]float64{p.Longitude, p.Latitude}},
			Properties: properties{
				VehicleID:  vehicleID,
				Bearing:    p.Bearing,
				Speed:      p.Speed,
				Accuracy:   p.Accuracy,
				Timestamp:  p.Timestamp,
				TripID:     p.TripID,
				ReceivedAt: p.ReceivedAt.UTC().Format(time.RFC3339),
			},
		})
	}
	body, err := json.Marshal(collection)
	if err != nil {
		slog.Error("encode location history GeoJSON", "vehicle_id", vehicleID, "error", err)
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}
	w.Header().Set("Content-Type", "application/geo+json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s_locations.geojson"`, vehicleID))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Has-More", strconv.FormatBool(hasMore))
	if _, err := w.Write(body); err != nil {
		slog.Error("write location history GeoJSON", "vehicle_id", vehicleID, "error", err)
	}
}

// writeCSV reports hasMore in the X-Has-More header, because a CSV body has
// nowhere to carry the has_more field the JSON response has.
func writeCSV(w http.ResponseWriter, vehicleID string, points []model.LocationPoint, hasMore bool) {
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s_locations.csv"`, vehicleID))
	w.Header().Set("X-Has-More", strconv.FormatBool(hasMore))
	w.WriteHeader(http.StatusOK)

	writer := csv.NewWriter(w)

	header := []string{"timestamp", "latitude", "longitude", "bearing", "speed", "accuracy", "trip_id", "received_at"}
	if err := writer.Write(header); err != nil {
		slog.Error("failed to write CSV header", "vehicle_id", vehicleID, "error", err)
		return
	}

	for _, p := range points {
		record := []string{
			strconv.FormatInt(p.Timestamp, 10),
			strconv.FormatFloat(p.Latitude, 'f', -1, 64),
			strconv.FormatFloat(p.Longitude, 'f', -1, 64),
			formatOptionalFloat(p.Bearing),
			formatOptionalFloat(p.Speed),
			formatOptionalFloat(p.Accuracy),
			httpx.CSVText(p.TripID),
			p.ReceivedAt.UTC().Format(time.RFC3339),
		}
		if err := writer.Write(record); err != nil {
			slog.Error("failed to write CSV record", "vehicle_id", vehicleID, "error", err)
			return
		}
	}

	writer.Flush()
	if err := writer.Error(); err != nil {
		slog.Error("failed to flush CSV response", "vehicle_id", vehicleID, "error", err)
	}
}

func formatOptionalFloat(v *float64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

func parseOptionalInt64(s string, defaultVal int64) (int64, error) {
	if s == "" {
		return defaultVal, nil
	}
	return strconv.ParseInt(s, 10, 64)
}

// parsePage reads the limit/offset pair every paginated list endpoint takes,
// bounding limit to [1, maxLimit] and offset to non-negative. The returned
// error is the message the endpoint answers 400 with, so the three lists that
// share this validation cannot drift apart in what they say.
func parsePage(q url.Values, defaultLimit, maxLimit int) (limit, offset int, err error) {
	if limit, err = parseLimit(q, defaultLimit, maxLimit); err != nil {
		return 0, 0, err
	}
	// The stores hand offset to Postgres as an int32; anything larger would
	// wrap rather than page.
	offset, err = httpx.ParseOptionalInt(q.Get("offset"), 0)
	if err != nil || offset < 0 || offset > math.MaxInt32 {
		return 0, 0, errors.New("offset must be a non-negative integer")
	}
	return limit, offset, nil
}

// parseLimit is the limit half of parsePage, for an endpoint that takes no
// offset and so must neither honour nor reject one.
func parseLimit(q url.Values, defaultLimit, maxLimit int) (int, error) {
	limit, err := httpx.ParseOptionalInt(q.Get("limit"), defaultLimit)
	if err != nil || limit < 1 || limit > maxLimit {
		return 0, fmt.Errorf("limit must be between 1 and %d", maxLimit)
	}
	return limit, nil
}
