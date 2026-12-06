package app

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
)

// TestRunServiceDate_Frequencies: a run of a trip in frequencies.txt is dated
// by the window that holds its start, not by the pattern of its stop times.
func TestRunServiceDate_Frequencies(t *testing.T) {
	ix := reportingtest.HeadwayFixtureIndex(t)
	la := ix.Timezone()
	cases := []struct {
		name   string
		trip   string
		start  time.Time
		want   string
		wantOK bool
	}{
		{"in the morning window", "HW", time.Date(2026, 9, 2, 6, 1, 0, 0, la), "20260902", true},
		{"thirteen hours after the pattern, in the evening window", "HW", time.Date(2026, 9, 2, 19, 2, 0, 0, la), "20260902", true},
		{"after midnight, in the window that runs to 26:00", "HW", time.Date(2026, 9, 3, 0, 5, 0, 0, la), "20260902", true},
		{"exact times", "HX", time.Date(2026, 9, 2, 9, 21, 0, 0, la), "20260902", true},
		{"a weekday trip on a Saturday", "HW", time.Date(2026, 9, 5, 6, 1, 0, 0, la), "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tracking.RunServiceDate(ix, ridertest.MustTrip(t, ix, tc.trip), tc.start)
			assert.Equal(t, tc.wantOK, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
