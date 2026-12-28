package model

import (
	"context"
	"regexp"
	"time"
)

// TripSummary is the API representation of a trip for admin listing/detail views.
type TripSummary struct {
	ID           int64      `json:"id"`
	VehicleID    string     `json:"vehicle_id"`
	VehicleLabel string     `json:"vehicle_label"`
	UserID       int64      `json:"user_id"`
	DriverName   string     `json:"driver_name"`
	RouteID      string     `json:"route_id"`
	GtfsTripID   string     `json:"gtfs_trip_id"`
	StartTime    time.Time  `json:"start_time"`
	EndTime      *time.Time `json:"end_time,omitempty"`
	Status       string     `json:"status"`
}

// TripFilter narrows ListTrips results.
type TripFilter struct {
	Status    string // "", "active", "completed"
	VehicleID string // "" = all
	RouteID   string // exact stored GTFS route ID, or "" for all
	UserID    int64  // 0 = all; users.id is a bigserial, so 0 is never a real driver
	Q         string // ILIKE substring on driver name, route_id, gtfs_trip_id
	Limit     int    // callers pass limit+1 to detect hasMore
	Offset    int
	// StartedFrom and StartedThrough are inclusive civil dates stored at
	// midnight UTC. StartDateLocation selects the clock used to read them
	// against trip start times and defaults to UTC.
	StartedFrom       *time.Time
	StartedThrough    *time.Time
	StartDateLocation *time.Location
}

// TripLister lists trip summaries with optional filters, for the admin trips page.
type TripLister interface {
	ListTrips(ctx context.Context, f TripFilter) ([]TripSummary, error)
}

// ValidTripStatus reports whether s is a valid trips status filter value,
// shared by the trips JSON endpoint and the trips admin page.
func ValidTripStatus(s string) bool {
	return s == "" || s == "active" || s == "completed"
}

// ServiceDatePattern is the only shape a client-supplied start_date may take.
var ServiceDatePattern = regexp.MustCompile(`^[0-9]{8}$`)

// GtfsDateLayout is the GTFS calendar date format the schedule index
// takes.
const GtfsDateLayout = "20060102"

// ValidServiceDate reports whether s matches ServiceDatePattern and names a
// real calendar date in GtfsDateLayout.
func ValidServiceDate(s string) bool {
	if !ServiceDatePattern.MatchString(s) {
		return false
	}
	_, err := time.Parse(GtfsDateLayout, s)
	return err == nil
}
