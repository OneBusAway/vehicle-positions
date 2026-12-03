package reporting_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
)

// TestRouteGaps_RunsAddUpToTheDirection: each gap judged counts once, for the
// run behind, so a direction's runs add up to its gaps judged and bunched.
func TestRouteGaps_RunsAddUpToTheDirection(t *testing.T) {
	for _, tc := range []struct {
		name  string
		route string
		r     func(t *testing.T) *reporting.ServiceReporter
	}{
		{"frequencies.txt", "R5", func(t *testing.T) *reporting.ServiceReporter { r, _, _ := reportertest.NewGapReporter(t); return r }},
		{"timetable", "R6", func(t *testing.T) *reporting.ServiceReporter { r, _ := reportertest.NewTimetableReporter(t); return r }},
		{"both", "R7", func(t *testing.T) *reporting.ServiceReporter { r, _ := reportertest.NewTimetableReporter(t); return r }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep, err := tc.r(t).Report(t.Context(), "2026-09-02")
			require.NoError(t, err)
			route := reportertest.Route(t, rep, tc.route)
			require.NotEmpty(t, route.Gaps)
			for _, d := range route.Gaps {
				judged, bunched := 0, 0
				for _, run := range d.Runs {
					judged += run.Judged
					bunched += run.Bunched
				}
				assert.Equal(t, d.GapsJudged, judged, d.Headsign)
				assert.Equal(t, d.Bunched, bunched, d.Headsign)
			}
		})
	}
}
