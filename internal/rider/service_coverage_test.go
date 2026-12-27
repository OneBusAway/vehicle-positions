package rider_test

import (
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
)

func TestScheduledServiceEndIncludesFrequencyRuns(t *testing.T) {
	for _, tc := range []struct {
		name              string
		frequency         string
		day, hour, minute int
	}{
		{"exact departures stop before the window end", "27:00:00,27:58:00,600,1", 17, 4, 10},
		{"headway departures can leave until the window ends", "27:00:00,27:58:00,600,0", 17, 4, 18},
		{"a single exact departure at midnight", "00:00:00,00:01:00,600,1", 16, 0, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
				switch name {
				case "calendar.txt":
					return []byte("service_id,monday,tuesday,wednesday,thursday,friday,saturday,sunday,start_date,end_date\n" +
						"NIGHT,0,0,1,0,0,0,0,20261216,20261216\n" +
						"WEEKDAY,0,0,0,0,0,0,0,20261216,20261216\n" +
						"SAT,0,0,0,0,0,0,0,20261216,20261216\n")
				case "calendar_dates.txt":
					return []byte("service_id,date,exception_type\n")
				case "trips.txt":
					return []byte(strings.Replace(string(body), "R2,WEEKDAY,T3", "R2,NIGHT,T3", 1))
				}
				return body
			}, ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT3," + tc.frequency + "\n"})
			want := time.Date(2026, time.December, tc.day, tc.hour, tc.minute, 0, 0, ix.Timezone())
			assert.Equal(t, want, ix.ScheduledServiceEnd())
		})
	}
}
