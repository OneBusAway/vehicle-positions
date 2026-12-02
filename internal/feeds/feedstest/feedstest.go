// Package feedstest holds the test fixtures that the tests of the feeds package
// and of internal/app share: a rider estimate to publish, and a check of a feed
// against the GTFS-RT rules the validator holds it to. It is for tests only, the
// way net/http/httptest is for tests of HTTP handlers.
package feedstest

import (
	"fmt"
	"testing"
	"time"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// ValidateFeedCompliance checks a FeedMessage against applicable
// MobilityData GTFS-RT validator rules for VehiclePosition feeds.
// Returns a slice of rule violation strings. Empty = compliant.
//
// Callers typically build a feed via feeds.BuildFeed() and pass the result here.
func ValidateFeedCompliance(t *testing.T, feed *gtfsrt.FeedMessage) []string {
	t.Helper()
	var violations []string

	// E038: valid GTFS-RT version
	if v := feed.Header.GetGtfsRealtimeVersion(); v != "1.0" && v != "2.0" {
		violations = append(violations, "E038: invalid gtfs_realtime_version: "+v)
	}

	// E048: header timestamp required for v2.0
	if feed.Header.Timestamp == nil || *feed.Header.Timestamp == 0 {
		violations = append(violations, "E048: header timestamp missing or zero")
	}

	// E049: incrementality required for v2.0
	if feed.Header.Incrementality == nil {
		violations = append(violations, "E049: incrementality missing")
	}

	headerTs := feed.Header.GetTimestamp()
	now := uint64(time.Now().Unix())
	seenIDs := make(map[string]struct{})
	seenVehicleIDs := make(map[string]string)

	for _, entity := range feed.Entity {
		id := entity.GetId()

		// Unique entity ids (GTFS-RT spec requirement; no numbered rule).
		if _, exists := seenIDs[id]; exists {
			violations = append(violations, fmt.Sprintf("duplicate entity id %q", id))
		}
		seenIDs[id] = struct{}{}

		vp := entity.GetVehicle()
		if vp == nil {
			continue
		}

		// W002: vehicle.id populated
		vehicleID := vp.GetVehicle().GetId()
		if vehicleID == "" {
			violations = append(violations, fmt.Sprintf("W002: vehicle.id empty for entity %q", id))
		} else {
			// E052: vehicle.id must be unique across the feed — two entities
			// describing the same vehicle at once is the error MobilityData
			// names. Driver ids cannot contain ":" (model.VehicleIDPattern), and
			// rider ids carry the trip and the start date, so the two halves
			// of the feed cannot collide.
			if prev, exists := seenVehicleIDs[vehicleID]; exists {
				violations = append(violations, fmt.Sprintf("E052: vehicle.id %q not unique (entities %q and %q)", vehicleID, prev, id))
			}
			seenVehicleIDs[vehicleID] = id
		}

		// W001: timestamp populated
		entityTs := vp.GetTimestamp()
		if entityTs == 0 {
			violations = append(violations, fmt.Sprintf("W001: timestamp zero for entity %q", id))
		}

		// E001: POSIX seconds (not milliseconds)
		if entityTs > 10_000_000_000 {
			violations = append(violations, fmt.Sprintf("E001: timestamp looks like ms for entity %q", id))
		}

		// E012: header timestamp >= entity timestamp
		if entityTs > headerTs {
			violations = append(violations, fmt.Sprintf("E012: entity %q ts %d > header ts %d", id, entityTs, headerTs))
		}

		// E050: not >60s in future
		if entityTs > now+60 {
			violations = append(violations, fmt.Sprintf("E050: entity %q timestamp >60s in future", id))
		}

		pos := vp.GetPosition()
		if pos != nil {
			// E026: valid WGS84 coordinates
			if lat := pos.GetLatitude(); lat < -90 || lat > 90 {
				violations = append(violations, fmt.Sprintf("E026: latitude %f out of range for %q", lat, id))
			}
			if lon := pos.GetLongitude(); lon < -180 || lon > 180 {
				violations = append(violations, fmt.Sprintf("E026: longitude %f out of range for %q", lon, id))
			}

			// E027: bearing 0..360 (inclusive per MobilityData E027 rule).
			// Bearing is optional; feeds.BuildFeed() leaves pos.Bearing nil when the
			// source vehicle has no bearing, so the nil guard is required.
			if pos.Bearing != nil {
				if b := pos.GetBearing(); b < 0 || b > 360 {
					violations = append(violations, fmt.Sprintf("E027: bearing %f out of range for %q", b, id))
				}
			}

			// Speed non-negative (no formal validator rule number).
			if pos.Speed != nil && pos.GetSpeed() < 0 {
				violations = append(violations, fmt.Sprintf("speed: must be non-negative for entity %q", id))
			}
		}

		// E039: no is_deleted in FULL_DATASET
		if entity.IsDeleted != nil && *entity.IsDeleted {
			violations = append(violations, fmt.Sprintf("E039: is_deleted set for %q", id))
		}

		// Project rule: a TripDescriptor must identify something. A descriptor
		// with neither trip_id nor route_id is unmatchable by any consumer.
		if trip := vp.GetTrip(); trip != nil {
			if trip.GetTripId() == "" && trip.GetRouteId() == "" {
				violations = append(violations, fmt.Sprintf("entity %s: TripDescriptor has neither trip_id nor route_id", id))
			}
			if sd := trip.GetStartDate(); sd != "" && !model.ServiceDatePattern.MatchString(sd) {
				violations = append(violations, fmt.Sprintf("entity %s: start_date %q is not YYYYMMDD", id, sd))
			}
			// W009, for the descriptors that name a trip. A route-only one
			// names no trip instance to be SCHEDULED against, so it still
			// gets W009 from the real validator, alongside W006.
			if trip.GetTripId() != "" && trip.ScheduleRelationship == nil {
				violations = append(violations, fmt.Sprintf("W009: schedule_relationship not populated for entity %q", id))
			}
		}

		// Project rules: current_stop_sequence indexes the trip's stop_times,
		// so without a trip_id no consumer can tell which stop it names, and
		// gtfs-realtime.proto ignores current_status without it.
		if vp.CurrentStopSequence != nil && vp.GetTrip().GetTripId() == "" {
			violations = append(violations, fmt.Sprintf("entity %s: current_stop_sequence without a trip_id", id))
		}
		if vp.CurrentStatus != nil && vp.CurrentStopSequence == nil {
			violations = append(violations, fmt.Sprintf("entity %s: current_status without current_stop_sequence", id))
		}
	}

	// E050: header timestamp not >60s in future
	if headerTs > now+60 {
		violations = append(violations, "E050: header timestamp >60s in future")
	}

	return violations
}

// SampleEstimate is a rider estimate of T1 on 2026-09-02, heading to ST2,
// made five seconds ago.
func SampleEstimate() rider.TripEstimate {
	speed := 8.5
	return rider.TripEstimate{
		Key: rider.TripKey{TripID: "T1", StartDate: "20260902"}, RouteID: "R1",
		Pos: rider.LatLon{Lat: 47.6045, Lon: -122.33}, Bearing: 12, Speed: &speed,
		Timestamp: time.Now().Add(-5 * time.Second), StopID: "ST2", StopSequence: 2, Riders: 2,
	}
}
