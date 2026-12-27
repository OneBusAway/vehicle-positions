package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

const (
	// defaultRiderRideListLimit and maxRiderRideListLimit bound one page of the
	// admin rides list.
	defaultRiderRideListLimit = 50
	maxRiderRideListLimit     = 200
)

// riderRideStatuses are the ride statuses the admin list may be filtered by.
// They are the only two a stored ride ever has.
var riderRideStatuses = map[string]bool{"active": true, "ended": true}

// IsRiderRideStatus reports whether s is a status the admin ride list may be
// filtered by. The Rider mode page asks it of its filter, as the JSON list
// does, so the two accept the same statuses.
func IsRiderRideStatus(s string) bool { return riderRideStatuses[s] }

// RiderStatusProvider is the rider subsystem's own account of itself, as the
// admin status endpoint needs it. *RiderService implements it, and RiderOff
// stands in for it when rider mode is off.
type RiderStatusProvider interface {
	RiderStatus(ctx context.Context) (RiderStatusResponse, error)
}

// RiderOff stands in for the rider service when rider mode is off: it has no
// estimates to contribute to the feed, and reports itself as disabled. It
// exists so the handlers never have to ask whether rider mode is on — being
// off is just another answer, given by a value rather than by a nil check.
type RiderOff struct{}

// Estimates: a server with no rider engine has no rider-derived positions.
func (RiderOff) Estimates(time.Time) []rider.TripEstimate { return nil }

// RiderStatus: the zero RiderStatusResponse is exactly {"enabled":false}.
func (RiderOff) RiderStatus(context.Context) (RiderStatusResponse, error) {
	return RiderStatusResponse{}, nil
}

// TripNow: with rider mode off, no rider counts towards any trip.
func (RiderOff) TripNow(rider.TripKey) (bool, int) { return false, 0 }

// RiderStatusResponse is GET /api/v1/admin/rider/status. Everything past
// Enabled is absent when rider mode is off, so the disabled answer is exactly
// {"enabled":false}.
type RiderStatusResponse struct {
	Enabled      bool              `json:"enabled"`
	GTFS         *RiderGTFSStatus  `json:"gtfs,omitempty"`
	TrustedFeeds []RiderFeedStatus `json:"trusted_feeds,omitempty"`
	Riders       *RiderTierCounts  `json:"riders,omitempty"`
	Rides        *RiderRideCounts  `json:"rides,omitempty"`
}

// RiderGTFSStatus describes the schedule snapshot the rider engine is matching
// against.
type RiderGTFSStatus struct {
	// Source is GTFS_STATIC_URL as rider.ShownGTFSSource shows it.
	Source   string `json:"source"`
	LoadedAt string `json:"loaded_at"` // RFC3339 UTC
	Trips    int    `json:"trips"`
	Shapes   int    `json:"shapes"`
	Timezone string `json:"timezone"`
}

// RiderFeedStatus is one configured trusted feed's health.
type RiderFeedStatus struct {
	// URL is the feed's address as rider.ShownFeedURL shows it.
	URL             string `json:"url"`
	LastSuccess     string `json:"last_success"` // RFC3339 UTC, "" if never
	LastError       string `json:"last_error"`
	SourceTimestamp string `json:"source_timestamp,omitempty"`
	Entities        int    `json:"entities"`
}

// RiderTierCounts is how the registered riders divide by reputation.
type RiderTierCounts struct {
	Total   int `json:"total"`
	Trusted int `json:"trusted"`
	Blocked int `json:"blocked"`
}

// RiderRideCounts is what the aggregator is holding right now: rides in
// progress, and the trips their riders are actually positioning.
type RiderRideCounts struct {
	Active      int `json:"active"`
	Publishable int `json:"publishable"`
}

