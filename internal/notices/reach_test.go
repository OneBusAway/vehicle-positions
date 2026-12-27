package notices

import (
	"bytes"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fixture schedule, on its own clock: route R1 runs T1 at 08:00 and T4
// at 10:00 on weekdays and T2 at 09:00 on Saturdays; route R2 runs T3 on
// weekdays at 25:00, which is 01:00 the next morning. T4 skips stop ST2.
func TestCountReach(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	loc := ix.Timezone()
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, loc) }
	until := func(day, hour, minute int) *time.Time { end := at(day, hour, minute); return &end }
	monday := at(7, 6, 0)

	cases := []struct {
		name    string
		now     time.Time
		start   time.Time
		end     *time.Time
		targets []Target
		want    Reach
	}{
		{"a route for a morning", monday, monday, until(7, 12, 0), []Target{{RouteID: "R1"}},
			Reach{Routes: 1, Stops: 3, Trips: 2, From: monday, Until: at(7, 12, 0)}},
		{"with no end, a day is counted", monday, monday, nil, []Target{{RouteID: "R1"}},
			Reach{Routes: 1, Stops: 3, Trips: 2, From: monday, Until: at(8, 6, 0), Open: true}},
		{"a week less a day: five weekdays and a Saturday", monday, monday, until(13, 23, 0), []Target{{RouteID: "R1"}},
			Reach{Routes: 1, Stops: 3, Trips: 11, From: monday, Until: at(13, 23, 0)}},
		{"a longer notice is counted for seven days", monday, monday, until(30, 0, 0), []Target{{RouteID: "R1"}},
			Reach{Routes: 1, Stops: 3, Trips: 11, From: monday, Until: at(14, 6, 0), Capped: true}},
		{"it counts from now when the notice has started", monday, at(1, 0, 0), until(7, 9, 0), []Target{{RouteID: "R1"}},
			Reach{Routes: 1, Stops: 3, Trips: 1, From: monday, Until: at(7, 9, 0)}},
		{"it counts from the start when that is to come", monday, at(9, 9, 0), until(9, 11, 0), []Target{{RouteID: "R1"}},
			Reach{Routes: 1, Stops: 3, Trips: 1, From: at(9, 9, 0), Until: at(9, 11, 0)}},
		{"a trip on its way when the window opens passes a covered route", monday, at(7, 8, 5), until(7, 8, 7), []Target{{RouteID: "R1"}},
			Reach{Routes: 1, Stops: 3, Trips: 1, From: at(7, 8, 5), Until: at(7, 8, 7)}},
		{"but not a stop it has left", monday, at(7, 8, 1), until(7, 8, 4), []Target{{StopID: "ST1"}},
			Reach{Routes: 1, Stops: 1, Trips: 0, From: at(7, 8, 1), Until: at(7, 8, 4)}},
		{"a stop, by the trips that call there", monday, monday, until(7, 12, 0), []Target{{StopID: "ST2"}},
			Reach{Routes: 1, Stops: 1, Trips: 1, From: monday, Until: at(7, 12, 0)}},
		{"a stop for one route, after midnight on the day before's service", at(8, 0, 30), at(8, 0, 30), until(8, 2, 0), []Target{{RouteID: "R2", StopID: "LP2"}},
			Reach{Routes: 1, Stops: 1, Trips: 1, From: at(8, 0, 30), Until: at(8, 2, 0)}},
		{"a stop for a route that does not call there", monday, monday, until(7, 12, 0), []Target{{RouteID: "R1", StopID: "LP2"}},
			Reach{From: monday, Until: at(7, 12, 0)}},
		{"a route and a stop the schedule lacks", monday, monday, until(7, 12, 0), []Target{{RouteID: "R9"}, {StopID: "GONE"}},
			Reach{From: monday, Until: at(7, 12, 0)}},
		{"the whole network", monday, monday, until(7, 12, 0), []Target{{}},
			Reach{Routes: 2, Stops: 6, Trips: 2, From: monday, Until: at(7, 12, 0)}},
		{"a route and one of its stops are not counted twice", monday, monday, until(7, 12, 0), []Target{{RouteID: "R1"}, {StopID: "ST2"}, {RouteID: "R1", StopID: "ST3"}},
			Reach{Routes: 1, Stops: 3, Trips: 2, From: monday, Until: at(7, 12, 0)}},
		{"an end that has passed reaches no trip", monday, at(1, 0, 0), until(2, 0, 0), []Target{{RouteID: "R1"}},
			Reach{Routes: 1, Stops: 3, From: monday, Until: at(2, 0, 0)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CountReach(ix, Draft{StartsAt: tc.start, EndsAt: tc.end, Targets: tc.targets}, tc.now)
			assert.True(t, tc.want.From.Equal(got.From), "from %s", got.From)
			assert.True(t, tc.want.Until.Equal(got.Until), "until %s", got.Until)
			got.From, got.Until, tc.want.From, tc.want.Until = time.Time{}, time.Time{}, time.Time{}, time.Time{}
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestCountReach_FollowsTheCalendar: on the fixture's holiday Monday the
// weekday trips do not run and the Saturday one does.
func TestCountReach_FollowsTheCalendar(t *testing.T) {
	ix := ridertest.PlainFixtureIndex(t)
	loc := ix.Timezone()
	from, end := time.Date(2026, 9, 7, 6, 0, 0, 0, loc), time.Date(2026, 9, 7, 12, 0, 0, 0, loc)
	got := CountReach(ix, Draft{StartsAt: from, EndsAt: &end, Targets: []Target{{RouteID: "R1"}}}, from)
	assert.Equal(t, 1, got.Trips)
}

// TestCountReach_LeavesOutTripsRunByHeadway: the schedule does not say how
// many times such a trip runs, so it is not counted and the reach says so.
func TestCountReach_LeavesOutTripsRunByHeadway(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(_ string, body []byte) []byte { return body },
		ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs\nT4,10:00:00,12:00:00,600\n"})
	loc := ix.Timezone()
	from, end := time.Date(2026, 12, 7, 6, 0, 0, 0, loc), time.Date(2026, 12, 7, 12, 0, 0, 0, loc)

	got := CountReach(ix, Draft{StartsAt: from, EndsAt: &end, Targets: []Target{{RouteID: "R1"}}}, from)
	assert.Equal(t, 1, got.Trips)
	assert.True(t, got.Headway)

	early := time.Date(2026, 12, 7, 9, 0, 0, 0, loc)
	got = CountReach(ix, Draft{StartsAt: from, EndsAt: &early, Targets: []Target{{RouteID: "R1"}}}, from)
	assert.Equal(t, 1, got.Trips)
	assert.False(t, got.Headway, "no headway trip passes before 09:00")
}

func TestCountReach_WithNoScheduleLoaded(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	got := CountReach(nil, Draft{StartsAt: now, Targets: []Target{{RouteID: "R1"}}}, now)
	require.True(t, got.Open)
	assert.Equal(t, Reach{From: now, Until: now.Add(24 * time.Hour), Open: true}, got)
}

// TestCountReach_OnADayTheClocksChange: a service day's times count from
// twelve hours before its noon, which is an hour off midnight on the two days
// the clocks change. The Saturday trip, added to both Sundays, leaves at
// 09:00 by the clock on the wall on each.
func TestCountReach_OnADayTheClocksChange(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name == "calendar_dates.txt" {
			return append(bytes.TrimRight(body, "\n"), []byte("\nSAT,20260308,1\nSAT,20261101,1\n")...)
		}
		return body
	})
	loc := ix.Timezone()
	days := []struct {
		name  string
		month time.Month
		day   int
	}{
		{"an hour is skipped", time.March, 8},
		{"an hour comes twice", time.November, 1},
	}
	for _, tc := range days {
		t.Run(tc.name, func(t *testing.T) {
			trips := func(hour int) int {
				from, end := time.Date(2026, tc.month, tc.day, hour, 30, 0, 0, loc), time.Date(2026, tc.month, tc.day, hour+1, 30, 0, 0, loc)
				return CountReach(ix, Draft{StartsAt: from, EndsAt: &end, Targets: []Target{{RouteID: "R1"}}}, from).Trips
			}
			assert.Equal(t, [3]int{0, 1, 0}, [3]int{trips(7), trips(8), trips(9)}, "from 07:30, 08:30 and 09:30, an hour each")
		})
	}
}

// TestCoverage: which route at which stop each kind of target covers. A
// route covers itself at every stop and no other route; a stop covers every
// route that calls there; a route at a stop covers that route there only.
func TestCoverage(t *testing.T) {
	type at struct{ route, stop string }
	cases := []struct {
		name    string
		targets []Target
		routes  []string
		at      []at
	}{
		{"nothing", nil, nil, nil},
		{"a route", []Target{{RouteID: "R1"}}, []string{"R1"}, []at{{"R1", "ST1"}, {"R1", "LP1"}}},
		{"a stop", []Target{{StopID: "ST1"}}, nil, []at{{"R1", "ST1"}, {"R2", "ST1"}}},
		{"a route at a stop", []Target{{RouteID: "R2", StopID: "LP1"}}, nil, []at{{"R2", "LP1"}}},
		{"the network", []Target{{}}, []string{"R1", "R2"}, []at{{"R1", "ST1"}, {"R1", "LP1"}, {"R2", "ST1"}, {"R2", "LP1"}}},
		{"two kinds", []Target{{RouteID: "R1"}, {StopID: "LP1"}}, []string{"R1"}, []at{{"R1", "ST1"}, {"R1", "LP1"}, {"R2", "LP1"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			covered := CoverageOf(c.targets)
			var routes []string
			var ats []at
			for _, route := range []string{"R1", "R2"} {
				if covered.Route(route) {
					routes = append(routes, route)
				}
				for _, stop := range []string{"ST1", "LP1"} {
					if covered.At(route, stop) {
						ats = append(ats, at{route, stop})
					}
				}
			}
			assert.Equal(t, c.routes, routes, "routes covered wherever they run")
			assert.Equal(t, c.at, ats, "routes covered at a stop")
		})
	}
}

func TestReachDuringStopDwell(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name == "stop_times.txt" {
			return bytes.ReplaceAll(body, []byte("T1,08:05:00,08:05:00"), []byte("T1,08:05:00,08:08:00"))
		}
		return body
	})
	at := func(minute int) time.Time { return time.Date(2026, 12, 7, 8, minute, 0, 0, ix.Timezone()) }
	for _, test := range []struct{ from, until, trips int }{{6, 7, 1}, {8, 9, 1}, {9, 10, 0}, {4, 5, 0}} {
		from, until := at(test.from), at(test.until)
		got := CountReach(ix, Draft{StartsAt: from, EndsAt: &until, Targets: []Target{{StopID: "ST2"}}}, from)
		assert.Equal(t, test.trips, got.Trips, "window %s to %s", from, until)
	}
}

