package tracking

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

func TestUpdateAuthorizedWithSnapshotDistinguishesAppliedStaleAndRemoved(t *testing.T) {
	now := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	tracker := NewTracker(time.Minute)
	t.Cleanup(tracker.Stop)
	tracker.SetClock(func() time.Time { return now })

	first := &model.LocationReport{VehicleID: "bus-1", TripID: "trip", Timestamp: now.Unix()}
	_, applied, removed := tracker.UpdateAuthorizedWithSnapshot(first, now)
	if !applied || removed {
		t.Fatalf("first report: applied=%v removed=%v", applied, removed)
	}

	stale := &model.LocationReport{VehicleID: "bus-1", TripID: "trip", Timestamp: now.Add(-time.Second).Unix()}
	_, applied, removed = tracker.UpdateAuthorizedWithSnapshot(stale, now)
	if applied || removed {
		t.Fatalf("stale report: applied=%v removed=%v", applied, removed)
	}

	tracker.Remove("bus-1")
	_, applied, removed = tracker.UpdateAuthorizedWithSnapshot(first, now)
	if applied || !removed {
		t.Fatalf("removed report: applied=%v removed=%v", applied, removed)
	}
}