// adminRideEntry is one ride in the admin list.
type adminRideEntry struct {
	ID                 string  `json:"id"`
	RiderID            string  `json:"rider_id"`
	TripID             string  `json:"trip_id"`
	StartDate          string  `json:"start_date"`
	RouteID            string  `json:"route_id"`
	State              string  `json:"state"`
	Corroborated       bool    `json:"corroborated"`
	Status             string  `json:"status"`
	EndReason          string  `json:"end_reason"`
	PointsTotal        int     `json:"points_total"`
	PointsMatched      int     `json:"points_matched"`
	PointsCorroborated int     `json:"points_corroborated"`
	StartedAt          string  `json:"started_at"` // RFC3339 UTC
	EndedAt            *string `json:"ended_at"`   // RFC3339 UTC, null while active
}

type adminRidesResponse struct {
	Count   int              `json:"count"`
	HasMore bool             `json:"has_more"`
	Rides   []adminRideEntry `json:"rides"`
}

// HandleRiderAdminStatus reports the rider subsystem's health. Rider mode
// being off is a fact about the server rather than an error, and RiderOff
// reports it: the answer either way is 200 with the provider's own account.
func HandleRiderAdminStatus(p RiderStatusProvider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		status, err := p.RiderStatus(r.Context())
		if err != nil {
			slog.Error("failed to build rider status", "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, status)
	}
}

// HandleRiderAdminRides lists rides by status, newest first. It fetches
// limit+1 rows so has_more is known without a second count query.
func HandleRiderAdminRides(store store.RideLister) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()

		status := q.Get("status")
		if status == "" {
			status = "active"
		}
		if !IsRiderRideStatus(status) {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": `status must be "active" or "ended"`})
			return
		}

		limit, offset, err := parsePage(q, defaultRiderRideListLimit, maxRiderRideListLimit)
		if err != nil {
			httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		rides, err := store.ListRides(r.Context(), status, limit+1, offset)
		if err != nil {
			slog.Error("failed to list rides", "status", status, "error", err)
			httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			return
		}

		hasMore := len(rides) > limit
		if hasMore {
			rides = rides[:limit]
		}

		entries := make([]adminRideEntry, 0, len(rides))
		for _, ride := range rides {
			entries = append(entries, adminRideEntryOf(ride))
		}
		httpx.WriteJSON(w, http.StatusOK, adminRidesResponse{
			Count:   len(entries),
			HasMore: hasMore,
			Rides:   entries,
		})
	}
}

// adminRideEntryOf is one stored ride as the admin list reports it.
func adminRideEntryOf(ride store.Ride) adminRideEntry {
	entry := adminRideEntry{
		ID:                 ride.ID,
		RiderID:            ride.RiderID,
		TripID:             ride.TripID,
		StartDate:          ride.StartDate,
		RouteID:            ride.RouteID,
		State:              ride.State,
		Corroborated:       ride.Corroborated,
		Status:             ride.Status,
		EndReason:          ride.EndReason,
		PointsTotal:        ride.PointsTotal,
		PointsMatched:      ride.PointsMatched,
		PointsCorroborated: ride.PointsCorroborated,
		StartedAt:          adminRiderTime(ride.StartedAt),
	}
	if ride.EndedAt != nil {
		ended := adminRiderTime(*ride.EndedAt)
		entry.EndedAt = &ended
	}
	return entry
}

// adminRiderTime formats a timestamp for the rider admin endpoints. A zero
// time is reported as the empty string rather than as year one.
func adminRiderTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// riderFeedStatuses is the trusted feeds' health as the status endpoint
// reports it. A feed that has never succeeded has no last_success.
func riderFeedStatuses(health []rider.FeedHealth) []RiderFeedStatus {
	out := make([]RiderFeedStatus, 0, len(health))
	for _, h := range health {
		out = append(out, RiderFeedStatus{
			URL:             rider.ShownFeedURL(h.URL),
			LastSuccess:     adminRiderTime(h.LastSuccess),
			LastError:       h.LastError,
			SourceTimestamp: adminRiderTime(h.SourceTimestamp),
			Entities:        h.Entities,
		})
	}
	return out
}
