package store_test

func float64ptr(v float64) *float64 {
	return &v
}

func stringptr(v string) *string {
	return &v
}

func ptr(n int) *int { return &n }

func ptrTo[T any](v T) *T { return &v }

// occupancyStatusNames is every occupancy_status a report may carry, in the
// order GTFS-RT lists them. It is spelled out rather than derived from
// occupancyStatuses, so dropping or renaming a value there fails these tests.
var occupancyStatusNames = []string{
	"EMPTY",
	"MANY_SEATS_AVAILABLE",
	"FEW_SEATS_AVAILABLE",
	"STANDING_ROOM_ONLY",
	"CRUSHED_STANDING_ROOM_ONLY",
	"FULL",
	"NOT_ACCEPTING_PASSENGERS",
}
