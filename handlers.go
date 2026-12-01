package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	gtfsrt "github.com/OneBusAway/go-gtfs/proto"
	"github.com/OneBusAway/vehicle-positions/rider"
	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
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
	// ReceivedAt is when the server received the report, set by
	// GetRecentLocations for the startup seed; never decoded from JSON. Zero
	// for a live report, which is received now.
	ReceivedAt time.Time `json:"-"`
}

const maxVehicleIDLength = 50

// maxTripFieldLength caps the trip and route ids in a location report and in
// a trip start, in characters.
const maxTripFieldLength = 100

// validateTripField checks id, the request's field called name.
func validateTripField(name, id string) error {
	if err := validateStorable(name, id); err != nil {
		return err
	}
	if utf8.RuneCountInString(id) > maxTripFieldLength {
		return fmt.Errorf("%s must be at most %d characters", name, maxTripFieldLength)
	}
	return nil
}

var vehicleIDPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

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

// parseOccupancyStatus returns the occupancyStatuses value named name, which
// must be spelled exactly as GTFS-RT spells it.
func parseOccupancyStatus(name string) (gtfsrt.VehiclePosition_OccupancyStatus, bool) {
	for _, status := range occupancyStatuses {
		if status.String() == name {
			return status, true
		}
	}
	return 0, false
}

const maxTimestampSkew = 5 * time.Minute

func (r *LocationReport) validate() error {
	return r.validateWithin(maxTimestampSkew)
}

// validateWithin is validate with the timestamp allowed up to maxAge in the
// past. A realtime report gets maxTimestampSkew either way; a history upload
// (handlePostLocationHistory) is allowed to be older.
func (r *LocationReport) validateWithin(maxAge time.Duration) error {
	if r.VehicleID == "" {
		return fmt.Errorf("vehicle_id is required")
	}
	if len(r.VehicleID) > maxVehicleIDLength {
		return fmt.Errorf("vehicle_id must be at most %d characters", maxVehicleIDLength)
	}
	if !vehicleIDPattern.MatchString(r.VehicleID) {
		return fmt.Errorf("vehicle_id must contain only alphanumeric characters, dots, hyphens, and underscores")
	}
	if r.Latitude == 0 && r.Longitude == 0 {
		return fmt.Errorf("latitude and longitude cannot both be zero (likely GPS error)")
	}
	if r.Latitude < -90 || r.Latitude > 90 {
		return fmt.Errorf("latitude must be between -90 and 90")
	}
	if r.Longitude < -180 || r.Longitude > 180 {
		return fmt.Errorf("longitude must be between -180 and 180")
	}
	if r.Timestamp <= 0 {
		return fmt.Errorf("timestamp must be positive")
	}
	now := time.Now().Unix()
	if r.Timestamp > now+int64(maxTimestampSkew.Seconds()) {
		return fmt.Errorf("timestamp must be within %d minutes of server time", int(maxTimestampSkew.Minutes()))
	}
	if r.Timestamp < now-int64(maxAge.Seconds()) {
		if maxAge == maxTimestampSkew {
			return fmt.Errorf("timestamp must be within %d minutes of server time", int(maxTimestampSkew.Minutes()))
		}
		return fmt.Errorf("timestamp must be within %s of server time", maxAge)
	}
	if r.Bearing != nil && (*r.Bearing < 0 || *r.Bearing > 360) {
		return fmt.Errorf("bearing must be between 0 and 360 (inclusive)")
	}
	if r.Speed != nil && *r.Speed < 0 {
		return fmt.Errorf("speed must be non-negative")
	}
	if err := validateTripField("trip_id", r.TripID); err != nil {
		return err
	}
	if err := validateTripField("route_id", r.RouteID); err != nil {
		return err
	}
	if r.StartDate != "" {
		if !serviceDatePattern.MatchString(r.StartDate) {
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
		if _, ok := parseOccupancyStatus(*r.OccupancyStatus); !ok {
			names := make([]string, len(occupancyStatuses))
			for i, status := range occupancyStatuses {
				names[i] = status.String()
			}
			return fmt.Errorf("occupancy_status must be one of %s", strings.Join(names, ", "))
		}
	}
	return nil
}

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

func handlePostLocation(store LocationStore, tracker *Tracker, rl *VehicleRateLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || !strings.EqualFold(mediaType, "application/json") {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)

		var loc LocationReport
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&loc); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
			return
		}
		if err := decoder.Decode(new(json.RawMessage)); err == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: request body must contain a single JSON object and no trailing data"})
			return
		} else if err != io.EOF {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
			return
		}

		// Drivers type these ids. A stray space publishes an id no GTFS
		// consumer can match, and a whitespace-only one would publish an
		// empty-looking TripDescriptor and satisfy start_date's "requires
		// trip_id or route_id" check without either.
		loc.TripID = strings.TrimSpace(loc.TripID)
		loc.RouteID = strings.TrimSpace(loc.RouteID)

		if err := loc.validate(); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		claims, ok := r.Context().Value(claimsKey).(jwt.MapClaims)
		if !ok {
			slog.Warn("handlePostLocation: JWT claims missing from context")
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		sub, ok := claims["sub"].(string)
		if !ok || sub == "" {
			slog.Warn("handlePostLocation: JWT sub claim missing or not a string")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token: missing subject"})
			return
		}
		loc.DriverID = sub
		if !rl.Allow(loc.DriverID) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded: at most one location report per 5 seconds per driver, on average"})
			return
		}

		// Taken before the check, so a deactivation that lands while this
		// report is being authorized and saved still keeps it out of the feed.
		authorizedAt := time.Now()
		if err := store.AuthorizeLocation(r.Context(), &loc); err != nil {
			switch {
			case errors.Is(err, ErrNotAssigned):
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "driver is not assigned to this vehicle"})
			case errors.Is(err, ErrVehicleInactive):
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "vehicle is inactive"})
			case errors.Is(err, ErrNoActiveTrip):
				writeJSON(w, http.StatusConflict, map[string]string{"error": "driver has no active trip on this vehicle"})
			case errors.Is(err, ErrTripMismatch):
				writeJSON(w, http.StatusConflict, map[string]string{"error": "trip_id or route_id does not match the driver's active trip"})
			default:
				slog.Error("failed to authorize location", "vehicle_id", loc.VehicleID, "error", err)
				writeReportFailure(w, err, "failed to authorize location")
			}
			return
		}

		if err := store.SaveLocation(r.Context(), &loc); err != nil {
			slog.Error("failed to save location", "vehicle_id", loc.VehicleID, "error", err)
			writeReportFailure(w, err, "failed to save location")
			return
		}

		if !tracker.UpdateAuthorized(&loc, authorizedAt) {
			slog.Info("vehicle removed while its report was processed; not publishing it", "vehicle_id", loc.VehicleID)
		}

		writeJSON(w, http.StatusCreated, map[string]string{"status": "ok"})
	}
}

