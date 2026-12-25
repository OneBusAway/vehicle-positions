package rider

import (
	"testing"
	"time"

	gtfs "github.com/OneBusAway/go-gtfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIndex_InWindow(t *testing.T) {
	ix := fixtureIndex(t)
	t1, ok := ix.Trip("T1") // weekdays
	require.True(t, ok)
	at := func(day, h, m int) time.Time { return time.Date(2026, 9, day, h, m, 0, 0, ix.Timezone()) }

	tests := []struct {
		name    string
		windows []gtfs.Frequency
		at      time.Time
		want    bool
	}{
		{"in the day's window", []gtfs.Frequency{{StartTime: clock(6, 0, 0), EndTime: clock(24, 0, 0)}}, at(15, 8, 3), true},
		{"after midnight in the day before's window", []gtfs.Frequency{{StartTime: clock(6, 0, 0), EndTime: clock(26, 0, 0)}}, at(15, 0, 30), true},
		{"before the day's window opens", []gtfs.Frequency{{StartTime: clock(6, 0, 0), EndTime: clock(24, 0, 0)}}, at(15, 5, 59), false},
		{"at the window's start", []gtfs.Frequency{{StartTime: clock(6, 0, 0), EndTime: clock(24, 0, 0)}}, at(15, 6, 0), true},
		{"at the window's end", []gtfs.Frequency{{StartTime: clock(6, 0, 0), EndTime: clock(9, 0, 0)}}, at(15, 9, 0), false},
		{"in the window of a day the trip does not run", []gtfs.Frequency{{StartTime: clock(0, 0, 0), EndTime: clock(24, 0, 0)}}, at(13, 23, 40), false},
		{"timetabled", nil, at(15, 8, 3), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t1.frequencies = tc.windows
			assert.Equal(t, tc.want, ix.InWindow(t1, tc.at))
		})
	}
}

func TestIndex_InWindow_SpringForwardSundayBeforeMidnight(t *testing.T) {
	ix := fixtureIndex(t)
	cal := serviceCalendar{
		start: dateKey(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		end:   dateKey(time.Date(2035, 12, 31, 0, 0, 0, 0, time.UTC)),
	}
	sunCal := cal
	sunCal.days[time.Sunday] = true
	ix.services["SUN_ONLY"] = sunCal
	dailyCal := cal
	for d := time.Sunday; d <= time.Saturday; d++ {
		dailyCal.days[d] = true
	}
	ix.services["DAILY"] = dailyCal

	la := ix.Timezone() // America/Los_Angeles springs forward 2026-03-08 02:00 -> 03:00
	stopTimes := []StopTimeInfo{{Arrival: 0, Departure: 0}, {Arrival: 10 * time.Minute, Departure: 10 * time.Minute}}
	sunFreq := &TripInfo{
		ID:        "SUN_FREQ",
		ServiceID: "SUN_ONLY",
		StopTimes: stopTimes,
		frequencies: []gtfs.Frequency{{
			StartTime: clock(0, 0, 0),
			EndTime:   clock(2, 0, 0),
			Headway:   10 * time.Minute,
		}},
	}

	at := time.Date(2026, 3, 7, 23, 30, 0, 0, la)
	assert.Equal(t, "20260308", ix.RunServiceDate(sunFreq, at))
	assert.True(t, ix.InWindow(sunFreq, at))

	beforeAnchor := time.Date(2026, 3, 7, 22, 59, 0, 0, la)
	assert.False(t, ix.InWindow(sunFreq, beforeAnchor))

	// Daily early-morning window also transitions to 20260308 once 23:00 PST arrives.
	dailyEarly := &TripInfo{
		ID:          "DAILY_EARLY",
		ServiceID:   "DAILY",
		StopTimes:   stopTimes,
		frequencies: sunFreq.frequencies,
	}
	assert.Equal(t, "20260308", ix.RunServiceDate(dailyEarly, at))
	assert.True(t, ix.InWindow(dailyEarly, at))

	// Overnight service from Saturday must still keep Saturday's service date.
	dailyOvernight := &TripInfo{
		ID:        "DAILY_OVERNIGHT",
		ServiceID: "DAILY",
		StopTimes: stopTimes,
		frequencies: []gtfs.Frequency{{
			StartTime: clock(6, 0, 0),
			EndTime:   clock(26, 0, 0),
			Headway:   10 * time.Minute,
		}},
	}
	assert.Equal(t, "20260307", ix.RunServiceDate(dailyOvernight, at))
	assert.True(t, ix.InWindow(dailyOvernight, at))
	sunEarly := time.Date(2026, 3, 8, 0, 30, 0, 0, la)
	assert.Equal(t, "20260307", ix.RunServiceDate(dailyOvernight, sunEarly))
	assert.True(t, ix.InWindow(dailyOvernight, sunEarly))
}
