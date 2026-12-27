package admin

import (
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTripDetailPage_ShowsExactOvernightFrequencyTimetable(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(_ string, body []byte) []byte { return body },
		ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT1,23:50:00,25:00:00,600,1\n"})
	day, err := rider.ServiceDayStart("20260902", ix.Timezone())
	require.NoError(t, err)
	trip := model.TripSummary{
		ID: 5, VehicleID: "bus-1", RouteID: "R1", GtfsTripID: "T1", Status: "active",
		StartTime: day.Add(24*time.Hour + time.Minute),
	}
	reporter := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return ix }, reportertest.Settings)
	mux := newTripDetailMux(t, &apitest.FakeTripTrailStore{Trip: &trip}, reporter)

	body := getAdminPage(t, mux, "/admin/trips/5")
	assert.Contains(t, body, "00:00 next day")
	assert.Contains(t, body, "00:05 next day")
	assert.Contains(t, body, "00:10 next day")
	assert.NotContains(t, body, "has no timetable to compare with")
}
