package reporting_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
)

// ran is timetabled trips in one hour with onTime of their stops on time
// and late of them late.
func ran(hour, trips, onTime, late int) reporting.DriverHourTotals {
	return reporting.DriverHourTotals{Hour: hour, Trips: trips, Timetabled: trips, OnTime: onTime, Late: late}
}

// comparisons is the comparison of each driver of days, by user id.
func comparisons(days ...reporting.DayTotals) map[int64]reporting.DriverComparison {
	out := make(map[int64]reporting.DriverComparison)
	for _, d := range reporting.NewDriverPeriods(days, nil) {
		out[d.UserID] = d.Comparison
	}
	return out
}

func oneDay(drivers ...reporting.DriverDayTotals) reporting.DayTotals {
	return reporting.DayTotals{Date: "2026-09-02", Drivers: drivers}
}

// TestDriverComparison_AgainstTheOthersWhereTheDriverDrove: the others'
// share is taken on each route and hour and weighted by the driver's own
// stops there.
func TestDriverComparison_AgainstTheOthersWhereTheDriverDrove(t *testing.T) {
	got := comparisons(oneDay(
		// 1 is good on the easy route and bad on the hard one.
		reporting.DriverDayTotals{UserID: 1, Routes: []reporting.DriverRouteDayTotals{
			{RouteID: "R1", Hours: []reporting.DriverHourTotals{ran(8, 20, 54, 6)}},
			{RouteID: "R2", Hours: []reporting.DriverHourTotals{ran(9, 10, 20, 20)}},
		}},
		reporting.DriverDayTotals{UserID: 2, Routes: []reporting.DriverRouteDayTotals{
			{RouteID: "R1", Hours: []reporting.DriverHourTotals{ran(8, 20, 30, 30)}},
			{RouteID: "R2", Hours: []reporting.DriverHourTotals{ran(9, 10, 36, 4)}},
		}},
		driverHours(3, "R1", ran(8, 20, 30, 10)),
	))

	// The others on R1 at 8 are 2 and 3: 60 of 100 on time. On R2 at 9,
	// 2 alone: 36 of 40. Over 1's 60 and 40 stops that is 36 + 36 of 100.
	assert.Equal(t, reporting.DriverComparison{
		Status: reporting.DriverCompared, Trips: 30, Stops: 100, OthersStops: 140,
		OnTimePercent: pct(74), OthersOnTimePercent: pct(72), DifferencePoints: pct(2),
	}, got[1])
	// For 2 the others are 84 of 100 and 20 of 40: 50.4 + 20 of 100.
	assert.Equal(t, reporting.DriverComparison{
		Status: reporting.DriverCompared, Trips: 30, Stops: 100, OthersStops: 140,
		OnTimePercent: pct(66), OthersOnTimePercent: pct(70.4), DifferencePoints: pct(-4.4),
	}, got[2])
	assert.Equal(t, reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 20, Stops: 40, OthersStops: 120}, got[3],
		"under 50 stops no share is shown")
}

// TestDriverComparison_TheDriverIsLeftOut: a driver who runs most of a
// route's trips is set beside the rest, not beside a figure that is mostly
// their own.
func TestDriverComparison_TheDriverIsLeftOut(t *testing.T) {
	got := comparisons(oneDay(
		driverHours(1, "R1", ran(8, 30, 45, 45)),
		driverHours(2, "R1", ran(8, 20, 60, 0)),
	))

	assert.Equal(t, pct(100), got[1].OthersOnTimePercent, "not the 70% of the two together")
	assert.Equal(t, pct(-50), got[1].DifferencePoints)
	assert.Equal(t, pct(50), got[2].OthersOnTimePercent)
	assert.Equal(t, pct(50), got[2].DifferencePoints)
}

