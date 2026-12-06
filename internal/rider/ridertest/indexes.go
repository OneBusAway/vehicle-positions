package ridertest

import (
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// DwellFixtureIndex is the test feed with T7 added: T1's street, but held at
// ST2 from 12:05 to 12:07, so a vehicle standing there is on time for two
// minutes.
func DwellFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	appendLines := func(body []byte, lines ...string) []byte {
		return []byte(string(body) + strings.Join(lines, "\n") + "\n")
	}
	return FixtureIndexEdited(t, func(name string, body []byte) []byte {
		switch name {
		case "trips.txt":
			return appendLines(body, "R1,WEEKDAY,T7,S1,North,0")
		case "stop_times.txt":
			return appendLines(body,
				"T7,12:00:00,12:00:00,ST1,1,0.000000",
				"T7,12:05:00,12:07:00,ST2,2,500.000000",
				"T7,12:12:00,12:12:00,ST3,3,1001.000000",
			)
		}
		return body
	})
}

// FrequencyFixtureIndex is the fixture feed with T1 run every 10 minutes by
// headway (frequencies.txt exact_times=0) and every other trip by timetable.
func FrequencyFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	keep := func(_ string, body []byte) []byte { return body }
	return FixtureIndexEdited(t, keep, FixtureMember{Name: "frequencies.txt",
		Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT1,06:00:00,22:00:00,600,0\n"})
}

// UntimedFixtureIndex is the test feed with weekday trips added on T1's
// street, timed as a feed that times only its timepoints: TB leaves ST1 at
// 12:00 and reaches ST3 at 12:10, with ST2's times left blank, which the GTFS
// parser fills in between the two by shape_dist_traveled. TE leaves ST3's
// blank as well, so no timed stop follows ST1 and nothing fills either. TZ is
// timed at every stop, ST2 at 12:00 like ST1, as a feed that rounds to the
// minute times two stops close together.
func UntimedFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	appendLines := func(body []byte, lines ...string) []byte {
		return []byte(string(body) + strings.Join(lines, "\n") + "\n")
	}
	return FixtureIndexEdited(t, func(name string, body []byte) []byte {
		switch name {
		case "trips.txt":
			return appendLines(body, "R1,WEEKDAY,TB,S1,North,0", "R1,WEEKDAY,TE,S1,North,0", "R1,WEEKDAY,TZ,S1,North,0")
		case "stop_times.txt":
			return appendLines(body,
				"TB,12:00:00,12:00:00,ST1,1,0.000000",
				"TB,,,ST2,2,500.000000",
				"TB,12:10:00,12:10:00,ST3,3,1001.000000",
				"TE,12:00:00,12:00:00,ST1,1,0.000000",
				"TE,,,ST2,2,500.000000",
				"TE,,,ST3,3,1001.000000",
				"TZ,12:00:00,12:00:00,ST1,1,0.000000",
				"TZ,12:00:00,12:00:00,ST2,2,500.000000",
				"TZ,12:10:00,12:10:00,ST3,3,1001.000000",
			)
		}
		return body
	})
}
