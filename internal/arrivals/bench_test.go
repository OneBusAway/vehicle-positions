package arrivals_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// benchTrip is a trip of stops stops a minute and 400 m apart from 08:00, on
// a shape long enough to hold them.
func benchTrip(stops int) *rider.TripInfo {
	trip := &rider.TripInfo{ID: "B", Shape: &rider.ShapeGeom{Length: float64(stops) * 400}}
	for i := range stops {
		clock := 8*time.Hour + time.Duration(i)*time.Minute
		trip.StopTimes = append(trip.StopTimes, rider.StopTimeInfo{StopID: fmt.Sprintf("S%d", i), Sequence: i + 1, AlongShape: float64(i) * 400, Arrival: clock, Departure: clock})
	}
	return trip
}

// benchRows is what a large agency keeps: pairs stop pairs, each driven in 18
// hours of each of the three kinds of day.
func benchRows(pairs int) []arrivals.SegmentTime {
	rows := make([]arrivals.SegmentTime, 0, pairs*54)
	for p := range pairs {
		for day := arrivals.Weekday; day <= arrivals.Sunday; day++ {
			for hour := 5; hour < 23; hour++ {
				rows = append(rows, arrivals.SegmentTime{
					FromStopID: fmt.Sprintf("S%d", p), ToStopID: fmt.Sprintf("S%d", p+1), DayType: day, Hour: hour,
					Runs: 50, Took: 70 * time.Second, Scheduled: time.Minute,
				})
			}
		}
	}
	return rows
}

// One report of a vehicle at the start of a 60-stop trip: every stop ahead of
// it predicted from a table of 54,000 rows. The server does this once for
// each report it takes, so at the load test's 200 vehicles reporting every
// ten seconds (docs/load-test.md) it is 20 of these a second.
func BenchmarkPredict(b *testing.B) {
	trip := benchTrip(60)
	table := arrivals.NewTable(benchRows(1000))
	day := time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)
	now := day.Add(8*time.Hour + 30*time.Second)
	b.ReportAllocs()
	for b.Loop() {
		if got := arrivals.Predict(table, trip, day, time.UTC, 100, now, 20*time.Second); len(got) != 59 {
			b.Fatalf("%d arrivals", len(got))
		}
	}
}

// The table is built from the database's rows when the server starts.
func BenchmarkNewTable(b *testing.B) {
	rows := benchRows(1000)
	b.ReportAllocs()
	for b.Loop() {
		arrivals.NewTable(rows)
	}
}

// After each learning pass the server takes in the rows that changed: here a
// thousand, into a table of 54,000.
func BenchmarkTableUpdate(b *testing.B) {
	rows := benchRows(1000)
	table := arrivals.NewTable(rows)
	b.ReportAllocs()
	for b.Loop() {
		table.Update(rows[:1000])
	}
}

// A replay of a week of the generated agency: 203 runs of ten stops.
func BenchmarkReplay(b *testing.B) {
	runs := generatedRuns(1, 7, 0.1, rushHour)
	b.ReportAllocs()
	for b.Loop() {
		arrivals.Replay(slices.Values(runs), time.UTC, time.Time{})
	}
}