func TestDriverComparison_Status(t *testing.T) {
	other := func(hours ...reporting.DriverHourTotals) reporting.DriverDayTotals {
		return driverHours(2, "R1", hours...)
	}
	tests := []struct {
		name   string
		driver reporting.DriverDayTotals
		other  reporting.DriverDayTotals
		want   reporting.DriverComparison
	}{
		{
			name:   "alone on the route",
			driver: driverHours(1, "R1", ran(8, 40, 100, 20)),
			other:  driverHours(2, "R2", ran(8, 40, 100, 20)),
			want:   reporting.DriverComparison{Status: reporting.DriverNoOthers},
		},
		{
			name:   "on the route in another hour",
			driver: driverHours(1, "R1", ran(8, 40, 100, 20)),
			other:  other(ran(9, 40, 100, 20)),
			want:   reporting.DriverComparison{Status: reporting.DriverNoOthers},
		},
		{
			name:   "the other driver's stops there are all unknown",
			driver: driverHours(1, "R1", ran(8, 40, 100, 20)),
			other:  other(reporting.DriverHourTotals{Hour: 8, Trips: 5, Timetabled: 5, Unknown: 15}),
			want:   reporting.DriverComparison{Status: reporting.DriverNoOthers},
		},
		{
			name:   "only runs of trips in frequencies.txt",
			driver: driverHours(1, "R1", reporting.DriverHourTotals{Hour: 8, Trips: 12}),
			other:  other(ran(8, 40, 100, 20)),
			want:   reporting.DriverComparison{Status: reporting.DriverNothingJudged},
		},
		{
			name:   "nine trips",
			driver: driverHours(1, "R1", ran(8, 9, 60, 0)),
			other:  other(ran(8, 40, 100, 20)),
			want:   reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 9, Stops: 60, OthersStops: 120},
		},
		{
			name:   "49 stops",
			driver: driverHours(1, "R1", ran(8, 10, 49, 0)),
			other:  other(ran(8, 40, 100, 20)),
			want:   reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 10, Stops: 49, OthersStops: 120},
		},
		{
			name:   "stops with no report are not stops compared",
			driver: driverHours(1, "R1", reporting.DriverHourTotals{Hour: 8, Trips: 20, Timetabled: 20, OnTime: 49, Unknown: 30}),
			other:  other(ran(8, 40, 100, 20)),
			want:   reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 20, Stops: 49, OthersStops: 120},
		},
		{
			name:   "a run of a trip in frequencies.txt is not a trip compared",
			driver: driverHours(1, "R1", reporting.DriverHourTotals{Hour: 8, Trips: 12, Timetabled: 9, OnTime: 60}),
			other:  other(ran(8, 40, 100, 20)),
			want:   reporting.DriverComparison{Status: reporting.DriverTooFewTrips, Trips: 9, Stops: 60, OthersStops: 120},
		},
		{
			name:   "the others have 49 stops",
			driver: driverHours(1, "R1", ran(8, 10, 50, 0)),
			other:  other(ran(8, 20, 40, 9)),
			want:   reporting.DriverComparison{Status: reporting.DriverTooFewOthers, Trips: 10, Stops: 50, OthersStops: 49},
		},
		{
			name:   "ten trips and 50 stops each",
			driver: driverHours(1, "R1", ran(8, 10, 40, 10)),
			other:  other(ran(8, 10, 45, 5)),
			want: reporting.DriverComparison{
				Status: reporting.DriverCompared, Trips: 10, Stops: 50, OthersStops: 50,
				OnTimePercent: pct(80), OthersOnTimePercent: pct(90), DifferencePoints: pct(-10),
			},
		},
		{
			name: "only where another driver drove too",
			driver: reporting.DriverDayTotals{UserID: 1, Routes: []reporting.DriverRouteDayTotals{
				{RouteID: "R1", Hours: []reporting.DriverHourTotals{ran(8, 10, 50, 0), ran(9, 20, 0, 100)}},
				{RouteID: "R3", Hours: []reporting.DriverHourTotals{ran(8, 20, 0, 100)}},
			}},
			other: other(ran(8, 10, 45, 5)),
			want: reporting.DriverComparison{
				Status: reporting.DriverCompared, Trips: 10, Stops: 50, OthersStops: 50,
				OnTimePercent: pct(100), OthersOnTimePercent: pct(90), DifferencePoints: pct(10),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, comparisons(oneDay(tt.driver, tt.other))[1])
		})
	}
}

// TestDriverComparison_Marked: marked at 10 points or more below the others
// over 30 trips or more, and never for being above them.
func TestDriverComparison_Marked(t *testing.T) {
	tests := []struct {
		name          string
		trips, onTime int
		difference    float64
		marked        bool
	}{
		{name: "10 below over 30 trips", trips: 30, onTime: 70, difference: -10, marked: true},
		{name: "10 below over 29 trips", trips: 29, onTime: 70, difference: -10},
		{name: "9 below", trips: 30, onTime: 71, difference: -9},
		{name: "far below", trips: 60, onTime: 40, difference: -40, marked: true},
		{name: "10 above", trips: 30, onTime: 90, difference: 10},
		{name: "level", trips: 30, onTime: 80, difference: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := comparisons(oneDay(
				driverHours(1, "R1", ran(8, tt.trips, tt.onTime, 100-tt.onTime)),
				driverHours(2, "R1", ran(8, 40, 80, 20)),
			))[1]
			require.Equal(t, reporting.DriverCompared, got.Status)
			assert.Equal(t, pct(tt.difference), got.DifferencePoints)
			assert.Equal(t, tt.marked, got.Marked)
		})
	}
}

// TestDriverComparison_TheDifferenceIsOfTheSharesShown: 2 of 3 against 1 of
// 3 is 66.7 against 33.3, so 33.4 points and not the 33.3 of the shares
// before they were rounded.
func TestDriverComparison_TheDifferenceIsOfTheSharesShown(t *testing.T) {
	got := comparisons(oneDay(
		driverHours(1, "R1", ran(8, 20, 40, 20)),
		driverHours(2, "R1", ran(8, 20, 20, 40)),
	))[1]

	assert.Equal(t, pct(66.7), got.OnTimePercent)
	assert.Equal(t, pct(33.3), got.OthersOnTimePercent)
	assert.Equal(t, pct(33.4), got.DifferencePoints)
}

