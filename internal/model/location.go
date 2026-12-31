// Package model holds the records the server's packages share: the location
// report and its checks, users and their roles, trips, API keys, and what text
// Postgres can store. It imports nothing from this module.
package model

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
)

// LocationReport is the JSON payload for incoming location data.
type LocationReport struct {
	VehicleID string `json:"vehicle_id"`
	// TripID is the GTFS trip_id when the driver knows it. Empty when the
	// driver only knows the route; it must never carry a route id.
	TripID string `json:"trip_id"`
	// RouteID is the GTFS route_id. Optional, but the only thing a consumer
	// can match on when TripID is empty.
	RouteID string `json:"route_id"`
	// StartDate is the trip's service date, YYYYMMDD in the agency's local
	// time. Optional; meaningful only alongside TripID or RouteID.
	StartDate string   `json:"start_date"`
	Latitude  float64  `json:"latitude"`
	Longitude float64  `json:"longitude"`
	Bearing   *float64 `json:"bearing,omitempty"`
	Speed     *float64 `json:"speed,omitempty"`
	Accuracy  *float64 `json:"accuracy,omitempty"`
	Timestamp int64    `json:"timestamp"`
	// OccupancyStatus is how full the driver says the vehicle is, one of the
	// occupancyStatuses names. nil when the report does not say.
	OccupancyStatus *string `json:"occupancy_status,omitempty"`
	// Set server-side from JWT; never decoded from JSON.
	DriverID string `json:"-"`
	// VehicleLabel is the vehicles table's label, set server-side by
	// AuthorizeLocation (or GetRecentLocations for the startup seed); never
	// decoded from JSON. Empty when the admin has not given the vehicle one.
	VehicleLabel string `json:"-"`
	// TripStartedAt is when the driver's active trip started, set server-side
	// by AuthorizeLocation; never decoded from JSON. Zero for the startup
	// seed.
	TripStartedAt time.Time `json:"-"`
	// ServerTripID is the database trips.id of the driver's active trip, set
	// server-side by AuthorizeLocation; never decoded from JSON. Zero for
	// startup seeds or direct tracker.Update calls.
	ServerTripID int64 `json:"-"`
	// ReceivedAt is when the server received the report, set by
	// GetRecentLocations for the startup seed; never decoded from JSON. Zero
	// for a live report, which is received now.
	ReceivedAt time.Time `json:"-"`
}

// MaxVehicleIDLength is the longest a vehicle id may be.
const MaxVehicleIDLength = 50

// MaxTripFieldLength caps the trip and route ids in a location report and in
// a trip start, in characters.
const MaxTripFieldLength = 100

// ValidateTripField checks id, the request's field called name.
func ValidateTripField(name, id string) error {
	if err := ValidateStorable(name, id); err != nil {
		return err
	}
	if utf8.RuneCountInString(id) > MaxTripFieldLength {
		return fmt.Errorf("%s must be at most %d characters", name, MaxTripFieldLength)
	}
	return nil
}

// VehicleIDPattern is the characters a vehicle id may use.
var VehicleIDPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// occupancyStatuses are the GTFS-RT OccupancyStatus values a driver may
// report, in the spec's order. NO_DATA_AVAILABLE is left out because leaving
// occupancy_status out already says it, and NOT_BOARDABLE because it describes
// a vehicle that never takes passengers, such as an engine, not how full one is.
var occupancyStatuses = []gtfsrt.VehiclePosition_OccupancyStatus{
	gtfsrt.VehiclePosition_EMPTY,
	gtfsrt.VehiclePosition_MANY_SEATS_AVAILABLE,
	gtfsrt.VehiclePosition_FEW_SEATS_AVAILABLE,
	gtfsrt.VehiclePosition_STANDING_ROOM_ONLY,
	gtfsrt.VehiclePosition_CRUSHED_STANDING_ROOM_ONLY,
	gtfsrt.VehiclePosition_FULL,
	gtfsrt.VehiclePosition_NOT_ACCEPTING_PASSENGERS,
}

// ParseOccupancyStatus returns the occupancyStatuses value named name, which
// must be spelled exactly as GTFS-RT spells it.
func ParseOccupancyStatus(name string) (gtfsrt.VehiclePosition_OccupancyStatus, bool) {
	for _, status := range occupancyStatuses {
		if status.String() == name {
			return status, true
		}
	}
	return 0, false
}

// MaxAccuracy is the coarsest fix, in metres, the server takes from a driver's
// phone: the rider engine's limit (rider.Thresholds.MaxAccuracy). A phone that
// loses its satellites falls back to cell towers and reports an accuracy of
// hundreds of metres. The trip locator allows a fix its own accuracy, so such
// a fix would be placed on the shape and name a stop and a delay for a vehicle
// that may be nowhere near either.
const MaxAccuracy = 100.0

// TooCoarse reports whether r's accuracy is worse than MaxAccuracy. A report
// that gives no accuracy is not too coarse: there is nothing to judge it by.
func (r *LocationReport) TooCoarse() bool {
	return r.Accuracy != nil && *r.Accuracy > MaxAccuracy
}

// MaxTimestampSkew is how far a realtime report's timestamp may be from the
// server's clock, either way.
const MaxTimestampSkew = 5 * time.Minute