func TestReachUsesFrequencyWindowAtTargetStop(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(_ string, body []byte) []byte { return body },
		ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs\nT4,16:00:00,18:00:00,600\n"})
	at := func(hour, minute int) time.Time { return time.Date(2026, 12, 7, hour, minute, 0, 0, ix.Timezone()) }
	for _, tc := range []struct {
		from, until time.Time
		headway     bool
	}{{at(10, 5), at(10, 15), false}, {at(16, 0), at(16, 5), false}, {at(16, 10), at(16, 15), true}, {at(18, 0), at(18, 5), true}, {at(18, 10), at(18, 15), false}} {
		got := CountReach(ix, Draft{StartsAt: tc.from, EndsAt: &tc.until, Targets: []Target{{StopID: "ST3"}}}, tc.from)
		assert.Equal(t, tc.headway, got.Headway, "window %s to %s", tc.from, tc.until)
	}
}

func TestReachCountsExactFrequencyDepartures(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(_ string, body []byte) []byte { return body },
		ridertest.FixtureMember{Name: "frequencies.txt", Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT4,16:00:00,17:00:00,600,1\n"})
	from := time.Date(2026, 12, 7, 16, 10, 0, 0, ix.Timezone())
	until := from.Add(20 * time.Minute)
	got := CountReach(ix, Draft{StartsAt: from, EndsAt: &until, Targets: []Target{{StopID: "ST3"}}}, from)
	assert.Equal(t, 2, got.Trips)
	assert.False(t, got.Headway)
}