// TestDriverPeriod_ByRouteAndByDay: each route has a comparison of its own,
// and each day the share the others kept to, over the whole period, on the
// routes and hours the driver drove that day.
func TestDriverPeriod_ByRouteAndByDay(t *testing.T) {
	routes := []reporting.RouteDayTotals{{RouteID: "R1", ShortName: "1"}, {RouteID: "R2", ShortName: "2"}}
	days := []reporting.DayTotals{
		{Date: "2026-09-01", Routes: routes, Drivers: []reporting.DriverDayTotals{
			driverHours(1, "R1", ran(8, 10, 40, 10)),
			driverHours(2, "R1", ran(8, 10, 45, 5)),
			driverHours(3, "R1", ran(8, 3, 9, 0)),
		}},
		{Date: "2026-09-02", Routes: routes, Drivers: []reporting.DriverDayTotals{
			driverHours(1, "R2", ran(9, 10, 30, 20)),
			{UserID: 2, Routes: []reporting.DriverRouteDayTotals{
				{RouteID: "R1", Hours: []reporting.DriverHourTotals{ran(8, 10, 26, 15)}},
				{RouteID: "R2", Hours: []reporting.DriverHourTotals{ran(9, 10, 25, 25)}},
			}},
		}},
		{Date: "2026-09-03"},
	}
	drivers := reporting.NewDriverPeriods(days, map[int64]string{1: "Asha", 2: "Brian", 3: "Chege"})
	require.Len(t, drivers, 3)
	asha, chege := drivers[0], drivers[2]

	// The others on R1 at 8 over the period: 45 + 26 + 9 of 100. On R2 at
	// 9: 25 of 50. Over her 50 and 50 stops that is 40 + 25 of 100.
	assert.Equal(t, reporting.DriverComparison{
		Status: reporting.DriverCompared, Trips: 20, Stops: 100, OthersStops: 150,
		OnTimePercent: pct(70), OthersOnTimePercent: pct(65), DifferencePoints: pct(5),
	}, asha.Comparison)

	require.Len(t, asha.Routes, 2)
	byRoute := map[string]reporting.DriverComparison{}
	for _, route := range asha.Routes {
		byRoute[route.RouteID] = route.Comparison
	}
	assert.Equal(t, reporting.DriverComparison{
		Status: reporting.DriverCompared, Trips: 10, Stops: 50, OthersStops: 100,
		OnTimePercent: pct(80), OthersOnTimePercent: pct(80), DifferencePoints: pct(0),
	}, byRoute["R1"])
	assert.Equal(t, reporting.DriverComparison{
		Status: reporting.DriverCompared, Trips: 10, Stops: 50, OthersStops: 50,
		OnTimePercent: pct(60), OthersOnTimePercent: pct(50), DifferencePoints: pct(10),
	}, byRoute["R2"])

	require.Len(t, asha.Days, 3)
	assert.Equal(t, []*float64{pct(80), pct(60), nil},
		[]*float64{asha.Days[0].OnTimePercent, asha.Days[1].OnTimePercent, asha.Days[2].OnTimePercent})
	assert.Equal(t, []*float64{pct(80), pct(50), nil},
		[]*float64{asha.Days[0].OthersOnTimePercent, asha.Days[1].OthersOnTimePercent, asha.Days[2].OthersOnTimePercent},
		"the 1st is beside the period's 80 of 100 on R1, not that day's 54 of 59")

	require.Equal(t, reporting.DriverTooFewTrips, chege.Comparison.Status)
	assert.Nil(t, chege.Days[0].OthersOnTimePercent, "with too few trips to compare, no day is compared")
}

// TestDriverComparison_SameDaysSameShares: the shares do not depend on the
// order the routes and hours happen to be added up in.
func TestDriverComparison_SameDaysSameShares(t *testing.T) {
	hours := make([]reporting.DriverHourTotals, 0, 18)
	others := make([]reporting.DriverHourTotals, 0, 18)
	for h := 5; h < 23; h++ {
		hours = append(hours, ran(h, 3, 7+h%3, 2+h%5))
		others = append(others, ran(h, 3, 3+h%7, 1+h%3))
	}
	day := oneDay(driverHours(1, "R1", hours...), driverHours(2, "R1", others...))
	want := comparisons(day)[1]
	require.Equal(t, reporting.DriverCompared, want.Status)
	for range 200 {
		require.Equal(t, want, comparisons(day)[1])
	}
}

func TestDriverComparison_JSON(t *testing.T) {
	compared, err := json.Marshal(comparisons(oneDay(
		driverHours(1, "R1", ran(8, 30, 70, 30)),
		driverHours(2, "R1", ran(8, 40, 80, 20)),
	))[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{"status": "compared", "trips": 30, "stops": 100, "others_stops": 100,
		"on_time_percent": 70, "others_on_time_percent": 80, "difference_points": -10, "marked": true}`, string(compared))

	alone, err := json.Marshal(comparisons(oneDay(driverHours(1, "R1", ran(8, 30, 70, 30))))[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{"status": "no_other_driver", "trips": 0, "stops": 0, "others_stops": 0,
		"on_time_percent": null, "others_on_time_percent": null, "difference_points": null, "marked": false}`, string(alone))
}
