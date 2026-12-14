package arrivals_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
)

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// row is what is kept for ST1 to ST2 on a weekday in the given hour.
func row(hour, runs int, took, scheduled float64) arrivals.SegmentTime {
	return arrivals.SegmentTime{FromStopID: "ST1", ToStopID: "ST2", DayType: arrivals.Weekday, Hour: hour, Runs: runs, Took: seconds(took), Scheduled: seconds(scheduled)}
}

func TestEstimate_WithNothingLearnedIsTheTimetable(t *testing.T) {
	var none *arrivals.Table
	assert.Equal(t, 5*time.Minute, none.Estimate("ST1", "ST2", arrivals.Weekday, 8, 5*time.Minute))

	empty := arrivals.NewTable(nil)
	assert.Equal(t, 5*time.Minute, empty.Estimate("ST1", "ST2", arrivals.Weekday, 8, 5*time.Minute))

	// What another stop pair's drives took says nothing about this one, and
	// neither does the same two stops the other way.
	other := arrivals.NewTable([]arrivals.SegmentTime{row(8, 50, 400, 300)})
	assert.Equal(t, 5*time.Minute, other.Estimate("ST2", "ST3", arrivals.Weekday, 8, 5*time.Minute))
	assert.Equal(t, 5*time.Minute, other.Estimate("ST2", "ST1", arrivals.Weekday, 8, 5*time.Minute))
	assert.Zero(t, other.Estimate("ST2", "ST3", arrivals.Weekday, 8, 0))
}

// Five drives at the timetable's pace stand in for what is not known yet, in
// the stop pair's usual difference and again in the hour's own estimate.
func TestEstimate_MovesFromTheTimetableToTheMeanAsDrivesAddUp(t *testing.T) {
	cases := []struct {
		name string
		runs int
		want float64
	}{
		// Usually 60/6 = 10 s over, so 310; then (360 + 5*310) / 6.
		{"one drive", 1, 1910.0 / 6},
		// Usually 300/10 = 30 s over, so 330; then (5*360 + 5*330) / 10.
		{"five drives", 5, 345},
		// Usually 3000/55 over; then (50*360 + 5*(300+3000/55)) / 55.
		{"fifty drives", 50, (50*360 + 5*(300+3000.0/55)) / 55},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			table := arrivals.NewTable([]arrivals.SegmentTime{row(8, c.runs, 360, 300)})
			got := table.Estimate("ST1", "ST2", arrivals.Weekday, 8, 5*time.Minute)
			assert.InDelta(t, c.want, got.Seconds(), 1e-6)
		})
	}
}

// An hour, or a kind of day, nobody has driven the stop pair in is the
// timetable moved by what the stop pair usually does: 20 drives a minute over
// and 20 two minutes over are 3,600 s over in 40, and 80 s with the five.
func TestEstimate_AnHourWithNoDrivesKnowsTheStopPair(t *testing.T) {
	table := arrivals.NewTable([]arrivals.SegmentTime{row(8, 20, 360, 300), row(17, 20, 420, 300)})

	assert.InDelta(t, 380, table.Estimate("ST1", "ST2", arrivals.Weekday, 12, 5*time.Minute).Seconds(), 1e-6)
	assert.InDelta(t, 380, table.Estimate("ST1", "ST2", arrivals.Sunday, 8, 5*time.Minute).Seconds(), 1e-6)
	// The hour's own drives pull from there: (20*360 + 5*380) / 25.
	assert.InDelta(t, 364, table.Estimate("ST1", "ST2", arrivals.Weekday, 8, 5*time.Minute).Seconds(), 1e-6)
	assert.InDelta(t, 412, table.Estimate("ST1", "ST2", arrivals.Weekday, 17, 5*time.Minute).Seconds(), 1e-6)
}

// The timetable gives this trip seven minutes where the drives learned from
// had five. With no drives in the hour the estimate is this trip's own time
// and the usual minute over (less the five's pull); with plenty it is what
// the drives took.
func TestEstimate_ATripTheTimetableGivesLonger(t *testing.T) {
	table := arrivals.NewTable([]arrivals.SegmentTime{row(8, 45, 360, 300)})

	assert.InDelta(t, 420+54, table.Estimate("ST1", "ST2", arrivals.Weekday, 12, 7*time.Minute).Seconds(), 1e-6)
	assert.InDelta(t, (45*360+5*474.0)/50, table.Estimate("ST1", "ST2", arrivals.Weekday, 8, 7*time.Minute).Seconds(), 1e-6)
}

// Drives far quicker than the timetable, and a trip the timetable gives less
// than they were given: the usual difference alone would come out below
// nothing.
func TestEstimate_IsNeverLessThanNothing(t *testing.T) {
	table := arrivals.NewTable([]arrivals.SegmentTime{row(8, 50, 60, 600)})

	assert.Zero(t, table.Estimate("ST1", "ST2", arrivals.Weekday, 12, time.Minute))
}