// estimateSource supplies the rider-reported trip estimates that the feed
// merges alongside driver-reported positions. A server with rider mode off
// supplies riderOff, which has none, so the feed never has to ask.
type estimateSource interface {
	Estimates(now time.Time) []rider.TripEstimate
}

func handleGetFeed(tracker *Tracker, estimates estimateSource) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var (
			vehicles []*VehicleState
			ests     []rider.TripEstimate
		)
		// source selects which half of the feed to publish; an unrecognised
		// value matches neither half and is rejected rather than served empty.
		source := r.URL.Query().Get("source")
		wantDriver := source == "" || source == "all" || source == "driver"
		wantRider := source == "" || source == "all" || source == "rider"
		if !wantDriver && !wantRider {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid source"})
			return
		}
		if wantDriver {
			vehicles = tracker.ActiveVehicles()
		}
		if wantRider {
			ests = estimates.Estimates(time.Now())
		}
		writeFeed(w, r, buildFeed(vehicles, ests))
	}
}

// writeFeed answers a GTFS-RT feed request with feed: protobuf, or with
// ?format=json the protojson encoding for reading by hand. Both feeds answer
// through it.
func writeFeed(w http.ResponseWriter, r *http.Request, feed *gtfsrt.FeedMessage) {
	if r.URL.Query().Get("format") == "json" {
		data, err := protojson.Marshal(feed)
		if err != nil {
			slog.Error("failed to marshal feed", "path", r.URL.Path, "format", "json", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to marshal feed"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(data); err != nil {
			slog.Error("failed to write response", "path", r.URL.Path, "format", "json", "error", err)
		}
		return
	}

	data, err := proto.Marshal(feed)
	if err != nil {
		slog.Error("failed to marshal feed", "path", r.URL.Path, "format", "protobuf", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to marshal feed"})
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	if _, err := w.Write(data); err != nil {
		slog.Error("failed to write response", "path", r.URL.Path, "format", "protobuf", "error", err)
	}
}

// feedClock holds one feed's timestamps to the validator's rules, the same
// way in both feeds: no entity timestamp more than 60 s after the feed's own
// time (E050), and a header timestamp no older than any entity's (E012).
type feedClock struct {
	// limit is the latest timestamp an entity may carry. validate() accepts
	// reports up to maxTimestampSkew ahead so a phone with a fast clock is not
	// refused, so the feed caps them here instead.
	limit  uint64
	header uint64
}

func newFeedClock(now time.Time) *feedClock {
	unix := uint64(now.Unix())
	return &feedClock{limit: unix + 60, header: unix}
}

// vehicleTimestamp is the timestamp a feed publishes for a driver vehicle:
// its latest report's, capped at limit. ok is false, and the vehicle is left
// out, when that timestamp is not positive.
func (c *feedClock) vehicleTimestamp(v *VehicleState) (ts uint64, ok bool) {
	if v.Timestamp <= 0 {
		slog.Warn("skipping vehicle with non-positive timestamp", "vehicle_id", v.VehicleID, "timestamp", v.Timestamp)
		return 0, false
	}
	ts = min(uint64(v.Timestamp), c.limit)
	c.include(ts)
	return ts, true
}

// include keeps the header timestamp at or after ts.
func (c *feedClock) include(ts uint64) {
	c.header = max(c.header, ts)
}

// message is a full GTFS-RT 2.0 dataset of entities, stamped with the header
// timestamp.
func (c *feedClock) message(entities []*gtfsrt.FeedEntity) *gtfsrt.FeedMessage {
	return &gtfsrt.FeedMessage{
		Header: &gtfsrt.FeedHeader{
			GtfsRealtimeVersion: proto.String("2.0"),
			Incrementality:      gtfsrt.FeedHeader_FULL_DATASET.Enum(),
			Timestamp:           proto.Uint64(c.header),
		},
		Entity: entities,
	}
}

func buildFeed(vehicles []*VehicleState, estimates []rider.TripEstimate) *gtfsrt.FeedMessage {
	clock := newFeedClock(time.Now())

	var entities []*gtfsrt.FeedEntity
	for _, v := range vehicles {
		ts, ok := clock.vehicleTimestamp(v)
		if !ok {
			continue
		}

		position := &gtfsrt.Position{
			Latitude:  proto.Float32(float32(v.Latitude)),
			Longitude: proto.Float32(float32(v.Longitude)),
		}
		if v.Bearing != nil {
			position.Bearing = proto.Float32(float32(*v.Bearing))
		}
		if v.Speed != nil {
			position.Speed = proto.Float32(float32(*v.Speed))
		}

		entity := &gtfsrt.FeedEntity{
			Id: proto.String(v.VehicleID),
			Vehicle: &gtfsrt.VehiclePosition{
				Vehicle:   vehicleDescriptor(v),
				Position:  position,
				Timestamp: proto.Uint64(ts),
			},
		}

		entity.Vehicle.Trip = driverTrip(v)
		// Placed when the report was accepted (Tracker.UpdateAuthorized); the
		// feed only reads it.
		if status, ok := stopStatus(v); ok {
			entity.Vehicle.StopId = proto.String(v.StopID)
			entity.Vehicle.CurrentStopSequence = proto.Uint32(uint32(v.StopSequence))
			entity.Vehicle.CurrentStatus = status.Enum()
		}
		// Unset when the vehicle's latest report did not say how full it is.
		if occupancy, ok := parseOccupancyStatus(v.OccupancyStatus); ok {
			entity.Vehicle.OccupancyStatus = occupancy.Enum()
		}
		entities = append(entities, entity)
	}

	for _, est := range estimates {
		ts := est.Timestamp.Unix()
		if ts <= 0 {
			slog.Warn("buildFeed: skipping rider estimate with non-positive timestamp",
				"trip_id", est.Key.TripID, "start_date", est.Key.StartDate, "timestamp", ts)
			continue
		}
		clock.include(uint64(ts))
		entities = append(entities, riderEntity(est))
	}

	return clock.message(entities)
}

// driverTrip is the TripDescriptor of a driver vehicle's trip, nil when its
// latest report named neither a trip nor a route. Both feeds describe the
// vehicle's trip with it, so a consumer pairing a trip update with a position
// finds the same trip in each.
func driverTrip(v *VehicleState) *gtfsrt.TripDescriptor {
	if v.TripID == "" && v.RouteID == "" {
		return nil
	}
	trip := &gtfsrt.TripDescriptor{}
	// A trip_id was checked against the schedule when its trip was
	// started, so it names a trip in the schedule. A route-only report
	// names no trip instance, so it claims no relationship to one.
	if v.TripID != "" {
		trip.TripId = proto.String(v.TripID)
		trip.ScheduleRelationship = scheduleRelationship(v.FrequencyBased)
		if v.StartTime != "" {
			trip.StartTime = proto.String(v.StartTime)
		}
	}
	if v.RouteID != "" {
		trip.RouteId = proto.String(v.RouteID)
	}
	// A run's start_time needs its start_date, so a report that gave
	// none is published with the one the start_time counts from.
	if startDate := cmp.Or(v.StartDate, v.StartTimeDate); startDate != "" {
		trip.StartDate = proto.String(startDate)
	}
	return trip
}

// vehicleDescriptor identifies a driver-reported vehicle. label is the
// user-visible name a rider matches against the vehicle in front of them, so a
// vehicle the admin has not labelled leaves it unset rather than publishing an
// empty name or repeating the id.
func vehicleDescriptor(v *VehicleState) *gtfsrt.VehicleDescriptor {
	d := &gtfsrt.VehicleDescriptor{Id: proto.String(v.VehicleID)}
	if label := strings.TrimSpace(v.VehicleLabel); label != "" {
		d.Label = proto.String(label)
	}
	return d
}

// scheduleRelationship is how a trip in the schedule relates to it. A trip
// run by headway has no timetable to keep: the GTFS-RT spec makes it
// UNSCHEDULED, and the MobilityData validator rejects SCHEDULED on one (E013).
func scheduleRelationship(frequencyBased bool) *gtfsrt.TripDescriptor_ScheduleRelationship {
	if frequencyBased {
		return gtfsrt.TripDescriptor_UNSCHEDULED.Enum()
	}
	return gtfsrt.TripDescriptor_SCHEDULED.Enum()
}

// stopStatus is the current_status of a driver vehicle at its stop: STOPPED_AT
// or IN_TRANSIT_TO, and false when its latest report named no stop. The feed
// and the admin live view both read it, so they cannot disagree.
func stopStatus(v *VehicleState) (gtfsrt.VehiclePosition_VehicleStopStatus, bool) {
	switch {
	case v.StopID == "":
		return 0, false
	case v.StoppedAt:
		return gtfsrt.VehiclePosition_STOPPED_AT, true
	default:
		return gtfsrt.VehiclePosition_IN_TRANSIT_TO, true
	}
}

// riderEntity renders one rider-consensus trip estimate as a FeedEntity. The
// "rider:" prefixes keep these ids from colliding with driver-reported
// vehicles, and the label marks the position as rider-reported for consumers.
// vehicle.id repeats the entity id (trip, start date and, for a run of a trip
// in frequencies.txt, start time) rather than the trip id alone: the same trip
// running on two service dates, or twice on one, is two vehicles, and E052
// requires vehicle.id to be unique across the feed.
func riderEntity(est rider.TripEstimate) *gtfsrt.FeedEntity {
	position := &gtfsrt.Position{
		Latitude:  proto.Float32(float32(est.Pos.Lat)),
		Longitude: proto.Float32(float32(est.Pos.Lon)),
		Bearing:   proto.Float32(float32(est.Bearing)),
	}
	if est.Speed != nil {
		position.Speed = proto.Float32(float32(*est.Speed))
	}

	trip := &gtfsrt.TripDescriptor{
		TripId:               proto.String(est.Key.TripID),
		StartDate:            proto.String(est.Key.StartDate),
		ScheduleRelationship: scheduleRelationship(est.FrequencyBased),
	}
	if est.StartTime != "" {
		trip.StartTime = proto.String(est.StartTime)
	}
	if est.RouteID != "" {
		trip.RouteId = proto.String(est.RouteID)
	}

	id := riderEntityID(est)
	vp := &gtfsrt.VehiclePosition{
		Vehicle: &gtfsrt.VehicleDescriptor{
			Id:    proto.String(id),
			Label: proto.String("Rider-reported"),
		},
		Trip:      trip,
		Position:  position,
		Timestamp: proto.Uint64(uint64(est.Timestamp.Unix())),
	}
	if est.StopID != "" {
		vp.StopId = proto.String(est.StopID)
		vp.CurrentStopSequence = proto.Uint32(uint32(est.StopSequence))
		vp.CurrentStatus = gtfsrt.VehiclePosition_IN_TRANSIT_TO.Enum()
	}

	return &gtfsrt.FeedEntity{
		Id:      proto.String(id),
		Vehicle: vp,
	}
}

// riderEntityID is the feed id of a rider-reported trip instance, used both as
// the FeedEntity id and as vehicle.id. A trip in frequencies.txt runs many
// times on one service day, and its runs' start times tell them apart, as
// GTFS-RT's trip_id, start_date and start_time do.
func riderEntityID(est rider.TripEstimate) string {
	id := "rider:" + est.Key.TripID + ":" + est.Key.StartDate
	if est.StartTime != "" {
		id += ":" + est.StartTime
	}
	return id
}

type adminStatusResponse struct {
	Status               string     `json:"status"`
	UptimeSeconds        int64      `json:"uptime_seconds"`
	ActiveVehicles       int        `json:"active_vehicles"`
	TotalVehiclesTracked int        `json:"total_vehicles_tracked"`
	LastUpdate           *time.Time `json:"last_update,omitempty"`
}

type HealthChecker interface {
	Ping(ctx context.Context) error
}

type readinessResponse struct {
	Status string `json:"status"`
}

func handleReadiness(checker HealthChecker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if err := checker.Ping(ctx); err != nil {
			slog.Warn("readiness check failed", "error", err)
			writeJSON(w, http.StatusServiceUnavailable, readinessResponse{Status: "degraded"})
			return
		}

		writeJSON(w, http.StatusOK, readinessResponse{Status: "ok"})
	}
}

func handleAdminStatus(tracker *Tracker, startTime time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ts := tracker.Status()
		writeJSON(w, http.StatusOK, adminStatusResponse{
			Status:               "ok",
			UptimeSeconds:        int64(time.Since(startTime).Seconds()),
			ActiveVehicles:       ts.ActiveVehicles,
			TotalVehiclesTracked: ts.TotalVehiclesTracked,
			LastUpdate:           ts.LastUpdate,
		})
	}
}

const (
	// defaultListLimit and maxListLimit bound the limit query param on the
	// admin vehicle and user list endpoints, mirroring
	// defaultTripListLimit/maxTripListLimit (admin_live_handlers.go) so every
	// admin list endpoint bounds a page the same way.
	defaultListLimit = 50
	maxListLimit     = 200

	// maxListOffset is the largest offset those endpoints accept: the paged
	// queries take an int32 offset, and a larger value would wrap negative
	// and be rejected by Postgres as a 500 instead of a 400.
	maxListOffset = math.MaxInt32
)

// parseListPageParams reads the limit/offset paging params shared by the
// admin list endpoints. It writes the 400 response itself and reports
// ok=false, so callers return without repeating the error handling.
func parseListPageParams(w http.ResponseWriter, r *http.Request) (limit, offset int, ok bool) {
	q := r.URL.Query()

	limit, err := parseOptionalInt(q.Get("limit"), defaultListLimit)
	if err != nil || limit < 1 || limit > maxListLimit {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("limit must be between 1 and %d", maxListLimit)})
		return 0, 0, false
	}

	offset, err = parseOptionalInt(q.Get("offset"), 0)
	if err != nil || offset < 0 || offset > maxListOffset {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("offset must be between 0 and %d", maxListOffset)})
		return 0, 0, false
	}

	return limit, offset, true
}

// validateListQuery checks the free-text search param shared by the admin
// list endpoints. An unbounded search string is a cheap way to make Postgres
// do expensive substring work on an admin endpoint, so q is capped at the
// same maxFieldLength the write paths already enforce.
func validateListQuery(q string) error {
	if utf8.RuneCountInString(q) > maxFieldLength {
		return fmt.Errorf("q must be at most %d characters", maxFieldLength)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("failed to write JSON response", "error", err)
	}
}