// MaxHistoryAge is how old a fix uploaded to POST /api/v1/locations/history
// may be: a phone out of coverage for a whole shift still gets its trail in.
const MaxHistoryAge = 24 * time.Hour

// Validate checks a realtime report, with its timestamp within
// MaxTimestampSkew of now.
func (r *LocationReport) Validate() error {
	return r.ValidateWithin(MaxTimestampSkew)
}

// ValidateWithin is Validate with the timestamp allowed up to maxAge in the
// past. A realtime report gets MaxTimestampSkew either way; a history upload
// (api.HandlePostLocationHistory) is allowed to be older.
func (r *LocationReport) ValidateWithin(maxAge time.Duration) error {
	if r.VehicleID == "" {
		return fmt.Errorf("vehicle_id is required")
	}
	if len(r.VehicleID) > MaxVehicleIDLength {
		return fmt.Errorf("vehicle_id must be at most %d characters", MaxVehicleIDLength)
	}
	if !VehicleIDPattern.MatchString(r.VehicleID) {
		return fmt.Errorf("vehicle_id must contain only alphanumeric characters, dots, hyphens, and underscores")
	}
	if r.Latitude == 0 && r.Longitude == 0 {
		return fmt.Errorf("latitude and longitude cannot both be zero (likely GPS error)")
	}
	if math.IsNaN(r.Latitude) || math.IsInf(r.Latitude, 0) || r.Latitude < -90 || r.Latitude > 90 {
		return fmt.Errorf("latitude must be between -90 and 90")
	}
	if math.IsNaN(r.Longitude) || math.IsInf(r.Longitude, 0) || r.Longitude < -180 || r.Longitude > 180 {
		return fmt.Errorf("longitude must be between -180 and 180")
	}
	if r.Timestamp <= 0 {
		return fmt.Errorf("timestamp must be positive")
	}
	now := time.Now().Unix()
	if r.Timestamp > now+int64(MaxTimestampSkew.Seconds()) {
		return fmt.Errorf("timestamp must be within %d minutes of server time", int(MaxTimestampSkew.Minutes()))
	}
	if r.Timestamp < now-int64(maxAge.Seconds()) {
		if maxAge == MaxTimestampSkew {
			return fmt.Errorf("timestamp must be within %d minutes of server time", int(MaxTimestampSkew.Minutes()))
		}
		return fmt.Errorf("timestamp must be within %s of server time", maxAge)
	}
	if r.Bearing != nil && (math.IsNaN(*r.Bearing) || math.IsInf(*r.Bearing, 0) || *r.Bearing < 0 || *r.Bearing > 360) {
		return fmt.Errorf("bearing must be between 0 and 360 (inclusive)")
	}
	if r.Speed != nil && (math.IsNaN(*r.Speed) || math.IsInf(*r.Speed, 0) || *r.Speed < 0) {
		return fmt.Errorf("speed must be non-negative")
	}
	if r.Accuracy != nil && (math.IsNaN(*r.Accuracy) || math.IsInf(*r.Accuracy, 0) || *r.Accuracy < 0) {
		return fmt.Errorf("accuracy must be non-negative")
	}
	if err := ValidateTripField("trip_id", r.TripID); err != nil {
		return err
	}
	if err := ValidateTripField("route_id", r.RouteID); err != nil {
		return err
	}
	if r.StartDate != "" {
		if !ServiceDatePattern.MatchString(r.StartDate) {
			return fmt.Errorf("start_date must be YYYYMMDD")
		}
		if _, err := time.Parse("20060102", r.StartDate); err != nil {
			return fmt.Errorf("start_date must be a valid YYYYMMDD date")
		}
		if r.TripID == "" && r.RouteID == "" {
			return fmt.Errorf("start_date requires trip_id or route_id")
		}
	}
	if r.OccupancyStatus != nil {
		if _, ok := ParseOccupancyStatus(*r.OccupancyStatus); !ok {
			names := make([]string, len(occupancyStatuses))
			for i, status := range occupancyStatuses {
				names[i] = status.String()
			}
			return fmt.Errorf("occupancy_status must be one of %s", strings.Join(names, ", "))
		}
	}
	return nil
}

// LocationSaver stores a location report.
type LocationSaver interface {
	SaveLocation(ctx context.Context, loc *LocationReport) error
}

// LocationAuthorizer decides whether a driver may publish a report. It returns
// ErrNotAssigned, ErrVehicleInactive, ErrNoActiveTrip or ErrTripMismatch when
// they may not, and sets the report's VehicleLabel when they may.
type LocationAuthorizer interface {
	AuthorizeLocation(ctx context.Context, loc *LocationReport) error
}

// LocationStore is what the location ingest needs: a report is authorized
// before it is saved, so no driver can move a vehicle they are not driving.
type LocationStore interface {
	LocationAuthorizer
	LocationSaver
}

// LocationPoint represents a single persisted location point for history queries.
type LocationPoint struct {
	// ID is the stable database identity of this report. It is zero for points
	// constructed in memory rather than read from the database.
	ID         int64
	Latitude   float64
	Longitude  float64
	Bearing    *float64
	Speed      *float64
	Accuracy   *float64
	Timestamp  int64
	TripID     string
	ReceivedAt time.Time
}
