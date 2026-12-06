package app

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

func TestRunServiceDate(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	la := ix.Timezone()
	cases := []struct {
		name   string
		trip   string
		start  time.Time
		want   string
		wantOK bool
	}{
		{"a morning run on its own day", "T1", time.Date(2026, 9, 2, 7, 57, 0, 0, la), "20260902", true},
		{"24:10 is the day before's run", "RM", time.Date(2026, 9, 3, 0, 7, 0, 0, la), "20260902", true},
		{"25:00 is the day before's run", "T3", time.Date(2026, 9, 3, 0, 58, 0, 0, la), "20260902", true},
		{"started just before midnight for the next morning's run", "T1", time.Date(2026, 9, 1, 23, 58, 0, 0, la), "20260902", true},
		{"a Saturday trip on a Wednesday", "T2", time.Date(2026, 9, 2, 9, 0, 0, 0, la), "", false},
		{"T1 on Labor Day, when calendar_dates removes it, is not Tuesday's run", "T1", time.Date(2026, 9, 7, 8, 0, 0, 0, la), "", false},
		{"between two runs, the nearer one", "T3", time.Date(2026, 9, 2, 13, 0, 0, 0, la), "20260901", true},
		{"exactly twelve hours before a run counts", "T1", time.Date(2026, 9, 7, 20, 0, 0, 0, la), "20260908", true},
		{"a second more does not", "T1", time.Date(2026, 9, 7, 19, 59, 59, 0, la), "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tracking.RunServiceDate(ix, ridertest.MustTrip(t, ix, tc.trip), tc.start)
			assert.Equal(t, tc.wantOK, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
