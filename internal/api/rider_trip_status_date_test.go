package api

import (
	"bytes"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// T1 moved to run just after midnight, 00:30 to 00:40 on weekdays. At 00:32
// on Thursday its run in progress is Thursday's, which is the start_date a
// ride started without one gets and the one the agency's feed names. The
// trip status asked without a start_date must answer for that same run, not
// for Wednesday's, which the 03:00 cutoff alone would pick.
func TestTripStatus_NoStartDateAnswersForTheRunInProgress(t *testing.T) {
	afterMidnight := func(name string, body []byte) []byte {
		if name != "stop_times.txt" {
			return body
		}
		for _, hm := range [][2]string{{"08:00:00", "00:30:00"}, {"08:05:00", "00:35:00"}, {"08:10:00", "00:40:00"}} {
			body = bytes.ReplaceAll(body, []byte("T1,"+hm[0]+","+hm[0]), []byte("T1,"+hm[1]+","+hm[1]))
		}
		return body
	}
	env := newRiderTestEnvOn(t, ridertest.FixtureIndexEdited(t, afterMidnight))
	env.Now = time.Date(2026, 9, 3, 0, 32, 0, 0, env.Index.Timezone())
	_, tok := env.Register(t)

	ride := env.startRide(t, tok, map[string]any{"trip_id": "T1"})
	require.Equal(t, "20260903", env.Store.Rides[ride.RideID].StartDate)

	env.Trusted.Set(rider.TripKey{TripID: "T1", StartDate: "20260903"}, rider.TrustedVehicle{VehicleID: "bus", Timestamp: env.Now})
	st := env.tripStatus(t, tok, "T1")
	assert.Equal(t, "20260903", st.StartDate)
	assert.True(t, st.Trusted, "the agency's feed covers the run in progress")
}
