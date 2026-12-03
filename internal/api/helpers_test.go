package api

import (
	"bytes"
	"log/slog"
	"testing"
)

// captureLogs points the default logger at a buffer for the rest of the test.
// Not safe for t.Parallel(); uses global logger.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(original) })
	return &logs
}

func float64ptr(v float64) *float64 {
	return &v
}

func stringptr(v string) *string {
	return &v
}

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
