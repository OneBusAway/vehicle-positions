package reporting

import (
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// Departs and Arrives are when a trip leaves its first stop and reaches its
// last, from the start of its service day.
func Departs(trip *rider.TripInfo) time.Duration { return trip.StopTimes[0].Departure }

func Arrives(trip *rider.TripInfo) time.Duration {
	return trip.StopTimes[len(trip.StopTimes)-1].Arrival
}
