package feedhealth

// The fixed feed paths also name the finite label set used in /metrics.
var feedTypes = [...]struct{ path, name string }{
	{"/gtfs-rt/vehicle-positions", "vehicle_positions"},
	{"/gtfs-rt/trip-updates", "trip_updates"},
	{"/gtfs-rt/service-alerts", "service_alerts"},
}

func (h *FeedHealth) countFeedType(path string, outcome healthOutcome) {
	for i, feed := range feedTypes {
		if path == feed.path {
			h.mu.Lock()
			h.feedTypeTotals[i][outcome]++
			h.mu.Unlock()
			return
		}
	}
}

// FeedTypeTotal contains all recorded fetch outcomes for one GTFS-RT feed.
type FeedTypeTotal struct {
	Feed     string
	Outcomes FeedOutcomes
}

// FeedTypeTotals returns per-feed counters since the server started.
func (h *FeedHealth) FeedTypeTotals() []FeedTypeTotal {
	h.mu.Lock()
	totals := h.feedTypeTotals
	h.mu.Unlock()
	out := make([]FeedTypeTotal, len(feedTypes))
	for i, feed := range feedTypes {
		out[i] = FeedTypeTotal{Feed: feed.name, Outcomes: newFeedOutcomes(totals[i])}
	}
	return out
}
