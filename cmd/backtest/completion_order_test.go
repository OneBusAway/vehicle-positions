package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
)

func TestRun_LearnsCompletedRunsInObservationOrder(t *testing.T) {
	const header = "service_date,trip_id,stop_sequence,stop_id,scheduled,actual\n"
	const scoredRun = "2026-09-03,SCORE,1,A,08:00:00,08:00:00\n" +
		"2026-09-03,SCORE,2,B,08:05:00,08:05:00\n"

	var trainingRuns []string
	for i := range arrivals.MaxRuns + 10 {
		depart, scheduled, actual := "08:00:00", "08:05:00", "08:10:00"
		if i >= arrivals.MaxRuns {
			depart, scheduled, actual = "08:20:00", "08:25:00", "08:22:00"
		}
		trip := fmt.Sprintf("T%03d", i)
		trainingRuns = append(trainingRuns,
			fmt.Sprintf("2026-09-02,%s,1,A,%s,%s\n2026-09-02,%s,2,B,%s,%s\n", trip, depart, depart, trip, scheduled, actual))
	}

	score := func(runs []string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "events.csv")
		require.NoError(t, os.WriteFile(path, []byte(header+strings.Join(runs, "")+scoredRun), 0o600))
		out, err := backtest(t, "-events", path, "-timezone", "America/Los_Angeles", "-score-from", "2026-09-03")
		require.NoError(t, err)
		return strings.Join(lineOf(t, out, "all"), " ")
	}
	chronological := score(trainingRuns)
	slices.Reverse(trainingRuns)
	require.Equal(t, chronological, score(trainingRuns))
}