func TestNewTable_ALaterRowForTheSameHourReplacesTheFirst(t *testing.T) {
	table := arrivals.NewTable([]arrivals.SegmentTime{row(8, 50, 900, 300), row(8, 5, 360, 300)})

	assert.InDelta(t, 345, table.Estimate("ST1", "ST2", arrivals.Weekday, 8, 5*time.Minute).Seconds(), 1e-6)
}

// TestTable_UpdateTakesInTheRowsThatChanged: a table updated with the rows
// that changed estimates as one made from the rows as they now are, in the
// hours that changed, those that did not and those with no drives, and a row
// taken in again changes nothing.
func TestTable_UpdateTakesInTheRowsThatChanged(t *testing.T) {
	table := arrivals.NewTable([]arrivals.SegmentTime{row(8, 50, 900, 300), row(9, 5, 360, 300)})
	now := arrivals.NewTable([]arrivals.SegmentTime{row(8, 5, 360, 300), row(9, 5, 360, 300), row(10, 2, 240, 300)})

	table.Update([]arrivals.SegmentTime{row(8, 5, 360, 300), row(10, 2, 240, 300)})
	table.Update([]arrivals.SegmentTime{row(10, 2, 240, 300)})

	for _, hour := range []int{8, 9, 10, 12} {
		assert.InDelta(t, now.Estimate("ST1", "ST2", arrivals.Weekday, hour, 5*time.Minute).Seconds(),
			table.Estimate("ST1", "ST2", arrivals.Weekday, hour, 5*time.Minute).Seconds(), 1e-6, "hour %d", hour)
	}
}

// TestTable_EstimatesWhileItIsUpdated: predictions ask the table for
// estimates while a pass takes in what changed. Without the race detector
// this test may well pass with the table's lock taken out, and CI does not
// run it: after changing how the table locks, run
// go test -race ./internal/arrivals.
func TestTable_EstimatesWhileItIsUpdated(t *testing.T) {
	table := arrivals.NewTable(nil)
	rows := make([]arrivals.SegmentTime, 0, 24)
	var wg sync.WaitGroup
	for hour := range 24 {
		rows = append(rows, row(hour, 5, 360, 300))
		wg.Go(func() { table.Update([]arrivals.SegmentTime{row(hour, 5, 360, 300)}) })
		wg.Go(func() { table.Estimate("ST1", "ST2", arrivals.Weekday, hour, 5*time.Minute) })
	}
	wg.Wait()

	assert.Equal(t, arrivals.NewTable(rows).Estimate("ST1", "ST2", arrivals.Weekday, 8, 5*time.Minute),
		table.Estimate("ST1", "ST2", arrivals.Weekday, 8, 5*time.Minute))
}

func TestTable_ResidualVariance(t *testing.T) {
	r := row(8, 50, 360, 300)
	r.VarianceRuns = 4
	r.ResidualMean = seconds(60)
	r.ResidualVariance = 900

	table := arrivals.NewTable([]arrivals.SegmentTime{r})

	variance, runs := table.ResidualVariance(
		"ST1",
		"ST2",
		arrivals.Weekday,
		8,
	)

	assert.Equal(t, 4, runs)
	assert.InDelta(t, 900, variance, 1e-9)
}

func TestTable_ResidualVariance_UnknownForLegacyRows(t *testing.T) {
	// This row represents a database row created before variance learning.
	table := arrivals.NewTable([]arrivals.SegmentTime{
		row(8, 50, 360, 300),
	})

	variance, runs := table.ResidualVariance(
		"ST1",
		"ST2",
		arrivals.Weekday,
		8,
	)

	assert.Zero(t, variance)
	assert.Zero(t, runs)
}

func TestTable_UpdateReplacesVarianceStatistics(t *testing.T) {
	initial := row(8, 5, 360, 300)
	initial.VarianceRuns = 2
	initial.ResidualMean = seconds(30)
	initial.ResidualVariance = 100

	updated := row(8, 6, 370, 300)
	updated.VarianceRuns = 3
	updated.ResidualMean = seconds(40)
	updated.ResidualVariance = 400

	table := arrivals.NewTable([]arrivals.SegmentTime{initial})
	table.Update([]arrivals.SegmentTime{updated})

	variance, runs := table.ResidualVariance(
		"ST1",
		"ST2",
		arrivals.Weekday,
		8,
	)

	assert.Equal(t, 3, runs)
	assert.InDelta(t, 400, variance, 1e-9)

	// Reading the same database row again must not add another observation.
	table.Update([]arrivals.SegmentTime{updated})

	variance, runs = table.ResidualVariance(
		"ST1",
		"ST2",
		arrivals.Weekday,
		8,
	)

	assert.Equal(t, 3, runs)
	assert.InDelta(t, 400, variance, 1e-9)
}
