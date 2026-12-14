package arrivals

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

func TestBuildForecastSamplesUsesReplayHorizonBoundaries(t *testing.T) {
	base := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	predictions := []tracking.PredictedArrival{
		{StopID: "A", StopSequence: 1, Time: base.Add(4*time.Minute + 59*time.Second)},
		{StopID: "B", StopSequence: 2, Time: base.Add(5 * time.Minute)},
		{StopID: "C", StopSequence: 3, Time: base.Add(10 * time.Minute)},
		{StopID: "D", StopSequence: 4, Time: base.Add(20 * time.Minute)},
		{StopID: "E", StopSequence: 5, Time: base.Add(40 * time.Minute)},
		{StopID: "F", StopSequence: 6, Time: base},
	}

	got := BuildForecastSamples(42, base, predictions)
	if len(got) != 5 {
		t.Fatalf("got %d samples, want 5", len(got))
	}
	for i, sample := range got {
		if sample.HorizonBucket != int16(i) {
			t.Errorf("sample %d bucket = %d, want %d", i, sample.HorizonBucket, i)
		}
		if sample.TripID != 42 {
			t.Errorf("sample %d trip ID = %d, want 42", i, sample.TripID)
		}
	}
}

func TestBuildForecastSamplesDeduplicatesStopAndBucket(t *testing.T) {
	base := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	predictions := []tracking.PredictedArrival{
		{StopID: "A", StopSequence: 7, Time: base.Add(2 * time.Minute)},
		{StopID: "A", StopSequence: 7, Time: base.Add(3 * time.Minute)},
	}
	got := BuildForecastSamples(42, base, predictions)
	if len(got) != 1 {
		t.Fatalf("got %d samples, want 1", len(got))
	}
}

func TestBuildForecastSamplesRejectsInvalidIdentityAndPastPredictions(t *testing.T) {
	base := time.Now()
	predictions := []tracking.PredictedArrival{
		{StopID: "A", StopSequence: 1, Time: base.Add(-time.Minute)},
		{StopID: "", StopSequence: 2, Time: base.Add(time.Minute)},
	}
	if got := BuildForecastSamples(0, base, predictions); len(got) != 0 {
		t.Fatalf("invalid trip ID produced %d samples", len(got))
	}
	if got := BuildForecastSamples(42, base, predictions); len(got) != 0 {
		t.Fatalf("invalid predictions produced %d samples", len(got))
	}
}
